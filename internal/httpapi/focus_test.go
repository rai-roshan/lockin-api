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
	svc, err := auth.New(db, nil, make([]byte, 32), "")
	if err != nil {
		t.Fatal(err)
	}
	owner, token := uuid.New(), uuid.NewString()
	hash := sha256.Sum256([]byte(token))
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO logins(user_id,installation,device_key,access_hash,refresh_hash,access_until,refresh_until) VALUES($1,$2,'test',$3,$4,now()+interval '1 hour',now()+interval '1 day')`, owner, uuid.New(), hash[:], []byte(uuid.NewString()))
	if err != nil {
		t.Fatal(err)
	}
	create := func(start time.Time) auth.Batch {
		name := "Focus"
		seconds := int64(60)
		return auth.Batch{Events: []auth.FocusEvent{{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: start, Name: &name, Duration: &seconds}, {ID: uuid.New(), Sequence: 2, Action: "end", Timestamp: start.Add(time.Minute)}}}
	}
	start := time.Now().UTC().Truncate(time.Second)
	batch := create(start)
	id := uuid.NewString()
	// Each goroutine decodes a separate request as independent HTTP handlers do.
	wire, _ := json.Marshal(batch)
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var b auth.Batch
			_ = json.Unmarshal(wire, &b)
			_, err := svc.SyncFocus(ctx, token, id, b)
			results <- err
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	check := func(id string, b auth.Batch, want error) {
		t.Helper()
		_, err := svc.SyncFocus(ctx, token, id, b)
		if !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	}
	check(uuid.NewString(), create(start.Add(time.Second)), auth.SessionConflict)
	changed := create(start.Add(time.Minute))
	changed.Events[0].ID = batch.Events[0].ID
	check(uuid.NewString(), changed, auth.SessionConflict)
	check(id, create(start.Add(time.Hour)), auth.SessionConflict)
	check(uuid.NewString(), create(start.Add(time.Minute)), nil)
	invalid := create(start)
	invalid.Events[1].Timestamp = start
	check(uuid.NewString(), invalid, auth.InvalidBatch)
	earlyID := uuid.NewString()
	early := create(start.Add(3 * time.Minute))
	early.Events[1].Action = "finish_early"
	check(earlyID, early, auth.InvalidBatch)
	early.Events[1].Timestamp = early.Events[0].Timestamp.Add(15 * time.Second)
	check(earlyID, early, nil)
	check(earlyID, early, nil)
	check(uuid.NewString(), create(early.Events[0].Timestamp.Add(10*time.Second)), auth.SessionConflict)
	check(uuid.NewString(), create(early.Events[1].Timestamp), nil)
	immediate := create(start.Add(5 * time.Minute))
	immediate.Events[1].Action = "finish_early"
	immediate.Events[1].Timestamp = immediate.Events[0].Timestamp
	check(uuid.NewString(), immediate, nil)
	// Exercise the HTTP history contract and both window boundaries.
	handler := httpapi.New(svc)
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
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].ID.String() != id {
		t.Fatalf("unexpected overlap history: %d %s", w.Code, w.Body)
	}
	w = read(immediate.Events[0].Timestamp, immediate.Events[0].Timestamp.Add(time.Second), token)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].Reason != "finish_early" {
		t.Fatalf("immediate finish missing: %d %s", w.Code, w.Body)
	}
	if w = read(start, start.Add(time.Minute), "wrong"); w.Code != 401 {
		t.Fatal("unauthenticated history")
	}
	raceID := uuid.NewString()
	last := create(start.Add(2 * time.Minute))
	go func() { _, err := svc.SyncFocus(ctx, token, raceID, last); results <- err }()
	if err := svc.Logout(ctx, token, "", ""); err != nil {
		t.Fatal(err)
	}
	raced := <-results
	if raced != nil && !errors.Is(raced, auth.Unauthorized) {
		t.Fatal(raced)
	}
	check(raceID, last, auth.Unauthorized)
	var sessions, events int
	err = db.QueryRow(ctx, `SELECT (SELECT count(*) FROM focus_sessions WHERE owner_id=$1),(SELECT count(*) FROM session_events WHERE owner_id=$1)`, owner).Scan(&sessions, &events)
	want := 5
	if raced == nil {
		want++
	}
	if err != nil || sessions != want || events != 2*want {
		t.Fatalf("sessions=%d events=%d err=%v", sessions, events, err)
	}
}
