# LOCK IN API
Go service for sign-in, completed focus sessions, categories and streaks. The HTTP contract is [OpenAPI 0.20.0](api/openapi.json). See [wire examples](api/examples/signin.json) for field names, headers and nullable profile values. Token strings in the examples are placeholders.

Authentication: Google OpenID Connect establishes identity; the API then issues one opaque session token per device, checks it in PostgreSQL on every request, and deletes it on logout. A session lives 90 days and is replaced by a fresh token through response headers when it is within 10 days of expiry. Renewing keeps one sign-in alive for at most a year.

## Run locally on Colima

Install the Docker CLI, Colima, Compose, and the recipe runner with
`brew install colima docker docker-compose just`. The recipes use the default
`colima` Docker context. They accept either the `docker compose` plugin or the
standalone `docker-compose` executable supplied by Homebrew.

```sh
just setup
```

This starts the two containers, applies the schema and confirms that
`GET /v1/me` returns `401 INVALID_LOGIN` for an unauthenticated request. A
placeholder Google audience is enough for this check.

| Recipe | What it does |
|---|---|
| `just api` | Builds the Go image and starts the API with its database dependency. |
| `just postgres` | Pulls PostgreSQL 17, starts it, and waits for readiness. |
| `just seed` | Applies the migrations in a one-off container. Safe to rerun. Create user records through sign-in. |
| `just setup` | Runs database startup, migration, API deployment, and the HTTP smoke test. |
| `just test` | Runs the Go tests with the race detector against a separate `lockin_test` database. Needs Go 1.26 or later, which downloads the version in `go.mod`. CI runs them on pull requests too. |
| `just down` | Stops and removes the stack containers while retaining the PostgreSQL volume. |

`just env` creates an ignored `.env` from `.env.example` with a random
database password. Edit that file to change
settings. Both host ports bind to loopback. The API
uses host port 8080 and PostgreSQL uses 5432 by default. For an occupied
port, change `API_HOST_PORT` or `POSTGRES_HOST_PORT` and rerun `just setup`.
PostgreSQL initializes the admin and database from `POSTGRES_USER`,
`POSTGRES_PASSWORD`, and `POSTGRES_DB` on the first run with an empty volume.
Change credentials in PostgreSQL itself before updating the config for an
existing volume.

For startup failures, run `colima status` and
`docker-compose --context colima logs postgres api` (or use
`docker --context colima compose logs postgres api` with the plugin).
If you copied `.env.example` manually, fill in `POSTGRES_PASSWORD` with the
output of `openssl rand -hex 24`.

For real Google sign-in, set `GOOGLE_AUDIENCE` to the backend OAuth client ID.
For iPhone testing, expose the loopback API through a reachable HTTPS proxy.
Leave both host bindings on loopback for this local stack.

## Run Go directly
Install Go 1.26 or later, which downloads the version in `go.mod`, and start PostgreSQL 17. Create a dedicated database and configure a role that can create tables. From the repository root:

```sh
export DATABASE_URL='postgres://localhost/lockin?sslmode=disable'
export GOOGLE_AUDIENCE='YOUR_BACKEND_CLIENT_ID.apps.googleusercontent.com'
go run ./cmd/api
```

| Variable | Meaning |
| --- | --- |
| `DATABASE_URL` | the database; PostgreSQL's own `PGHOST` and the like work too |
| `DATABASE_CA_CERT` | the certificate that must have signed the database server's, in PEM form; optional |
| `GOOGLE_AUDIENCE` | the OAuth client ID that sign-in tokens must be issued for |
| `LISTEN_ADDR` | where to listen, `127.0.0.1:8080` by default |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS` | where to send metrics; optional |

Terminate HTTPS in front of it for iPhone testing. Versioned migrations run transactionally on startup under a database lock. Set TEST_DATABASE_URL to a dedicated test database before running `go test -race ./...`. The integration suite generates its own signing keys and uses a real HTTP server and PostgreSQL. Production trusts Google’s RS256 keys.

## iOS integration
1. Generate an installation UUID once and keep it in the Keychain. Run Google's native sign-in with the backend OAuth client ID as audience, requesting openid, profile and email. No challenge step and no signing key.
2. `POST /v1/auth/google` with `{googleIdToken, installationId}`. On 200, store `sessionToken` and `expiresAt` in the Keychain and show the workspace. The same response carries the profile, so no follow-up `GET /v1/me` is needed. A malformed installation id is 400; a token for the wrong audience is 401 `INVALID_GOOGLE_TOKEN`.
3. Send `Authorization: Bearer <sessionToken>` on every request. When a response carries `Lockin-Session-Token` and `Lockin-Session-Expires-At`, the session was near expiry and has been renewed: adopt the new token if its expiry is later than the stored one. The previous token stays valid until its own expiry, so a lost renewal response never signs the user out.
4. A revoked, unknown or expired session returns 401 `INVALID_LOGIN`. Clear the stored session and show sign-in, optionally first trying `GIDSignIn.restorePreviousSignIn()` to obtain a fresh Google token silently. A 503 or transport failure keeps the session and is retried.
5. Logout runs after sync: upload any queued sessions and check-ins first, then `POST /v1/auth/logout` with the bearer token, which revokes every session for the device. A repeat against an already-revoked session is also 204. Offline, clear local state and resend the logout on reconnect.

## Code layout

```
cmd/api ──> config            settings from environment variables
   │
   ├──> httpapi ──> identity  sign-in and device sessions
   │        └─────> focus     sessions, breaks, moods, categories, streaks
   │                  ▲
   └──> postgres ─────┘       all SQL; implements the stores that identity and focus define
