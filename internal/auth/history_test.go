package auth

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestHistoryUpgrade(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	schema := "focus_test_" + uuid.New().String()[:8]
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer func() { _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); must(err) }()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, config)
	must(err)
	defer db.Close()
	_, err = db.Exec(ctx, "CREATE TABLE schema_versions(version integer PRIMARY KEY)")
	must(err)
	// Apply migrations 1-9 so all columns exist for the fixture INSERT.
	// Migrate() will then apply the rest.
	for index, sql := range []string{initial, rotation, focus, earlyFinish, focusHistory, focusCategories, focusCategoryColor, focusSessionFeedback, sessions} {
		_, err = db.Exec(ctx, sql)
		must(err)
		_, err = db.Exec(ctx, "INSERT INTO schema_versions VALUES($1)", index+1)
		must(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	owner, session := uuid.New(), uuid.New()
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	must(err)
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_id,id,name,started_at,ended_at,duration_seconds,completion_reason,start_event_id,end_event_id,event_fingerprint)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,sha256('fixture'::bytea))`,
		owner, session, "Migrated", start, start.Add(time.Minute), 60, "end", uuid.New(), uuid.New())
	must(err)

	must(Migrate(ctx, db))
	must(Migrate(ctx, db))

	service := New(db, nil, NewPostgresSessions(db, 90*24*time.Hour), 10*24*time.Hour)

	// After migration 012, the old session survives with owner_int_id backfilled and client_id = old UUID.
	// Idempotent replay via Sync returns the existing server_id.
	result, err := service.Sync(ctx, owner.String(), SyncRequest{Sessions: []SyncSession{{
		ClientID: session.String(), Name: "Migrated", StartedAt: start, EndedAt: start.Add(time.Minute),
		DurationSeconds: 60, CompletionReason: "end",
	}}})
	must(err)
	if len(result.Sessions) != 1 || result.Sessions[0].Status != "ok" || result.Sessions[0].ServerID == 0 {
		t.Fatal("migrated session replay failed")
	}
	migratedServerID := result.Sessions[0].ServerID

	// A new overlapping session is rejected.
	overlapResult, err := service.Sync(ctx, owner.String(), SyncRequest{Sessions: []SyncSession{{
		ClientID: uuid.NewString(), Name: "Overlap", StartedAt: start.Add(time.Second), EndedAt: start.Add(time.Second + time.Minute),
		DurationSeconds: 60, CompletionReason: "end",
	}}})
	must(err)
	if overlapResult.Sessions[0].Status != string(SessionConflict) {
		t.Fatalf("expected conflict, got %s", overlapResult.Sessions[0].Status)
	}

	// Insert fixture rows using the new column names for pagination test.
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason)
		SELECT (SELECT int_id FROM users WHERE id=$1),gen_random_uuid(),'Immediate',$2,$2,60,'finish_early' FROM generate_series(1,100)`, owner, start)
	must(err)
	another := uuid.New()
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", another)
	must(err)
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason)
		VALUES((SELECT int_id FROM users WHERE id=$1),gen_random_uuid(),'Other account',$2,$2,60,'finish_early')`, another, start)
	must(err)
	from, to := start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)
	page, err := service.FocusHistory(ctx, owner.String(), from, to, "")
	must(err)
	if len(page.Sessions) != 100 || page.NextCursor == "" {
		t.Fatal("missing first page or cursor")
	}
	tail, err := service.FocusHistory(ctx, owner.String(), from, to, page.NextCursor)
	must(err)
	if len(tail.Sessions) != 1 || tail.NextCursor != "" {
		t.Fatal("incorrect final page")
	}
	found := false
	for _, item := range append(page.Sessions, tail.Sessions...) {
		if item.Name == "Other account" {
			t.Fatal("history leaked across accounts")
		}
		if item.ServerID == migratedServerID {
			found = true
		}
	}
	if !found {
		t.Fatal("backfilled session missing from history")
	}
}
