# LOCK IN API
Go module for the iPhone sign-in and relaunch milestone. The HTTP contract is [OpenAPI 0.2.0](api/openapi.json). See [wire examples](api/examples/signin.json) for field names, headers and nullable profile values. Token strings in the examples are placeholders.

## Local development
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
