package httpapi_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"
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
	check(auth.Migrate(ctx, db))
	check(auth.Migrate(ctx, db))
	rsaKey, e := rsa.GenerateKey(rand.Reader, 2048)
	check(e)
	const issuer = "https://accounts.google.com"
	verifier := oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&rsaKey.PublicKey}}, &oidc.Config{ClientID: "test-audience"})
	const endpoint = "https://api.example.test/v1/auth/google"
	s, e := auth.New(db, verifier, make([]byte, 32), endpoint)
	check(e)
	srv := httptest.NewServer(httpapi.New(s))
	defer srv.Close()
	client := srv.Client()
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
		resp, e := client.Do(r)
		check(e)
		defer resp.Body.Close()
		if resp.StatusCode == 204 && status == 204 {
			return nil
		}
		var obj map[string]any
		check(json.NewDecoder(resp.Body).Decode(&obj))
		if resp.StatusCode != status {
			t.Fatalf("%s: got %d want %d (%v)", path, resp.StatusCode, status, obj["code"])
		}
		op := spec.Paths.Find(path).GetOperation(method)
		schema := op.Responses.Status(status).Value.Content["application/json"].Schema.Value
		check(schema.VisitJSON(obj))
		return obj
	}
	device, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	check(e)
	enc := base64.RawURLEncoding.EncodeToString
	k := auth.Key{Kty: "EC", Crv: "P-256", X: enc(device.X.FillBytes(make([]byte, 32))), Y: enc(device.Y.FillBytes(make([]byte, 32)))}
	installation := uuid.NewString()
	sub := uuid.NewString()
	challenge := func() map[string]any {
		return call("POST", "/v1/auth/challenge", map[string]any{"installationId": installation, "publicKey": k}, nil, 200)
	}
	c := challenge()
	idToken := func(nonce any, aud string) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": issuer, "aud": aud, "sub": sub, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce})
		raw, e := tok.SignedString(rsaKey)
		check(e)
		return raw
	}
	attempt := uuid.NewString()
	target := endpoint
	proof := func() string {
		p := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{"htm": "POST", "htu": target, "iat": time.Now().Unix(), "jti": uuid.NewString()})
		p.Header["typ"] = "dpop+jwt"
		p.Header["jwk"] = k
		v, e := p.SignedString(device)
		check(e)
		return v
	}
	login := func(raw, p string, status int) map[string]any {
		return call("POST", "/v1/auth/google", map[string]any{"challengeId": c["challengeId"], "googleIdToken": raw}, map[string]string{"Idempotency-Key": attempt, "DPoP": p}, status)
	}
	login(idToken("wrong", "test-audience"), proof(), 401)
	login(idToken(c["nonce"], "wrong"), proof(), 401)
	raw := idToken(c["nonce"], "test-audience")
	firstProof := proof()
	first := login(raw, firstProof, 200)
	if first["isNewUser"] != true {
		t.Fatal("expected new user")
	}
	// Simulate transport loss: discard the first response on the client and replay the persisted attempt.
	login(raw, firstProof, 401)
	retry := login(raw, proof(), 200)
	if !reflect.DeepEqual(first, retry) {
		t.Fatal("credential pair changed on retry")
	}
	var count int
	check(db.QueryRow(ctx, "SELECT count(*) FROM logins WHERE user_id=$1", first["userId"]).Scan(&count))
	if count != 1 {
		t.Fatal("duplicate login")
	}
	client = &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	bearer := map[string]string{"Authorization": "Bearer " + first["accessToken"].(string)}
	profile := call("GET", "/v1/me", nil, bearer, 200)
	if profile["id"] != first["userId"] || profile["email"] != nil || profile["displayName"] != nil {
		t.Fatal("unexpected profile")
	}
	c = challenge()
	attempt = uuid.NewString()
	second := login(idToken(c["nonce"], "test-audience"), proof(), 200)
	if second["isNewUser"] != false || second["userId"] != first["userId"] {
		t.Fatal("failed returning sign-in")
	}
	call("GET", "/v1/me", nil, bearer, 401)
	bearer["Authorization"] = fmt.Sprint("Bearer ", second["accessToken"])
	installation = uuid.NewString()
	c = challenge()
	attempt = uuid.NewString()
	conflict := login(idToken(c["nonce"], "test-audience"), proof(), 409)
	if conflict["code"] != "ACTIVE_LOGIN_EXISTS" {
		t.Fatal(conflict)
	}
	call("GET", "/v1/me", nil, bearer, 200)
	_, e = db.Exec(ctx, "UPDATE logins SET access_until=now() WHERE id=$1", second["loginSessionId"])
	check(e)
	if call("GET", "/v1/me", nil, bearer, 401)["code"] != "ACCESS_TOKEN_EXPIRED" {
		t.Fatal("expiry code")
	}

	target = "https://api.example.test/v1/auth/refresh"
	attempt = uuid.NewString()
	body := map[string]any{"refreshToken": second["refreshToken"]}
	renew := func(status int) map[string]any {
		return call("POST", "/v1/auth/refresh", body, map[string]string{"Idempotency-Key": attempt, "DPoP": proof()}, status)
	}
	headers := map[string]string{"Idempotency-Key": attempt, "DPoP": proof()}
	pair := call("POST", "/v1/auth/refresh", body, headers, 200)
	if call("POST", "/v1/auth/refresh", body, headers, 401)["code"] != "INVALID_DEVICE_PROOF" {
		t.Fatal("expected a fresh proof on recovery")
	}
	if !reflect.DeepEqual(pair, renew(200)) || pair["refreshToken"] == second["refreshToken"] {
		t.Fatal("rotation recovery failed")
	}
	bearer["Authorization"] = fmt.Sprint("Bearer ", pair["accessToken"])
	call("GET", "/v1/me", nil, bearer, 200)
	_, e = db.Exec(ctx, "UPDATE spent_refresh_tokens SET retry_until=TIMESTAMPTZ '2000-01-01' WHERE login_id=$1", second["loginSessionId"])
	check(e)
	if renew(409)["code"] != "REFRESH_RETRY_EXPIRED" {
		t.Fatal("expected refresh delivery window to close")
	}
	call("GET", "/v1/me", nil, bearer, 200)
	attempt = uuid.NewString()
	renew(401)
	call("GET", "/v1/me", nil, bearer, 401)
	target = endpoint
	c = challenge()
	attempt = uuid.NewString()
	third := login(idToken(c["nonce"], "test-audience"), proof(), 200)
	target = "https://api.example.test/v1/auth/logout"
	call("POST", "/v1/auth/logout", body, map[string]string{"DPoP": proof()}, 204)
	bearer["Authorization"] = fmt.Sprint("Bearer ", third["accessToken"])
	call("GET", "/v1/me", nil, bearer, 200)
	logoutBody := map[string]any{"refreshToken": third["refreshToken"]}
	call("POST", "/v1/auth/logout", logoutBody, map[string]string{"DPoP": proof()}, 204)
	call("POST", "/v1/auth/logout", logoutBody, map[string]string{"DPoP": proof()}, 204)
	call("GET", "/v1/me", nil, bearer, 401)
	target = "https://api.example.test/v1/auth/refresh"
	body = logoutBody
	if renew(401)["code"] != "REAUTH_REQUIRED" {
		t.Fatal("revoked refresh credential accepted")
	}
	target = endpoint
	c = challenge()
	attempt = uuid.NewString()
	fourth := login(idToken(c["nonce"], "test-audience"), proof(), 200)
	bearer["Authorization"] = fmt.Sprint("Bearer ", fourth["accessToken"])
	call("POST", "/v1/auth/logout", nil, bearer, 204)
	call("GET", "/v1/me", nil, bearer, 401)
}
