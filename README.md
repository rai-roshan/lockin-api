# LOCK IN API
Go service for authentication and completed focus sessions. The HTTP contract is [OpenAPI 0.8.0](api/openapi.json). See [wire examples](api/examples/signin.json) for field names, headers and nullable profile values. Token strings in the examples are placeholders.

## Production

Production runs on Google Cloud Run in `asia-south1` (Mumbai) at
`https://lockin-api-649224919277.asia-south1.run.app`, with Supabase's free
Postgres in Mumbai. GitHub Actions deploys each green commit on `main`
(`deploy.yml`) and takes a weekly `pg_dump` backup (`backup.yml`). See
[deploy/README.md](deploy/README.md) for the resources, repository variables,
rollback and restore steps.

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
| `just seed` | Applies the versioned auth schema, including `users`, in a one-off container. Safe to rerun. Create user records through sign-in. |
| `just setup` | Runs database startup, migration, API deployment, and the HTTP smoke test. |
| `just down` | Stops and removes the stack containers while retaining the PostgreSQL volume. |

`just env` creates an ignored `.env` from `.env.example` with a random
database password and a stable 32-byte retry key. Edit that file to change
settings. Keep the retry key stable across API restarts so existing encrypted
retry responses remain readable. Both host ports bind to loopback. The API
uses host port 8080 and PostgreSQL uses 5432 by default. For an occupied
port, change `API_HOST_PORT` or `POSTGRES_HOST_PORT` and rerun `just setup`.
PostgreSQL initializes the admin and database from `POSTGRES_USER`,
`POSTGRES_PASSWORD`, and `POSTGRES_DB` on the first run with an empty volume.
Change credentials in PostgreSQL itself before updating the config for an
existing volume.

For startup failures, run `colima status` and
`docker-compose --context colima logs postgres api` (or use
`docker --context colima compose logs postgres api` with the plugin).
If you copied `.env.example` manually, fill in `POSTGRES_PASSWORD` and
`RETRY_KEY` with outputs from `openssl rand -hex 24` and
`openssl rand -base64 32` respectively.

For real Google sign-in, set `GOOGLE_AUDIENCE` to the backend OAuth client ID.
For iPhone testing against this local stack, expose the loopback API through a
reachable HTTPS proxy and set `PUBLIC_ORIGIN` to that HTTPS origin. The DPoP
proof must use the same origin. Leave both host bindings on loopback for this
local stack. A signed iPhone build can also point at the production origin
above, which needs no tunnel.

## Run Go directly
Install Go 1.26+ and start PostgreSQL 17. Create a dedicated database and configure a role that can create tables. From the repository root:

```sh
export DATABASE_URL='postgres://localhost/lockin?sslmode=disable'
export GOOGLE_AUDIENCE='YOUR_BACKEND_CLIENT_ID.apps.googleusercontent.com'
export PUBLIC_ORIGIN='https://your-dev-api.example'
export RETRY_KEY="$(openssl rand -base64 32)"
go run ./cmd/api
```

The service listens on 127.0.0.1:8080 by default (override LISTEN_ADDR). Terminate HTTPS in front of it for iPhone testing. PUBLIC_ORIGIN is the external HTTPS origin, without a path. Keep the retry key stable across instances and restarts. Versioned migrations run transactionally on startup under a database lock. Set TEST_DATABASE_URL to a dedicated test database before running `go test -race ./...`. The integration suite generates its own signing keys and uses a real HTTP server and PostgreSQL. Production trusts Google’s RS256 keys.

## iOS integration
1. Generate an installation UUID and P-256 signing key once and keep both in Keychain. Encode the public key as a JWK with kty EC, crv P-256 and unsigned 32-byte big-endian x and y, each unpadded base64url. Send these to the challenge endpoint.
2. Pass the returned nonce unchanged to Google’s native sign-in flow with the server client ID configured as audience. Request openid, profile and email. Persist the pending challenge ID, ID token and a new UUID idempotency key securely before submitting the Google request.
3. Send a compact ES256 JWS in the DPoP header. Its protected header includes alg ES256, typ dpop+jwt and the public jwk. Its payload includes htm POST, htu equal to PUBLIC_ORIGIN followed by /v1/auth/google, integer iat in Unix seconds (60 seconds of clock tolerance), and a fresh UUID jti. Sign the ASCII base64url(header).base64url(payload) bytes. Encode the 64-byte raw r||s signature as unpadded base64url. CryptoKit’s P256.Signing.ECDSASignature.rawRepresentation supplies this format.
4. After a timeout, resend the same body and Idempotency-Key with a newly signed proof. The two-minute delivery window begins when credentials are issued. Store the returned pair atomically in Keychain before clearing the pending attempt. Relaunch by calling GET /v1/me with the bearer access token. A 503 or transport failure preserves local credentials.
5. An invalid proof or ID token returns 401 INVALID_DEVICE_PROOF or INVALID_GOOGLE_TOKEN. An unknown or expired challenge returns 401 INVALID_CHALLENGE. Start a fresh challenge if delivery recovery returns 409 SIGNIN_RETRY_EXPIRED. A different active installation returns 409 ACTIVE_LOGIN_EXISTS. A revoked or unknown bearer returns 401 INVALID_LOGIN. On ACCESS_TOKEN_EXPIRED, POST the current refreshToken to /v1/auth/refresh with a persisted UUID Idempotency-Key and fresh DPoP proof for that URL. Save the returned credential pair atomically. A lost response can be recovered for two minutes using that same token and attempt with a fresh proof. REFRESH_RETRY_EXPIRED or REAUTH_REQUIRED prompts Google sign-in. Reuse of a spent token with a different attempt and valid installation proof revokes that login.
6. Each rotation issues a 15-minute access token and renews the 30-day refresh lifetime up to 90 days from sign-in. POST /v1/auth/logout with the refreshToken and a fresh installation proof, or with a current bearer access token. Success returns 204. A queued logout can use a spent refresh token from the same login, even after a newer login has been established.

