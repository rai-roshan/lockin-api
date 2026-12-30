# Production deployment (Cloud Run + Supabase)

The API runs on Google Cloud Run in `asia-south1` (Mumbai) and uses Supabase's
free Postgres plan in `ap-south-1` (Mumbai). The plan and cost comparison are in
the "Lock In API: AWS deployment plan" doc.

```
iPhone -> https://lockin-api-649224919277.asia-south1.run.app (Cloud Run, managed TLS)
       -> aws-0-ap-south-1.pooler.supabase.com:5432 (session pooler, TLS)
       -> Supabase Postgres
```

## Google Cloud resources (project `lock-in-app-517807`)

| Resource | Name |
|---|---|
| Cloud Run service | `lockin-api` (min 0, max 1 instance, 1 vCPU, 512 MiB) |
| Artifact Registry repo | `asia-south1-docker.pkg.dev/lock-in-app-517807/lockin` |
| Runtime service account | `lockin-api-runtime@lock-in-app-517807.iam.gserviceaccount.com` |
| Deploy service account | `lockin-deployer@lock-in-app-517807.iam.gserviceaccount.com` |
| Backup service account | `lockin-backup@lock-in-app-517807.iam.gserviceaccount.com` |
| Workload Identity provider | `projects/649224919277/locations/global/workloadIdentityPools/github/providers/lockin-api` (only `rai-roshan/lockin-api`) |
| Secrets | `lockin-database-url`, `lockin-grafana-otlp-headers`, and `lockin-database-ca` once [set up](#check-the-database-server) |
| Backup bucket | `gs://lock-in-app-517807-lockin-backups` (30-day retention) |
| Budget | `lock-in-app-517807-budget` (billing account is in INR), alerts at 50/90/100% |

The `lockin-retry-key` secret is no longer used and can be deleted once this
release is live.

## GitHub settings

Repository variables (Settings > Secrets and variables > Actions > Variables):

| Variable | Value |
|---|---|
| `GCP_PROJECT_ID` | `lock-in-app-517807` |
| `GCP_WIF_PROVIDER` | the Workload Identity provider above |
| `GCP_DEPLOYER_SA` | the deploy service account email |
| `GCP_RUNTIME_SA` | the runtime service account email |
| `GCP_BACKUP_SA` | the backup service account email |
| `PUBLIC_ORIGIN` | `https://lockin-api-649224919277.asia-south1.run.app` (used only by the post-deploy health check) |
| `GOOGLE_AUDIENCE` | the Web OAuth client ID |
| `BACKUP_BUCKET` | `lock-in-app-517807-lockin-backups` |
| `GRAFANA_OTLP_ENDPOINT` | the Grafana Cloud OTLP endpoint, ending in `/otlp`; empty turns metrics off |
| `DATABASE_CA_SECRET` | `lockin-database-ca`, once that secret exists (see [Check the database server](#check-the-database-server)); empty leaves the check off |

No GitHub secrets are needed: Actions authenticates to Google Cloud through
Workload Identity Federation. Add required reviewers to the `production`
environment if you want to approve each deploy.

## Workflows

- `test.yml` runs the Go tests on pull requests and on `main`.
- `vulnerabilities.yml` checks the code against Go's list of known vulnerabilities, on pull
  requests and every Monday. It doesn't block a deploy.
- Dependabot opens one pull request a month for Go modules and one for the actions, which are
  pinned to commits.
- `deploy.yml` runs after the tests pass on `main` (or by hand). It builds the
  image, pushes it tagged with the commit SHA, deploys it by digest and checks
  that `/health` answers `200` (the database is reachable) and `/v1/me` answers
  `401 INVALID_LOGIN`. Migrations run at startup under an
  advisory lock.
- `backup.yml` runs every Monday at 02:00 IST. It takes a `pg_dump` of the
  `public` schema, checks that it restores into a throwaway database, and
  uploads it to the backup bucket. The backup account can only add files to the
  bucket (`roles/storage.objectCreator`); it can't read or delete them.

### Without GitHub Actions

When Actions is unavailable (for example, the free minutes are used up), merging
to `main` doesn't deploy, and the weekly backup doesn't run. Do both from a Mac
with Go, Colima and `gcloud` signed in to an account that can manage the project:

```sh
just backup-production   # dump the database and upload it to the bucket
just deploy              # run the tests, then build, push, deploy and check
```

`just deploy` only accepts a clean checkout of the latest `main`. It changes the
image and keeps the service's other settings, so a change to the flags in
`deploy.yml` still needs that workflow. `just backup-production` doesn't do the
restore check.

Rollback: `gcloud run services update-traffic lockin-api --region asia-south1 --to-revisions <previous-revision>=100`.

Restore, connected as the `lockin` role (the URL in `lockin-database-url`):

```sh
pg_restore -l <file>.dump | grep -v ' SCHEMA ' > restore.list
pg_restore --no-owner --clean --if-exists --single-transaction --exit-on-error \
  -L restore.list -d "$DATABASE_URL" <file>.dump
```

This replaces the current data, and either completes or changes nothing. Don't
restore as an admin role: the tables would then belong to that role and the API
would lose access to them.

## Read the logs

On Cloud Run each entry is JSON with a severity. A request that failed with a 503 logs its cause
with the `requestId` from the response, so search for that ID in Logs Explorer, or list the latest:

```sh
gcloud logging read 'resource.labels.service_name="lockin-api" severity>=WARNING' \
  --project lock-in-app-517807 --freshness=1d --limit=20
```

## Check the database server

`sslmode=require` encrypts the connection but accepts any server. With Supabase's certificate in
`DATABASE_CA_CERT`, the API only connects to a server that Supabase signed for that host. Until
it is set, the API logs a warning at startup.

1. In Supabase, open Database > Settings > SSL Configuration and download the certificate.
2. Check it against the database before changing anything. This must print `1`:
   ```sh
   URL=$(gcloud secrets versions access latest --secret=lockin-database-url --project lock-in-app-517807)
   docker run --rm -e URL="$(printf '%s' "$URL" | sed 's/sslmode=require/sslmode=verify-full/')" \
     -e PGSSLROOTCERT=/ca.crt -v "$PWD/<downloaded file>:/ca.crt:ro" postgres:17 sh -c 'psql "$URL" -Atc "SELECT 1"'
   unset URL
   ```
3. Store it and let the API read it:
   ```sh
   gcloud secrets create lockin-database-ca --project lock-in-app-517807 \
     --replication-policy=user-managed --locations=asia-south1 --data-file="<downloaded file>"
   gcloud secrets add-iam-policy-binding lockin-database-ca --project lock-in-app-517807 \
     --member="serviceAccount:lockin-api-runtime@lock-in-app-517807.iam.gserviceaccount.com" \
     --role=roles/secretmanager.secretAccessor
   ```
4. Set the repository variable `DATABASE_CA_SECRET` to `lockin-database-ca`, for deploys by GitHub
   Actions, and give it to the running service:
   ```sh
   gcloud run services update lockin-api --project lock-in-app-517807 --region asia-south1 \
     --update-secrets "DATABASE_CA_CERT=lockin-database-ca:latest"
   ```

If the certificate is wrong, the new revision doesn't start and Cloud Run keeps the old one. The
backup and `just backfill-categories` still connect with `sslmode=require`.

## Metrics

The API pushes metrics to Grafana Cloud. Set this up before merging a version whose
`deploy.yml` names the `lockin-grafana-otlp-headers` secret, because that deploy fails
without it.

1. In the Grafana Cloud portal, open the stack's OpenTelemetry tile and generate a token.
   It shows `OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_HEADERS`.
2. Store the headers value (`Authorization=Basic%20...`) without echoing it:
   ```sh
   printf 'OTEL_EXPORTER_OTLP_HEADERS value: '; read -rs HEADERS; echo
   printf '%s' "$HEADERS" | gcloud secrets create lockin-grafana-otlp-headers \
     --project lock-in-app-517807 --replication-policy=user-managed \
     --locations=asia-south1 --data-file=-
   unset HEADERS
   gcloud secrets add-iam-policy-binding lockin-grafana-otlp-headers --project lock-in-app-517807 \
     --member="serviceAccount:lockin-api-runtime@lock-in-app-517807.iam.gserviceaccount.com" \
     --role=roles/secretmanager.secretAccessor
   ```
3. Set the `GRAFANA_OTLP_ENDPOINT` repository variable, for deploys by GitHub Actions.
4. `just deploy` changes only the image, so give the service the settings once by hand:
   ```sh
   gcloud run services update lockin-api --project lock-in-app-517807 --region asia-south1 \
     --update-env-vars "OTEL_EXPORTER_OTLP_ENDPOINT=<endpoint>" \
     --update-secrets "OTEL_EXPORTER_OTLP_HEADERS=lockin-grafana-otlp-headers:latest"
   ```

To turn metrics off, run
`gcloud run services update lockin-api --project lock-in-app-517807 --region asia-south1 --remove-env-vars OTEL_EXPORTER_OTLP_ENDPOINT`
and clear the repository variable.

Cloud Run runs the API only during requests, startup and shutdown, so after a quiet spell the
last totals arrive when the instance stops, about 15 minutes later. Each start counts from zero
under a new `instance` label and may send only once, so `rate()` and `increase()` miss data.
Add up the last value of each instance instead:

```promql
sum by (http_route) (last_over_time(http_server_request_duration_seconds_count{job="lockin-api"}[$__range]))
```

## Grafana dashboards

`deploy/grafana/api-performance.json` and `deploy/grafana/product.json` are the two dashboards.
In Grafana: Dashboards > New > Import, upload a file, and pick the Prometheus data source
(named like `grafanacloud-<stack>-prom`). Set the time range to the last 7 days for the
per-category chart. Panels that show no data most likely have a different metric name: open
Explore, search the prefix (`pgxpool_`, `go_`) and edit the panel.

## One-time Supabase setup

1. Turn off the Data API (Project settings > Data API): the app only connects
   through Postgres, and this keeps tables in `public` off the REST/GraphQL API.
2. Create the app role. In the SQL editor, with a URL-safe password:
   ```sql
   create role lockin login password '<password>';
   grant usage, create on schema public to lockin;
   ```
3. Store the connection string without echoing the password:
   ```sh
   printf 'lockin DB password: '; read -rs PW; echo
   printf 'postgres://lockin.idvrfmxffhmwggzqhqkm:%s@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=require' "$PW" |
     gcloud secrets create lockin-database-url --project lock-in-app-517807 \
       --replication-policy=user-managed --locations=asia-south1 --data-file=-
   unset PW
   ```
4. Let the runtime and backup accounts read it:
   ```sh
   for sa in lockin-api-runtime lockin-backup; do
     gcloud secrets add-iam-policy-binding lockin-database-url --project lock-in-app-517807 \
       --member="serviceAccount:$sa@lock-in-app-517807.iam.gserviceaccount.com" \
       --role=roles/secretmanager.secretAccessor
   done
   ```
