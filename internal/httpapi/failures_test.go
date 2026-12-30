package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
)

// captureLogs collects log entries until the test ends.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &logs
}

func TestFailureIsLoggedWithItsRequestID(t *testing.T) {
	h := newCategoryHarness(t)
	_, token := h.login()
	logs := captureLogs(t)
	h.db.Close()
	w := h.call("GET", "/v1/me", token, nil)
	h.expect(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
	var entry struct{ RequestID, Route, Error, Level string }
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatalf("%v in %q", err, logs)
	}
	if entry.RequestID != w.Header().Get("X-Request-Id") || entry.Route != "GET /v1/me" || !strings.Contains(entry.Error, "closed pool") || entry.Level != "ERROR" {
		t.Fatalf("unexpected log entry %s", logs)
	}
	if strings.Contains(logs.String(), token) {
		t.Fatal("the session token was logged")
	}
}

func TestSignInWhenGoogleKeysAreUnreachable(t *testing.T) {
	h := newCategoryHarness(t)
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer google.Close()
	captureLogs(t)
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	idToken := part(map[string]string{"alg": "RS256", "kid": "k"}) + "." +
		part(map[string]any{"iss": "https://accounts.google.com", "aud": "audience", "sub": "1", "exp": time.Now().Add(time.Hour).Unix()}) + ".AAAA"
	verifier := identity.NewGoogle(context.Background(), google.URL, "audience")
	svc := services(h.db, verifier, nil, identity.Config{Lifetime: time.Hour, RenewWindow: time.Minute})
	body, _ := json.Marshal(map[string]string{"googleIdToken": idToken, "installationId": uuid.NewString()})
	w := httptest.NewRecorder()
	httpapi.New(svc, httpapi.Limits{}).ServeHTTP(w, httptest.NewRequest("POST", "/v1/auth/google", bytes.NewReader(body)))
	h.expect(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE")
}

func TestSyncRefusesSessionsFromTheFuture(t *testing.T) {
	h := newCategoryHarness(t)
	_, token := h.login()
	for ahead, want := range map[time.Duration]string{12 * time.Hour: "ok", 25 * time.Hour: "INVALID_SESSION"} {
		end := time.Now().UTC().Add(ahead).Truncate(time.Second)
		w := h.call("POST", "/v1/sync", token, map[string]any{"feedback": []any{}, "sessions": []any{map[string]any{
			"clientId": uuid.NewString(), "name": "Read", "startedAt": end.Add(-30 * time.Minute), "endedAt": end,
			"durationSeconds": 1800, "completionReason": "end"}}})
		h.expect(w, http.StatusOK, "")
		var out struct{ Sessions []struct{ Status string } }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Sessions) != 1 || out.Sessions[0].Status != want {
			t.Fatalf("%s ahead: want %s, got %s", ahead, want, w.Body)
		}
	}
}

func TestStatsRefusesServerLocalZone(t *testing.T) {
	h := newCategoryHarness(t)
	_, token := h.login()
	h.expect(h.call("GET", "/v1/focus-stats?from=2026-12-01&to=2026-12-02&tz=Local", token, nil), http.StatusBadRequest, "INVALID_REQUEST")
}