## Backend boundaries
cmd/api assembles configuration and trusted dependencies. internal/httpapi translates wire requests, errors and correlation IDs. internal/auth owns identity verification, transactions and the login invariant. The fixed Google issuer and unique Google subject identify accounts. A partial unique index allows one active login per user. Credential lookup uses SHA-256 digests. Only bounded retry delivery stores an AES-GCM-encrypted credential response. Expired challenge and proof records are purged every minute. Keep credentials and request bodies out of proxy logs.

Tests use synthetic identity tokens. Real Google nonce propagation and configured iOS/backend client IDs must be checked during the iPhone integration milestone.

## Session history rollout

Deploy the API before the iOS outbox upgrade. Migration 005 backs up retry evidence on each completed session, and the API continues populating the legacy event table for rollback compatibility. The history endpoint accepts a bounded UTC interval and an optional cursor. Each page belongs to the authenticated account. Retire the server event table in a later migration after deployment and rollback verification.

## Focus categories

Use the authenticated category collection to list or create a category. Use
`PATCH /v1/focus-categories/{categoryId}` to rename or archive it. The iPhone
includes the category ID and its start-time name snapshot on `create_start`.
Legacy uploads can omit the ID. Migration 006 adds the category foreign key
without rewriting session names, event IDs, or retry fingerprints. Deploy the
API and migration before releasing the category picker.

Each category has a `color` palette key: `blue`, `green`, `orange`, `red`,
`purple`, `teal`, `pink` or `graphite`. The server stores only the key and the
app owns the shades. `color` is optional on create and defaults to `blue`.
PATCH accepts `name`, `color` or both, or `archived: true` on its own. An
unknown key returns `422 INVALID_CATEGORY`. A create retry with the same ID but
a different name or colour returns `409 CATEGORY_CONFLICT`. Migration 007 adds
the column and sets existing categories to `blue`. Older app builds keep
working because they never send `color` and ignore it in responses. Deploy the
API before the app build that sends colours.

## Session feedback

After a session ends, the app can ask "How did that session feel?". Send the
answer with `POST /v1/focus-sessions/{sessionId}/feedback` and a body of
`{"mood": "neutral" | "good" | "great", "submittedAt": "<RFC 3339>"}`. The
session must already be uploaded. Feedback is write-once:

| Outcome | Response |
|---|---|
| First answer saved | `201` with the stored feedback |
| Same mood sent again | `200` with the original feedback |
| A different mood is already saved | `409 FEEDBACK_EXISTS` |
| Session not uploaded, or another account's | `404 SESSION_NOT_FOUND` |
| Unknown mood, bad session ID, or `submittedAt` before the session start or more than 5 minutes ahead of the server | `422 INVALID_FEEDBACK` |

`GET /v1/focus-sessions` includes `mood` on sessions that have feedback.
Migration 008 adds `focus_session_feedback`, one optional row per session,
keyed by `(owner_id, session_id)` and deleted with its session.

## Schema migrations

Migrations live in `internal/auth/migrations` and run in order at startup,
each in a transaction, under an advisory lock. Applied versions are recorded in
`schema_versions`.

| Migration | Adds |
|---|---|
| 001 | `users`, `auth_identities`, `logins` (one active per user), `challenges`, `proofs` |
| 002 | Refresh rotation: `logins.absolute_until`, `spent_refresh_tokens` |
| 003 | `focus_sessions` and the legacy `session_events` |
| 004 | Allows a zero-length early finish (`ended_at >= started_at`) |
| 005 | Retry evidence on `focus_sessions` (completion reason, event IDs, fingerprint) and the history index |
| 006 | `focus_categories` and `focus_sessions.category_id` |
| 007 | `focus_categories.color` |
| 008 | `focus_session_feedback` |

The entity relationships, sync flow and design decisions are in the "Phase 1 |
Engineering Design Doc" tab of the Lock In design doc.
