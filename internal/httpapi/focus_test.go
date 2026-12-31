package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"lockin-api/internal/httpapi"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/auth"
)

func TestFocusTransactions(t *testing.T) {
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
	owner, token := uuid.New(), uuid.NewString()
	ownerID := owner.String()
	hash := sha256.Sum256([]byte(token))
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, "INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,now()+interval '90 days')", owner, uuid.New(), hash[:])
	if err != nil {
		t.Fatal(err)
	}
	// In the past, because the 24-hour session below may not end more than a day ahead.
	start := time.Now().UTC().AddDate(0, 0, -3).Truncate(time.Second)
	createSession := func(s time.Time) auth.FocusSession {
		return auth.FocusSession{
			ClientID:         uuid.New(),
			Name:             "Focus",
			StartedAt:        s,
			EndedAt:          s.Add(time.Minute),
			DurationSeconds:  60,
			CompletionReason: "end",
		}
	}
	syncOne := func(s auth.FocusSession) (auth.SyncResult, error) {
		return svc.Sync(ctx, ownerID, auth.SyncRequest{Sessions: []auth.SyncSession{{
			ClientID:         s.ClientID.String(),
			Name:             s.Name,
			CategoryID:       s.CategoryID,
			StartedAt:        s.StartedAt,
			EndedAt:          s.EndedAt,
			DurationSeconds:  s.DurationSeconds,
			CompletionReason: s.CompletionReason,
			Mood:             s.Mood,
			MoodSubmittedAt:  s.MoodSubmittedAt,
		}}})
	}
	sessionStatus := func(result auth.SyncResult) string {
		if len(result.Sessions) != 1 {
			return "no_result"
		}
		return result.Sessions[0].Status
	}

	first := createSession(start)
	firstClientID := first.ClientID
	// Concurrent uploads of the same session should both succeed (idempotency via client_id).
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := syncOne(first)
			results <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	check := func(s auth.FocusSession, want string) {
		t.Helper()
		result, err := syncOne(s)
		if err != nil {
			t.Fatal(err)
		}
		got := sessionStatus(result)
		if got != want {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	// Overlapping time range → conflict.
	overlap := createSession(start.Add(time.Second))
	check(overlap, "SESSION_CONFLICT")
	// Same client_id, different data → idempotent replay (returns existing server_id).
	replay := first
	check(replay, "ok")
	// Non-overlapping session succeeds.
	noOverlap := createSession(start.Add(time.Minute))
	check(noOverlap, "ok")
	// Invalid session rejected.
	invalid := createSession(start)
	invalid.EndedAt = invalid.StartedAt
	invalid.CompletionReason = "end"
	check(invalid, "INVALID_SESSION")
	// Finish early session accepted.
	early := createSession(start.Add(3 * time.Minute))
	early.CompletionReason = "finish_early"
	early.EndedAt = early.StartedAt.Add(15 * time.Second)
	check(early, "ok")
	// Idempotent replay of early finish.
	check(early, "ok")
	// Overlap with early finish session.
	overlapEarly := createSession(early.StartedAt.Add(10 * time.Second))
	check(overlapEarly, "SESSION_CONFLICT")
	// Session starting exactly when early finish ended.
	afterEarly := createSession(early.EndedAt)
	check(afterEarly, "ok")
	// Immediate finish_early (ended_at == started_at) is accepted.
	immediate := createSession(start.Add(5 * time.Minute))
	immediate.CompletionReason = "finish_early"
	immediate.EndedAt = immediate.StartedAt
	check(immediate, "ok")

	// Co-submitted mood with session.
	mood := "great"
	moodTime := start.Add(7 * time.Minute)
	withMood := createSession(start.Add(6 * time.Minute))
	withMood.Mood = &mood
	withMood.MoodSubmittedAt = &moodTime
	check(withMood, "ok")

	// Skipped mood is accepted but not stored.
	skipped := "skipped"
	skippedTime := start.Add(8 * time.Minute)
	withSkipped := createSession(start.Add(7 * time.Minute))
	withSkipped.Mood = &skipped
	withSkipped.MoodSubmittedAt = &skippedTime
	check(withSkipped, "ok")

	// Duration over 24h is rejected.
	over24h := createSession(start.Add(10 * time.Minute))
	over24h.DurationSeconds = 86460
	over24h.EndedAt = over24h.StartedAt.Add(time.Duration(86460) * time.Second)
	check(over24h, "INVALID_SESSION")
	// Exactly 24h is accepted (place last — it covers a wide time range).
	exact24h := createSession(start.Add(20 * time.Minute))
	exact24h.DurationSeconds = 86400
	exact24h.EndedAt = exact24h.StartedAt.Add(86400 * time.Second)
	check(exact24h, "ok")

	// Exercise the HTTP history contract and both window boundaries.
	handler := httpapi.New(svc, httpapi.Limits{})
	read := func(from, to time.Time, bearer string) *httptest.ResponseRecorder {
		query := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
		r := httptest.NewRequest(http.MethodGet, "/v1/focus-sessions?"+query.Encode(), nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := read(start.Add(30*time.Second), start.Add(time.Minute), token)
	var page auth.FocusPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].ClientID != firstClientID {
		t.Fatalf("unexpected overlap history: %d %s", w.Code, w.Body)
	}
	w = read(immediate.StartedAt, immediate.StartedAt.Add(time.Second), token)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].Reason != "finish_early" {
		t.Fatalf("immediate finish missing: %d %s", w.Code, w.Body)
	}
	if w = read(start, start.Add(time.Minute), "wrong"); w.Code != 401 {
		t.Fatal("unauthenticated history")
	}
	// History carries the co-submitted mood.
	w = read(start.Add(5*time.Minute+30*time.Second), start.Add(8*time.Minute), token)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("mood history query failed: %d %s", w.Code, w.Body)
	}
	var foundMood bool
	for _, s := range page.Sessions {
		if s.ClientID == withMood.ClientID && s.Mood != nil && *s.Mood == "great" {
			foundMood = true
		}
	}
	if !foundMood {
		t.Fatal("co-submitted mood not in history")
	}
	// Skipped mood should NOT appear in history.
	w = read(start.Add(6*time.Minute+30*time.Second), start.Add(9*time.Minute), token)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("skipped mood history query failed: %d %s", w.Code, w.Body)
	}
	for _, s := range page.Sessions {
		if s.ClientID == withSkipped.ClientID && s.Mood != nil {
			t.Fatal("skipped mood should not appear in history")
		}
	}
	// Logout revokes the device's session.
	if err := svc.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if w = read(start, start.Add(time.Minute), token); w.Code != 401 {
		t.Fatal("revoked session accepted")
	}
	// Verify session count using new column names.
	var ownerIntID int64
	err = db.QueryRow(ctx, "SELECT int_id FROM users WHERE id=$1", owner).Scan(&ownerIntID)
	if err != nil {
		t.Fatal(err)
	}
	var sessionCount int
	err = db.QueryRow(ctx, `SELECT count(*) FROM focus_sessions WHERE owner_int_id=$1`, ownerIntID).Scan(&sessionCount)
	if err != nil || sessionCount != 8 {
		t.Fatalf("sessions=%d err=%v", sessionCount, err)
	}
}

