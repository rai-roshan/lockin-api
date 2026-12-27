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

func TestBreaks(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := pgxpool.New(ctx, databaseURL)
	must(err)
	defer db.Close()
	must(auth.Migrate(ctx, db))
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.json")
	must(err)
	spec.Servers = nil
	router, err := legacy.NewRouter(spec)
	must(err)
	owner, token := uuid.New(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	must(err)
	_, err = db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()+interval '90 days')", owner, uuid.New(), hash[:])
	must(err)
	svc := auth.New(db, nil, auth.NewPostgresSessions(db, 90*24*time.Hour), 10*24*time.Hour)
	handler := httpapi.New(svc, httpapi.Limits{})

	// Both the request and the response have to match the published contract.
	call := func(method, target string, body, out any) {
		t.Helper()
		payload := []byte{}
		if body != nil {
			payload, err = json.Marshal(body)
			must(err)
		}
		r := httptest.NewRequest(method, target, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, target, w.Code, w.Body)
		}
		r.Body = io.NopCloser(bytes.NewReader(payload))
		route, params, err := router.FindRoute(r)
		must(err)
		input := &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}
		must(openapi3filter.ValidateRequest(ctx, input))
		must(openapi3filter.ValidateResponse(ctx, &openapi3filter.ResponseValidationInput{RequestValidationInput: input,
			Status: w.Code, Header: w.Header(), Body: io.NopCloser(bytes.NewReader(w.Body.Bytes()))}))
		must(json.Unmarshal(w.Body.Bytes(), out))
	}
	upload := func(sessions ...auth.SyncSession) []auth.SyncSessionResult {
		t.Helper()
		var result auth.SyncResult
		call("POST", "/v1/sync", map[string]any{"sessions": sessions}, &result)
		return result.Sessions
	}
	history := func(from, to time.Time) map[string]auth.FocusSummary {
		t.Helper()
		var page auth.FocusPage
		query := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
		call("GET", "/v1/focus-sessions?"+query.Encode(), nil, &page)
		found := map[string]auth.FocusSummary{}
		for _, s := range page.Sessions {
			found[s.ClientID.String()] = s
		}
		return found
	}
	session := func(start time.Time, planned int64, breaks ...auth.FocusBreak) auth.SyncSession {
		end := start.Add(time.Duration(planned) * time.Second)
		for _, b := range breaks {
			end = end.Add(time.Duration(b.DurationSeconds) * time.Second)
		}
		return auth.SyncSession{ClientID: uuid.NewString(), Name: "Focus", StartedAt: start, EndedAt: end,
			DurationSeconds: planned, CompletionReason: "end", Breaks: breaks}
	}
	rest := func(start time.Time, seconds int64) auth.FocusBreak {
		return auth.FocusBreak{Type: "break", StartedAt: start, DurationSeconds: seconds}
	}
	day := time.Now().UTC().Truncate(time.Second).Add(-10 * 24 * time.Hour)

	// Breaks are stored with their session, once, and come back in history.
	with := session(day, 600, rest(day.Add(time.Minute), 300), rest(day.Add(7*time.Minute), 60))
	without := session(day.Add(time.Hour), 600)
	for range 2 {
		for _, r := range upload(with, without) {
			if r.Status != "ok" {
				t.Fatalf("upload: %+v", r)
			}
		}
	}
	found := history(day, day.Add(2*time.Hour))
	got := found[with.ClientID]
	if len(got.Breaks) != 2 || got.Breaks[0] != with.Breaks[0] || got.Breaks[1] != with.Breaks[1] {
		t.Fatalf("breaks in history: %+v", got.Breaks)
	}
	if got.Duration != 600 || !got.End.Equal(with.EndedAt) {
		t.Fatalf("session in history: %+v", got)
	}
	if plain, ok := found[without.ClientID]; !ok || plain.Breaks != nil {
		t.Fatalf("session without breaks: %+v", plain)
	}

	// A session starting inside the shifted end still conflicts, and an unmoved end is refused.
	if r := upload(session(with.EndedAt.Add(-time.Second), 60)); r[0].Status != "SESSION_CONFLICT" {
		t.Fatalf("overlap with a shifted end: %+v", r)
	}
	unmoved := session(day.Add(3*time.Hour), 600, rest(day.Add(3*time.Hour), 60))
	unmoved.EndedAt = unmoved.StartedAt.Add(10 * time.Minute)
	if r := upload(unmoved); r[0].Status != "INVALID_SESSION" {
		t.Fatalf("end that ignores the break: %+v", r)
	}

	// Extra time is stored once, comes back apart from the breaks, and counts as focus time.
	extra := day.Add(-2 * 24 * time.Hour)
	extended := session(extra, 600, rest(extra.Add(time.Minute), 300))
	extended.EndedAt = extended.EndedAt.Add(17 * time.Minute)
	extended.ExtendedSeconds = 17 * 60
	for range 2 {
		if r := upload(extended); r[0].Status != "ok" {
			t.Fatalf("session with extra time: %+v", r)
		}
	}
	saved := history(extra, extra.Add(time.Hour))[extended.ClientID]
	if saved.ExtendedSeconds != 17*60 || saved.Duration != 600 || !saved.End.Equal(extended.EndedAt) ||
		len(saved.Breaks) != 1 || saved.Breaks[0] != extended.Breaks[0] {
		t.Fatalf("extra time in history: %+v", saved)
	}
	var kind string
	var from time.Time
	var seconds int64
	must(db.QueryRow(ctx, `SELECT m.type,m.start_time,m.duration_seconds FROM focus_session_metadata m
		JOIN focus_sessions f ON f.server_id=m.focus_session_id WHERE f.client_id=$1 AND m.type<>'break'`,
		extended.ClientID).Scan(&kind, &from, &seconds))
	if kind != "extended" || !from.Equal(extra.Add(15*time.Minute)) || seconds != 17*60 {
		t.Fatalf("stored extra time: %s %s %d", kind, from, seconds)
	}
	var stats auth.StatsResult
	date := extra.Format("2006-01-02")
	call("GET", "/v1/focus-stats?"+url.Values{"from": {date}, "to": {date}, "tz": {"UTC"}}.Encode(), nil, &stats)
	if len(stats.Days) != 1 || stats.Days[0].FocusedSeconds != 27*60 {
		t.Fatalf("extra time in the day's total: %+v", stats.Days)
	}

	// Breaks can stretch a session past 24 hours; its last hours still show up and still conflict.
	early := day.Add(-5 * 24 * time.Hour)
	long := session(early, 86400, rest(early.Add(time.Hour), 4*3600))
	if r := upload(long); r[0].Status != "ok" {
		t.Fatalf("long session: %+v", r)
	}
	if _, ok := history(early.Add(26*time.Hour), early.Add(27*time.Hour))[long.ClientID]; !ok {
		t.Fatal("the end of a long session is missing from history")
	}
	if r := upload(session(early.Add(27*time.Hour), 60)); r[0].Status != "SESSION_CONFLICT" {
		t.Fatalf("overlap with a long session: %+v", r)
	}

	// A full batch of sessions with many breaks fits in one upload.
	batch := make([]auth.SyncSession, auth.MaxSyncSessions)
	for i := range batch {
		start := day.Add(time.Duration(24+i) * time.Hour)
		breaks := make([]auth.FocusBreak, 200)
		for j := range breaks {
			breaks[j] = rest(start.Add(time.Duration(j*2)*time.Second), 1)
		}
		batch[i] = session(start, 600, breaks...)
	}
	for _, r := range upload(batch...) {
		if r.Status != "ok" {
			t.Fatalf("large batch: %+v", r)
		}
	}
}
