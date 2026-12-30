package httpapi_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
	"lockin-api/internal/postgres"
)

func TestAuthenticationContract(t *testing.T) {
	ctx := context.Background()
	spec, e := openapi3.NewLoader().LoadFromFile("../../api/openapi.json")
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(e)
	check(spec.Validate(ctx))
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL for PostgreSQL integration")
	}
	db, e := pgxpool.New(ctx, url)
	check(e)
	defer db.Close()
	check(postgres.Migrate(ctx, db))
	check(postgres.Migrate(ctx, db))
	rsaKey, e := rsa.GenerateKey(rand.Reader, 2048)
	check(e)
	const issuer = "https://accounts.google.com"
	verifier := identity.NewGoogleWithKeys(&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&rsaKey.PublicKey}}, "test-audience")
	product, totals := countProduct(t)
	// The session lifetime is below the renewal window, so every protected request rotates the token.
	s := services(db, verifier, product, identity.Config{Lifetime: time.Hour, RenewWindow: 2 * time.Hour})
	srv := httptest.NewServer(httpapi.New(s, httpapi.Limits{}))
	defer srv.Close()

	var header http.Header
	call := func(method, path string, body any, headers map[string]string, status int) map[string]any {
		t.Helper()
		b, e := json.Marshal(body)
		check(e)
		r, e := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
		check(e)
		r.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		resp, e := srv.Client().Do(r)
		check(e)
		defer resp.Body.Close()
		header = resp.Header
		if resp.StatusCode == 204 && status == 204 {
			return nil
		}
		var obj map[string]any
		check(json.NewDecoder(resp.Body).Decode(&obj))
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got %d want %d (%v)", method, path, resp.StatusCode, status, obj["code"])
		}
		op := spec.Paths.Find(path).GetOperation(method)
		schema := op.Responses.Status(status).Value.Content["application/json"].Schema.Value
		check(schema.VisitJSON(obj))
		return obj
	}

	sub := uuid.NewString()
	idToken := func(aud string) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": issuer, "aud": aud, "sub": sub,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()})
		raw, e := tok.SignedString(rsaKey)
		check(e)
		return raw
	}
	bearer := func(token string) map[string]string { return map[string]string{"Authorization": "Bearer " + token} }
	installA := uuid.NewString()
	signIn := func(token, installation string, status int) map[string]any {
		return call("POST", "/v1/auth/google", map[string]any{"googleIdToken": token, "installationId": installation}, nil, status)
	}

	// A token for the wrong audience is rejected; a malformed installation id is a bad request.
	signIn(idToken("wrong"), installA, 401)
	call("POST", "/v1/auth/google", map[string]any{"googleIdToken": idToken("test-audience"), "installationId": "not-a-uuid"}, nil, 400)

	first := signIn(idToken("test-audience"), installA, 200)
	if first["isNewUser"] != true {
		t.Fatal("expected new user")
	}
	userID := first["user"].(map[string]any)["id"]

	// A returning sign-in on the same device keeps the account and replaces the session.
	// It also clears expired sessions.
	_, e = db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()-interval '1 day')",
		userID, uuid.New(), []byte(uuid.NewString()))
	check(e)
	second := signIn(idToken("test-audience"), installA, 200)
	if second["isNewUser"] != false || second["user"].(map[string]any)["id"] != userID {
		t.Fatal("returning sign-in")
	}
	if got := totals()["lockin.signups{}"]; got != 1 {
		t.Fatalf("got %v sign-ups after one new and one returning sign-in, want 1", got)
	}
	var expired int
	check(db.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE user_id=$1 AND expires_at<now()", userID).Scan(&expired))
	if expired != 0 {
		t.Fatalf("%d expired sessions left after a sign-in", expired)
	}
	tokenA := second["sessionToken"].(string)

	profile := call("GET", "/v1/me", nil, bearer(tokenA), 200)
	if profile["id"] != userID {
		t.Fatal("unexpected profile")
	}
	// The session is within the renewal window, so the response carries a replacement token.
	renewed := header.Get("Lockin-Session-Token")
	if renewed == "" || header.Get("Lockin-Session-Expires-At") == "" {
		t.Fatal("missing renewal headers")
	}
	// Both the old and the renewed token authenticate; the old one stays valid until its own expiry.
	call("GET", "/v1/me", nil, bearer(renewed), 200)
	call("GET", "/v1/me", nil, bearer(tokenA), 200)

	// An unknown or missing bearer is rejected.
	if call("GET", "/v1/me", nil, bearer(uuid.NewString()), 401)["code"] != "INVALID_LOGIN" {
		t.Fatal("expected INVALID_LOGIN")
	}
	call("GET", "/v1/me", nil, nil, 401)

	// A second device signs in without displacing the first.
	installB := uuid.NewString()
	tokenB := signIn(idToken("test-audience"), installB, 200)["sessionToken"].(string)
	call("GET", "/v1/me", nil, bearer(tokenB), 200)
	call("GET", "/v1/me", nil, bearer(tokenA), 200)

	// Logout revokes only the calling device, and every token of that device goes together.
	call("POST", "/v1/auth/logout", nil, bearer(tokenA), 204)
	call("GET", "/v1/me", nil, bearer(tokenA), 401)
	call("GET", "/v1/me", nil, bearer(renewed), 401)
	// A repeat against an already-revoked session still succeeds, and the other device survives.
	call("POST", "/v1/auth/logout", nil, bearer(tokenA), 204)
	call("GET", "/v1/me", nil, bearer(tokenB), 200)
	// Logout with no credential is unauthorized.
	call("POST", "/v1/auth/logout", nil, nil, 401)

	// Health needs no credential and fails once the database is unreachable.
	call("GET", "/health", nil, nil, 200)
	db.Close()
	if call("GET", "/health", nil, nil, 503)["code"] != "SERVICE_UNAVAILABLE" {
		t.Fatal("expected SERVICE_UNAVAILABLE")
	}
}
