package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"lockin-api/internal/identity"
	"lockin-api/internal/ratelimit"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tokenSessions accepts any token and uses its hash as the user ID. "bad" has no session.
type tokenSessions struct {
	identity.Sessions
	lookups int
}

func (s *tokenSessions) Find(_ context.Context, tokenHash []byte) (identity.Session, error) {
	s.lookups++
	if bad := sha256.Sum256([]byte("bad")); bytes.Equal(tokenHash, bad[:]) {
		return identity.Session{}, identity.ErrNoSession
	}
	return identity.Session{UserID: string(tokenHash), ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (s *tokenSessions) RevokeDevice(context.Context, string, string) error { return nil }

type brokenLimiter struct{}

func (brokenLimiter) Take(context.Context, string) (time.Duration, error) {
	return time.Minute, errors.New("store unreachable")
}

// limited builds an API with no database. Requests that pass the limits carry an invalid body, so
// they stop at 400 before needing one.
func limited(limits Limits) (*tokenSessions, func(path, token, forwarded string) *httptest.ResponseRecorder) {
	sessions := &tokenSessions{}
	handler := New(Services{Identity: identity.New(nil, sessions, nil, nil, identity.Config{})}, limits)
	return sessions, func(path, token, forwarded string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader("{"))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if forwarded != "" {
			r.Header.Set("X-Forwarded-For", forwarded)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got %d want %d: %s", w.Code, status, w.Body)
	}
}

func TestSignInLimitIgnoresForgedAddresses(t *testing.T) {
	_, call := limited(Limits{SignIn: ratelimit.NewMemory(2, time.Minute)})
	expectStatus(t, call("/v1/auth/google", "", "1.1.1.1, 203.0.113.9"), 400)
	expectStatus(t, call("/v1/auth/google", "", "2.2.2.2, 203.0.113.9"), 400)
	w := call("/v1/auth/google", "", "3.3.3.3, 203.0.113.9")
	expectStatus(t, w, 429)
	if w.Header().Get("Retry-After") != "30" {
		t.Fatalf("Retry-After: %q", w.Header().Get("Retry-After"))
	}
	var body struct{ Code, RequestID string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code != "RATE_LIMITED" || body.RequestID == "" {
		t.Fatalf("unexpected body: %s", w.Body)
	}
	// Another caller, and other endpoints, are unaffected.
	expectStatus(t, call("/v1/auth/google", "", "203.0.113.10"), 400)
	expectStatus(t, call("/v1/sync", "user-1", "203.0.113.9"), 400)
}

func TestUserLimit(t *testing.T) {
	_, call := limited(Limits{User: ratelimit.NewMemory(2, time.Minute)})
	// The limit follows the user across addresses.
	expectStatus(t, call("/v1/sync", "user-1", "203.0.113.1"), 400)
	expectStatus(t, call("/v1/sync", "user-1", "203.0.113.2"), 400)
	expectStatus(t, call("/v1/sync", "user-1", "203.0.113.3"), 429)
	expectStatus(t, call("/v1/sync", "user-2", "203.0.113.1"), 400)
	// A limited user can still log out.
	expectStatus(t, call("/v1/auth/logout", "user-1", "203.0.113.1"), 204)
}

func TestUploadLimit(t *testing.T) {
	_, call := limited(Limits{Sync: ratelimit.NewMemory(1, time.Minute)})
	expectStatus(t, call("/v1/sync", "user-1", ""), 400)
	expectStatus(t, call("/v1/sync", "user-1", ""), 429)
	expectStatus(t, call("/v1/sync", "user-2", ""), 400)
	// Other requests don't count.
	expectStatus(t, call("/v1/focus-categories", "user-1", ""), 422)
}

func TestOverallLimitStopsBeforeSessionLookup(t *testing.T) {
	sessions, call := limited(Limits{Overall: ratelimit.NewMemory(2, time.Minute)})
	expectStatus(t, call("/v1/sync", "bad", ""), 401)
	expectStatus(t, call("/v1/sync", "bad", ""), 401)
	expectStatus(t, call("/v1/sync", "bad", ""), 429)
	expectStatus(t, call("/v1/auth/google", "", ""), 429)
	if sessions.lookups != 2 {
		t.Fatalf("lookups: %d", sessions.lookups)
	}
}

func TestBrokenLimiterLetsRequestsThrough(t *testing.T) {
	_, call := limited(Limits{Overall: brokenLimiter{}, SignIn: brokenLimiter{}, User: brokenLimiter{}})
	expectStatus(t, call("/v1/auth/google", "", ""), 400)
	expectStatus(t, call("/v1/sync", "user-1", ""), 400)
}

func TestClientIP(t *testing.T) {
	for _, c := range []struct {
		forwarded []string
		remote    string
		want      string
	}{
		{nil, "192.0.2.1:1234", "192.0.2.1"},
		{[]string{"203.0.113.9"}, "192.0.2.1:1234", "203.0.113.9"},
		{[]string{"1.1.1.1, 203.0.113.9"}, "192.0.2.1:1234", "203.0.113.9"},
		{[]string{"1.1.1.1", "2.2.2.2,203.0.113.9"}, "192.0.2.1:1234", "203.0.113.9"},
		{[]string{"::ffff:203.0.113.9"}, "192.0.2.1:1234", "203.0.113.9"},
		{[]string{"2001:db8:1:2:aaaa::1"}, "192.0.2.1:1234", "2001:db8:1:2::/64"},
		{[]string{"2001:db8:1:2:bbbb::2"}, "192.0.2.1:1234", "2001:db8:1:2::/64"},
		{[]string{"203.0.113.9, unknown"}, "192.0.2.1:1234", "192.0.2.1"},
		{nil, "[2001:db8::1]:1234", "2001:db8::/64"},
	} {
		r := &http.Request{Header: http.Header{"X-Forwarded-For": c.forwarded}, RemoteAddr: c.remote}
		if got := clientIP(r); got != c.want {
			t.Errorf("%v from %s: got %s want %s", c.forwarded, c.remote, got, c.want)
		}
	}
}
