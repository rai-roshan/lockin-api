package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
	"lockin-api/internal/postgres"
	"lockin-api/internal/ratelimit"
)

func TestRenewalIsLimited(t *testing.T) {
	h := newCategoryHarness(t)
	ctx := context.Background()
	handler := httpapi.New(h.svc, httpapi.Limits{User: ratelimit.NewMemory(3, time.Minute)})
	request := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/v1/me", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	near := func(signedIn, left string) (uuid.UUID, string) {
		t.Helper()
		owner, token := h.login()
		if _, err := h.db.Exec(ctx, `UPDATE sessions SET created_at=now()-$2::interval, signed_in_at=now()-$2::interval,
			expires_at=now()+$3::interval WHERE user_id=$1`, owner, signedIn, left); err != nil {
			t.Fatal(err)
		}
		return owner, token
	}

	// A device gets one successor, not one per request, and none for refused requests.
	owner, token := near("85 days", "5 days")
	renewed := ""
	for i := range 5 {
		w := request(token)
		if want := map[bool]int{true: 200, false: 429}[i < 3]; w.Code != want {
			t.Fatalf("request %d: got %d want %d", i, w.Code, want)
		}
		if next := w.Header().Get("Lockin-Session-Token"); next != "" {
			if renewed != "" {
				t.Fatal("renewed twice")
			}
			renewed = next
		}
	}
	var sessions int
	if err := h.db.QueryRow(ctx, "SELECT count(*) FROM sessions WHERE user_id=$1", owner).Scan(&sessions); err != nil || sessions != 2 || renewed == "" {
		t.Fatalf("%d sessions, renewed %t, %v", sessions, renewed != "", err)
	}

	// Renewals stop a year after the sign-in.
	_, token = near("350 days", "5 days")
	w := request(token)
	expires, err := time.Parse(time.RFC3339, w.Header().Get("Lockin-Session-Expires-At"))
	if left := time.Until(expires); err != nil || left < 14*24*time.Hour || left > 15*24*time.Hour {
		t.Fatalf("renewal near the maximum age lasts %s, %v", left, err)
	}
	_, token = near("360 days", "5 days")
	if w := request(token); w.Code != 200 || w.Header().Get("Lockin-Session-Token") != "" {
		t.Fatalf("renewed at the maximum age: %d", w.Code)
	}
}

func TestCategoryLimit(t *testing.T) {
	h := newCategoryHarness(t)
	ctx := context.Background()
	owner, token := h.login()
	add := func(name string) *httptest.ResponseRecorder {
		return h.call("POST", "/v1/focus-categories", token, map[string]any{"name": name})
	}
	fill := func(from, to int, archived string) {
		t.Helper()
		if _, err := h.db.Exec(ctx, `INSERT INTO focus_categories(owner_int_id,name,key_word,archived_at)
			SELECT u.int_id,'c'||g,'c'||g,`+archived+` FROM users u, generate_series($2::int,$3::int) g WHERE u.id=$1`, owner, from, to); err != nil {
			t.Fatal(err)
		}
	}
	fill(1, 199, "NULL")
	fill(200, 200, "now()")
	h.expect(add("last"), http.StatusCreated, "")
	h.expect(add("one more"), http.StatusConflict, "CATEGORY_LIMIT")
	h.expect(add("c200"), http.StatusConflict, "CATEGORY_LIMIT") // restoring a deleted one counts too
	h.expect(add("c1"), http.StatusOK, "")                       // it already exists

	if _, err := h.db.Exec(ctx, "UPDATE focus_categories SET archived_at=now() WHERE owner_int_id=(SELECT int_id FROM users WHERE id=$1)", owner); err != nil {
		t.Fatal(err)
	}
	fill(201, 999, "now()")
	h.expect(add("a thousand and one"), http.StatusConflict, "CATEGORY_LIMIT")
	h.expect(add("c1"), http.StatusOK, "")
}

func TestUploadSizeLimit(t *testing.T) {
	h := newCategoryHarness(t)
	_, token := h.login()
	w := h.call("POST", "/v1/sync", token, map[string]any{"sessions": []any{map[string]any{"name": string(bytes.Repeat([]byte("x"), 512<<10))}}})
	h.expect(w, http.StatusRequestEntityTooLarge, "SYNC_TOO_LARGE")
}

// One user's parallel uploads must leave database connections for everyone else.
func TestOneUserCannotHoldEveryConnection(t *testing.T) {
	h := newCategoryHarness(t)
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	postgres.LimitWaits(config)
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := httpapi.New(services(db, nil, nil, identity.Config{Lifetime: time.Hour, RenewWindow: 0}), httpapi.Limits{})
	send := func(method, path, token string, body []byte) int {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}

	owner, busy := h.login()
	_, other := h.login()
	// Hold the busy user's row, so that uploads can't finish.
	block, err := h.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback(ctx)
	if _, err := block.Exec(ctx, "SELECT 1 FROM users WHERE id=$1 FOR UPDATE", owner); err != nil {
		t.Fatal(err)
	}
	captureLogs(t)
	var uploads sync.WaitGroup
	codes := make(chan int, 12)
	for i := range 12 {
		uploads.Go(func() {
			end := time.Now().UTC().Add(-time.Duration(i) * time.Hour).Truncate(time.Second)
			body, _ := json.Marshal(map[string]any{"sessions": []any{map[string]any{"clientId": uuid.NewString(), "name": fmt.Sprint(i),
				"startedAt": end.Add(-time.Minute), "endedAt": end, "durationSeconds": 60, "completionReason": "end"}}})
			codes <- send("POST", "/v1/sync", busy, body)
		})
	}
	for db.Stat().AcquiredConns() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	if code := send("GET", "/v1/me", other, nil); code != 200 {
		t.Fatalf("another user got %d", code)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("another user waited %s", took)
	}
	if held := db.Stat().AcquiredConns(); held != 1 {
		t.Fatalf("one user holds %d connections", held)
	}
	block.Rollback(ctx)
	uploads.Wait()
	close(codes)
	for code := range codes {
		if code != 200 {
			t.Fatalf("a waiting upload got %d", code)
		}
	}
}
