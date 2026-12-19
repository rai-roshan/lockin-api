package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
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

func TestSessionFeedback(t *testing.T) {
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
	user := func() (uuid.UUID, string) {
		owner, token := uuid.New(), uuid.NewString()
		hash := sha256.Sum256([]byte(token))
		if _, err := db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()+interval '90 days')", owner, uuid.New(), hash[:]); err != nil {
			t.Fatal(err)
		}
		return owner, token
	}
	ownerID, token := user()
	_, other := user()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	session := uuid.NewString()
	name, seconds := "Reading", int64(600)
	batch := auth.Batch{Events: []auth.FocusEvent{
		{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: start, Name: &name, Duration: &seconds},
		{ID: uuid.New(), Sequence: 2, Action: "end", Timestamp: start.Add(10 * time.Minute)},
	}}
	if _, err = svc.SyncFocus(ctx, ownerID.String(), session, batch); err != nil {
		t.Fatal(err)
	}
	handler := httpapi.New(svc)
	// call sends a request and checks the status, the error code and the response against the OpenAPI contract.
	call := func(method, path, bearer string, body any, status int, code string) map[string]any {
		t.Helper()
		var payload []byte
		if body != nil {
			payload, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		if code != "" && out["code"] != code {
			t.Fatalf("%s %s: got code %v want %s", method, path, out["code"], code)
		}
		route, params, err := router.FindRoute(r)
		if err != nil {
			t.Fatalf("route for %s %s: %v", method, path, err)
		}
		input := &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}
		if err := openapi3filter.ValidateResponse(ctx, &openapi3filter.ResponseValidationInput{
			RequestValidationInput: input, Status: w.Code, Header: w.Header(), Body: io.NopCloser(bytes.NewReader(w.Body.Bytes())),
		}); err != nil {
			t.Fatalf("%s %s response breaks the contract: %v", method, path, err)
		}
		return out
	}
	path := "/v1/focus-sessions/" + session + "/feedback"
	answered := start.Add(11 * time.Minute)
	great := map[string]any{"mood": "great", "submittedAt": answered.Format(time.RFC3339)}

	call("POST", "/v1/focus-sessions/"+uuid.NewString()+"/feedback", token, great, 404, "SESSION_NOT_FOUND")
	call("POST", path, other, great, 404, "SESSION_NOT_FOUND")
	call("POST", path, "bad-token", great, 401, "INVALID_LOGIN")
	call("POST", path, token, map[string]any{"mood": "amazing", "submittedAt": answered.Format(time.RFC3339)}, 422, "INVALID_FEEDBACK")
	call("POST", path, token, map[string]any{"mood": "good"}, 422, "INVALID_FEEDBACK")
	call("POST", path, token, map[string]any{"mood": "good", "submittedAt": answered.Format(time.RFC3339), "note": "x"}, 422, "INVALID_FEEDBACK")
	call("POST", path, token, map[string]any{"mood": "good", "submittedAt": start.Add(-time.Second).Format(time.RFC3339)}, 422, "INVALID_FEEDBACK")
	call("POST", "/v1/focus-sessions/not-a-uuid/feedback", token, great, 422, "INVALID_FEEDBACK")

	saved := call("POST", path, token, great, 201, "")
	if saved["mood"] != "great" || saved["sessionId"] != session {
		t.Fatalf("unexpected saved feedback: %v", saved)
	}
	// Retries return the stored answer; a different mood is refused because feedback is write-once.
	retry := call("POST", path, token, map[string]any{"mood": "great", "submittedAt": answered.Add(time.Second).Format(time.RFC3339)}, 200, "")
	if retry["submittedAt"] != saved["submittedAt"] {
		t.Fatalf("retry changed the stored answer: %v vs %v", retry, saved)
	}
	call("POST", path, token, map[string]any{"mood": "neutral", "submittedAt": answered.Format(time.RFC3339)}, 409, "FEEDBACK_EXISTS")

	// History carries the mood only for sessions that have one.
	plain := uuid.NewString()
	batch2 := auth.Batch{Events: []auth.FocusEvent{
		{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: start.Add(20 * time.Minute), Name: &name, Duration: &seconds},
		{ID: uuid.New(), Sequence: 2, Action: "finish_early", Timestamp: start.Add(25 * time.Minute)},
	}}
	if _, err = svc.SyncFocus(ctx, ownerID.String(), plain, batch2); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"from": {start.Add(-time.Minute).Format(time.RFC3339)}, "to": {start.Add(time.Hour).Format(time.RFC3339)}}
	page := call("GET", "/v1/focus-sessions?"+query.Encode(), token, nil, 200, "")
	moods := map[string]any{}
	for _, s := range page["sessions"].([]any) {
		item := s.(map[string]any)
		mood, has := item["mood"]
		if !has {
			mood = nil
		}
		moods[item["id"].(string)] = mood
	}
	if moods[session] != "great" || moods[plain] != nil || len(moods) != 2 {
		t.Fatalf("unexpected history moods: %v", moods)
	}

	// A phone clock that runs ahead no longer loses the answer: the time is stored as the phone sent it.
	ahead := uuid.NewString()
	aheadStart := start.Add(-30 * time.Minute)
	aheadBatch := auth.Batch{Events: []auth.FocusEvent{
		{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: aheadStart, Name: &name, Duration: &seconds},
		{ID: uuid.New(), Sequence: 2, Action: "end", Timestamp: aheadStart.Add(10 * time.Minute)},
	}}
	if _, err = svc.SyncFocus(ctx, ownerID.String(), ahead, aheadBatch); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second)
	savedAhead := call("POST", "/v1/focus-sessions/"+ahead+"/feedback", token,
		map[string]any{"mood": "good", "submittedAt": future.Format(time.RFC3339)}, 201, "")
	if ts, perr := time.Parse(time.RFC3339, savedAhead["submittedAt"].(string)); perr != nil || !ts.Equal(future) {
		t.Fatalf("future-time answer not stored as sent: got %v want %v (%v)", savedAhead["submittedAt"], future, perr)
	}

	// Feedback goes with its session.
	if _, err = db.Exec(ctx, "DELETE FROM session_events WHERE session_id=$1", session); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "DELETE FROM focus_sessions WHERE id=$1", session); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM focus_session_feedback WHERE session_id=$1", session).Scan(&left); err != nil || left != 0 {
		t.Fatalf("feedback not removed with its session: %d %v", left, err)
	}
}
