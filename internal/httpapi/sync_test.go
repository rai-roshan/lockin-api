package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
)

func TestSync(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = auth.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(db, nil, auth.NewPostgresSessions(db, 90*24*time.Hour), 10*24*time.Hour)
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Servers = nil
	router, err := legacy.NewRouter(spec)
	if err != nil {
		t.Fatal(err)
	}
	owner, token := uuid.New(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	if _, err := db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()+interval '90 days')", owner, uuid.New(), hash[:]); err != nil {
		t.Fatal(err)
	}

	handler := httpapi.New(svc, httpapi.Limits{})
	call := func(body any, status int) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/v1/sync", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("POST /v1/sync: got %d want %d: %s", w.Code, status, w.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		route, params, err := router.FindRoute(r)
		if err != nil {
			t.Fatalf("route: %v", err)
		}
		input := &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}
		if err := openapi3filter.ValidateResponse(ctx, &openapi3filter.ResponseValidationInput{
			RequestValidationInput: input, Status: w.Code, Header: w.Header(), Body: io.NopCloser(bytes.NewReader(w.Body.Bytes())),
		}); err != nil {
			t.Fatalf("response breaks the contract: %v", err)
		}
		return out
	}

	start := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	session := func(clientID string, from time.Time) map[string]any {
		return map[string]any{
			"clientId":         clientID,
			"name":             "Reading",
			"startedAt":        from.Format(time.RFC3339),
			"endedAt":          from.Add(10 * time.Minute).Format(time.RFC3339),
			"durationSeconds":  600,
			"completionReason": "end",
		}
	}
	statuses := func(items any, key string) map[string]string {
		m := map[string]string{}
		for _, it := range items.([]any) {
			row := it.(map[string]any)
			m[row[key].(string)] = row["status"].(string)
		}
		return m
	}

	good := uuid.NewString()
	goodSession := session(good, start)
	missing := uuid.NewString()
	out := call(map[string]any{
		"sessions": []any{
			goodSession,
			map[string]any{"clientId": "not-a-uuid", "name": "Bad", "startedAt": start.Format(time.RFC3339),
				"endedAt": start.Add(time.Minute).Format(time.RFC3339), "durationSeconds": 60, "completionReason": "end"},
		},
		"feedback": []any{
			map[string]any{"sessionClientId": good, "mood": "great", "submittedAt": start.Add(11 * time.Minute).Format(time.RFC3339)},
			map[string]any{"sessionClientId": missing, "mood": "good", "submittedAt": start.Format(time.RFC3339)},
		},
	}, 200)
	ss := statuses(out["sessions"], "clientId")
	fs := statuses(out["feedback"], "sessionClientId")
	if ss[good] != "ok" || ss["not-a-uuid"] != "INVALID_SESSION" {
		t.Fatalf("session statuses: %v", ss)
	}
	if fs[good] != "ok" || fs[missing] != "SESSION_NOT_FOUND" {
		t.Fatalf("feedback statuses: %v", fs)
	}

	// The good session and its co-submitted mood are persisted.
	var serverID int64
	if err := db.QueryRow(ctx, "SELECT server_id FROM focus_sessions WHERE client_id=$1", good).Scan(&serverID); err != nil {
		t.Fatal(err)
	}
	var moodOnServer string
	if err := db.QueryRow(ctx, "SELECT mood FROM focus_session_feedback WHERE session_server_id=$1", serverID).Scan(&moodOnServer); err != nil || moodOnServer != "great" {
		t.Fatalf("co-submitted mood not stored: %q %v", moodOnServer, err)
	}

	// Re-sending is idempotent.
	out = call(map[string]any{
		"sessions": []any{goodSession},
		"feedback": []any{map[string]any{"sessionClientId": good, "mood": "great", "submittedAt": start.Add(12 * time.Minute).Format(time.RFC3339)}},
	}, 200)
	if statuses(out["sessions"], "clientId")[good] != "ok" || statuses(out["feedback"], "sessionClientId")[good] != "ok" {
		t.Fatalf("retry not idempotent: %v", out)
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM focus_sessions WHERE client_id=$1", good).Scan(&count); err != nil || count != 1 {
		t.Fatalf("retry duplicated the session: %d %v", count, err)
	}

	// A different mood for a stored session is refused.
	out = call(map[string]any{
		"sessions": []any{},
		"feedback": []any{map[string]any{"sessionClientId": good, "mood": "neutral", "submittedAt": start.Add(13 * time.Minute).Format(time.RFC3339)}},
	}, 200)
	if statuses(out["feedback"], "sessionClientId")[good] != "FEEDBACK_EXISTS" {
		t.Fatalf("write-once not enforced: %v", out)
	}

	// The first upload's reply was lost and the answer was picked before the retry: the retry
	// carries it on a session that is already stored, and must still save it. The first one stands.
	late := uuid.NewString()
	lateSession := session(late, start.Add(time.Hour))
	call(map[string]any{"sessions": []any{lateSession}}, 200)
	for _, mood := range []string{"skipped", "good", "great"} {
		lateSession["mood"] = mood
		lateSession["moodSubmittedAt"] = start.Add(71 * time.Minute).Format(time.RFC3339)
		if out := call(map[string]any{"sessions": []any{lateSession}}, 200); statuses(out["sessions"], "clientId")[late] != "ok" {
			t.Fatalf("retry with a mood: %v", out)
		}
	}
	if err := db.QueryRow(ctx, `SELECT f.mood FROM focus_session_feedback f
		JOIN focus_sessions s ON s.server_id=f.session_server_id WHERE s.client_id=$1`, late).Scan(&moodOnServer); err != nil || moodOnServer != "good" {
		t.Fatalf("mood on a retried session: %q %v", moodOnServer, err)
	}

	// Receipts include server_id.
	for _, s := range out["sessions"].([]any) {
		row := s.(map[string]any)
		if row["status"] == "ok" {
			if _, ok := row["serverId"]; !ok {
				t.Fatal("missing serverId in receipt")
			}
		}
	}

	// Over the cap is rejected whole.
	big := make([]any, auth.MaxSyncSessions+1)
	for i := range big {
		big[i] = session(uuid.NewString(), start.Add(time.Duration(i)*time.Hour))
	}
	over := call(map[string]any{"sessions": big}, 413)
	if over["code"] != "SYNC_TOO_LARGE" {
		t.Fatalf("over-cap code: %v", over)
	}

	_ = svc
	_ = ctx
}