func TestSyncFeedbackCoSubmit(t *testing.T) {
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
	owner := uuid.New()
	ownerID := owner.String()
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	clientID := uuid.NewString()

	// Sync a session with co-submitted feedback and a separate late feedback.
	lateSession := uuid.NewString()
	result, err := svc.Sync(ctx, ownerID, auth.SyncRequest{
		Sessions: []auth.SyncSession{
			{
				ClientID:         clientID,
				Name:             "Deep Work",
				StartedAt:        start,
				EndedAt:          start.Add(time.Hour),
				DurationSeconds:  3600,
				CompletionReason: "end",
				Mood:             strPtr("good"),
				MoodSubmittedAt:  timePtr(start.Add(time.Hour + time.Minute)),
			},
			{
				ClientID:         lateSession,
				Name:             "Late Mood",
				StartedAt:        start.Add(-2 * time.Hour),
				EndedAt:          start.Add(-time.Hour),
				DurationSeconds:  3600,
				CompletionReason: "end",
			},
		},
		Feedback: []auth.SyncFeedback{
			{SessionClientID: lateSession, Mood: "neutral", SubmittedAt: start.Add(-30 * time.Minute)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range result.Sessions {
		if s.Status != "ok" {
			t.Fatalf("session %s: %s", s.ClientID, s.Status)
		}
		if s.ServerID == 0 {
			t.Fatal("missing server_id in receipt")
		}
	}
	for _, f := range result.Feedback {
		if f.Status != "ok" {
			t.Fatalf("feedback %s: %s", f.SessionClientID, f.Status)
		}
	}
	// Idempotent replay returns the same server_id.
	replay, err := svc.Sync(ctx, ownerID, auth.SyncRequest{Sessions: []auth.SyncSession{{
		ClientID: clientID, Name: "Deep Work", StartedAt: start, EndedAt: start.Add(time.Hour),
		DurationSeconds: 3600, CompletionReason: "end",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if replay.Sessions[0].ServerID != result.Sessions[0].ServerID {
		t.Fatal("replay returned different server_id")
	}
	// FEEDBACK_EXISTS for co-submitted session's mood via standalone endpoint.
	_, _, err = svc.SubmitFeedback(ctx, ownerID, clientID, "neutral", start.Add(time.Hour+2*time.Minute))
	if !errors.Is(err, auth.FeedbackExists) {
		t.Fatalf("expected FEEDBACK_EXISTS, got %v", err)
	}
}

func strPtr(s string) *string    { return &s }
func timePtr(t time.Time) *time.Time { return &t }