```

- `cmd/api` only reads the settings and connects the parts.
- `httpapi` turns requests into calls on the services, and results and errors into responses. `api.go` lists every route with the middleware around it.
- `identity` and `focus` hold the rules. They know nothing about API requests or SQL, so their rules are tested without a database.
- `postgres` holds all SQL and the migrations. It implements the store interfaces in `identity/store.go` and `focus/store.go`.
- `fault` holds the errors a caller can act on. Each has a code that clients see, and a kind that decides the HTTP status. Any other error is a 503 and is logged.
- `ratelimit` and `metrics` know nothing about focus sessions or accounts, except the product counters in `metrics/product.go`.

| To add | Change |
| --- | --- |
| an endpoint | a method in `httpapi`, its line in `api.go`, and `api/openapi.json` |
| a rule | `focus` or `identity`; a new refusal is a `fault.New` beside it |
| a query | the store interface in `focus` or `identity`, and its method in `postgres` |
| a write of focus data | a method on `focus.Tx`, called inside `InOwnerTx`, so one user's writes never overlap |
| a table or column | the next numbered file in `internal/postgres/migrations` |
| a sign-in provider | an `identity.Verifier`. `identity.Service` holds one verifier, for Google, so it needs a second one and a route |
| a limit shared by instances | a `ratelimit.Limiter` |

Session tokens are looked up by their SHA-256 digest; stores never see a token. Expired sessions are deleted at each sign-in, because Cloud Run stops idle instances before a daily timer would fire. A request that fails with 503 logs its cause with the `requestId` the caller got; on Cloud Run, search the logs for that ID. `GET /health` needs no sign-in and returns 200 when PostgreSQL answers `SELECT 1` within 2 seconds, otherwise 503. On SIGTERM or Ctrl-C the server stops accepting connections and gives running requests 7 seconds to finish, sends the last metrics and exits. Keep credentials and request bodies out of proxy logs.

Tests use synthetic identity tokens.

## Rate limits
Each limit allows a burst of its full size and refills evenly over a minute. The numbers are constants in `cmd/api/main.go`.

| Limit | Applies to | Counted per | Requests per minute |
| --- | --- | --- | --- |
| Sign-in | `POST /v1/auth/google` | client IP | 10 |
| User | every endpoint that needs a session, except logout | user, across devices | 60 |
| Upload | `POST /v1/sync`, on top of the user limit | user, across devices | 10 |
| Overall | every request | client IP | 300 |

A refused request gets 429 `RATE_LIMITED` with `Retry-After` in seconds, and does not count against the limit. The client IP is the last `X-Forwarded-For` entry, which is the one Cloud Run adds. Putting a load balancer in front changes which entry is right, so update `clientIP` in `internal/httpapi/middleware.go` with it.

Other limits keep one account from filling the database or slowing everyone down: 200 breaks per session, 512 KB per upload (a full batch with the most breaks fits), 200 categories (1,000 counting deleted ones), and one write at a time per user. A connection stops a query after 9 seconds and a wait for a lock after 3, and the pool holds 6 connections (`LimitWaits`).

internal/ratelimit owns the counting behind an interface (`Limiter`). The shipped `Memory` limiter counts inside the process, which is exact while the service is capped at one instance. Before raising that cap, add a `Limiter` backed by a shared cache and pass it to `httpapi.New` in `cmd/api/main.go`; no handler changes. If a limiter returns an error, the request is let through and the error is logged.

## Metrics
internal/metrics times requests and SQL queries, watches the connection pool and Go runtime, and pushes totals every minute with OpenTelemetry. It is off unless `OTEL_EXPORTER_OTLP_ENDPOINT` is set, so local runs and tests send nothing. Production sends to Grafana Cloud; see [deploy/README.md](deploy/README.md#metrics).

| Metric | Labels |
| --- | --- |
| `http.server.request.duration` | route pattern, method, status |
| `db.client.operation.duration`, `db.client.operation.errors` | query name, operation type |
| `pgxpool.*`, `go.*` | none that identify anyone |
| `lockin.signups`, `lockin.focus` (seconds) | none |
| `lockin.sessions` | `result`: `completed` or `ended_early` |
| `lockin.category.sessions` | `category`: its `key_word` |

A query takes its name from a leading `-- name: some_name` comment, so give each new query one. Never put IDs, names, emails, IP addresses or SQL text in a label: they are private, and every different value is a new series.

The `lockin.*` counters go up after the transaction commits, so a repeated upload is not counted twice, and they add no queries. Category keywords are the one label with text people typed. Each process reports up to 200 of them and counts the rest as `(other)`; sessions without a category are `(none)`. A crash loses counts that were not sent yet, so use PostgreSQL when a number must be exact.

## Session history

`GET /v1/focus-sessions` returns the caller's sessions that overlap a window of at most 48 hours,
newest first, 100 at a time. `nextCursor` leads to the next page of the same window.

## Session breaks

A session in `POST /v1/sync` can carry `breaks`, and `GET /v1/focus-sessions` returns
them. `durationSeconds` is the planned focus time, so a session that ran to its end has
`endedAt` equal to `startedAt` plus `durationSeconds` plus every break. Breaks are stored
in `focus_session_metadata`, with their session and only once. The app decides how long a
break may last; the server only checks that there are at most 200 breaks, in order, without overlap and
inside the session, which may span at most 48 hours. Deploy the API and migration 013
before an app that sends breaks, because older servers refuse the whole upload.

## Extra time

A session that keeps running past its planned end is sent with `extendedSeconds`, and
`GET /v1/focus-sessions` returns it. `durationSeconds` stays the planned time and
`completionReason` stays `end`, so `endedAt` equals `startedAt` plus `durationSeconds` plus
every break plus `extendedSeconds`. It is stored as one `extended` row in
`focus_session_metadata`, which starts at the planned end, and counts as focus time in the
stats and the streak. Breaks can't reach into it. How long extra time may run is the app's
rule. No migration is needed. Deploy the API before an app that sends it, because older
servers refuse the whole upload.

## Focus categories

Use the authenticated category collection to list or create a category. Use
`PATCH /v1/focus-categories/{categoryId}` to rename or archive it. The database gives
each new category an auto-increment number ID, and a request that sends one is refused.
Sessions carry the category ID and their own name, so renaming a category leaves past
sessions alone. A session can omit the ID.

`DELETE /v1/focus-categories/{categoryId}` permanently deletes the category's sessions, with
their breaks and moods, and archives the category. Archiving with `PATCH`, as older apps do,
keeps the sessions. The streak never drops because of a delete: `countStreak` starts from
the saved `focus_streak` row, so every day of that run still counts and the best run only
grows. A session that ended before its category was deleted or archived but is uploaded
later is not stored, and gets the sync status `CATEGORY_DELETED`. No migration is needed.
Deploy the API before an app that uses it.

Migration 016 replaces the UUIDs that the app used to send. It numbers the categories,
moves the sessions over and drops the UUID columns in one transaction. Only a backup
brings the UUIDs back, so run `just backup-production` before deploying it. It breaks app
versions made for OpenAPI 0.16.0 and earlier: they can't load categories or history, or
upload sessions with a category, until they are updated.

Each category has a `key_word`, computed by `focus.CategoryKey` from its name: lowercase,
with runs of spaces as one `_`. It is unique per user, archived categories included,
and isn't returned by the API. Creating a category whose key exists updates that
category's name and colour, restores it if archived, and returns it with the ID it had,
so repeating a request is safe.
Renaming onto another category's key is refused with `CATEGORY_CONFLICT`.

Migration 014 adds the column empty. `just backfill-categories --dry-run` shows the
production keys and any duplicates without changing anything, and needs migration 016.
`just backfill-categories` applies the migrations and fills the keys in. Run it whenever
`focus.CategoryKey` changes. It is safe to repeat.
