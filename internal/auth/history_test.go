package auth

import (
	"context"
	"encoding/json"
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
	for index, sql := range []string{initial, rotation, focus, earlyFinish} {
		_, err = db.Exec(ctx, sql)
		must(err)
		_, err = db.Exec(ctx, "INSERT INTO schema_versions VALUES($1)", index+1)
		must(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	owner, session, token := uuid.New(), uuid.New(), uuid.NewString()
	name, duration := "Migrated", int64(60)
	batch := Batch{Events: []FocusEvent{
		{ID: uuid.New(), Sequence: 1, Action: "create_start", Timestamp: start, Name: &name, Duration: &duration},
		{ID: uuid.New(), Sequence: 2, Action: "end", Timestamp: start.Add(time.Minute)},
	}}
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner)
	must(err)
	_, err = db.Exec(ctx, `INSERT INTO logins(user_id,installation,device_key,access_hash,refresh_hash,access_until,refresh_until)
        VALUES($1,$2,'fixture',$3,$4,now()+interval '1 hour',now()+interval '1 day')`, owner, uuid.New(), digest(token), digest(uuid.NewString()))
	must(err)
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_id,id,name,started_at,ended_at,duration_seconds)
        VALUES($1,$2,$3,$4,$5,$6)`, owner, session, name, start, batch.Events[1].Timestamp, duration)
	must(err)
	for _, event := range batch.Events {
		data, err := json.Marshal(event)
		must(err)
		_, err = db.Exec(ctx, `INSERT INTO session_events(owner_id,id,session_id,sequence,payload)
            VALUES($1,$2,$3,$4,$5)`, owner, event.ID, session, event.Sequence, data)
		must(err)
	}

	must(Migrate(ctx, db))
	must(Migrate(ctx, db))
	// Removing the legacy rows in this isolated schema proves reuse of the backfilled metadata.
	_, err = db.Exec(ctx, "DELETE FROM session_events WHERE owner_id=$1", owner)
	must(err)
	service, err := New(db, nil, make([]byte, 32), "")
	must(err)
	receipt, err := service.SyncFocus(ctx, token, session.String(), batch)
	must(err)
	if receipt.Session != session || len(receipt.Events) != 2 || receipt.Events[0] != batch.Events[0].ID {
		t.Fatal("backfilled retry did not recover the original acknowledgment")
	}
	reused := batch
	reused.Events = append([]FocusEvent(nil), batch.Events...)
	reused.Events[0].Timestamp = start.Add(time.Hour)
	reused.Events[1].Timestamp = reused.Events[0].Timestamp.Add(time.Minute)
	if _, err = service.SyncFocus(ctx, token, uuid.NewString(), reused); err != SessionConflict {
		t.Fatalf("backfilled event reuse: %v", err)
	}
	// Fixture rows share a start timestamp to exercise the UUID pagination tie-break.
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_id,id,name,started_at,ended_at,duration_seconds,completion_reason)
        SELECT $1,gen_random_uuid(),'Immediate',$2,$2,60,'finish_early' FROM generate_series(1,100)`, owner, start)
	must(err)
	another := uuid.New()
	_, err = db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", another)
	must(err)
	_, err = db.Exec(ctx, `INSERT INTO focus_sessions(owner_id,id,name,started_at,ended_at,duration_seconds,completion_reason)
        VALUES($1,gen_random_uuid(),'Other account',$2,$2,60,'finish_early')`, another, start)
	must(err)
	from, to := start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)
	page, err := service.FocusHistory(ctx, token, from, to, "")
	must(err)
	if len(page.Sessions) != 100 || page.NextCursor == "" {
		t.Fatal("missing first page or cursor")
	}
	tail, err := service.FocusHistory(ctx, token, from, to, page.NextCursor)
	must(err)
	if len(tail.Sessions) != 1 || tail.NextCursor != "" {
		t.Fatal("incorrect final page")
	}
	found := false
	for _, item := range append(page.Sessions, tail.Sessions...) {
		if item.Name == "Other account" {
			t.Fatal("history leaked across accounts")
		}
		if item.ID == session {
			found = true
		}
	}
	if !found {
		t.Fatal("backfilled session missing from history")
	}
}
