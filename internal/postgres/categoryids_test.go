package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 016 replaces category UUIDs with numbers. Every session must keep its category.
func TestCategoryIDMigration(t *testing.T) {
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
	config, err := pgxpool.ParseConfig(databaseURL)
	must(err)
	admin, err := pgxpool.NewWithConfig(ctx, config.Copy())
	must(err)
	defer admin.Close()
	schema := "category_ids_" + uuid.New().String()[:8]
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer func() { _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); must(err) }()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, config)
	must(err)
	defer db.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, sql, args...)
		must(err)
	}
	exec("CREATE TABLE schema_versions(version integer PRIMARY KEY)")
	for index, migration := range migrations[:15] {
		exec(migration)
		exec("INSERT INTO schema_versions VALUES($1)", index+1)
	}

	// Two users share a category UUID, which the old key allowed. One category is archived, and
	// one session per user has none. Each session is named after its category.
	shared, archived := uuid.New(), uuid.New()
	start := time.Now().UTC().Truncate(time.Second)
	owners := make([]int64, 2)
	for i, name := range []string{"First", "Second"} {
		must(db.QueryRow(ctx, "INSERT INTO users(id) VALUES($1) RETURNING int_id", uuid.New()).Scan(&owners[i]))
		exec("INSERT INTO focus_categories(owner_int_id,id,name) VALUES($1,$2,$3)", owners[i], shared, name)
		exec("INSERT INTO focus_categories(owner_int_id,id,name,archived_at) VALUES($1,$2,$3,now())", owners[i], archived, name+" archived")
		for n, session := range []struct {
			name     string
			category *uuid.UUID
		}{{name, &shared}, {name + " archived", &archived}, {"none", nil}} {
			exec(`INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason,category_id)
				VALUES($1,gen_random_uuid(),$2,$3,$4,60,'end',$5)`, owners[i], session.name,
				start.Add(time.Duration(n)*time.Hour), start.Add(time.Duration(n)*time.Hour+time.Minute), session.category)
		}
	}

	must(Migrate(ctx, db))
	must(Migrate(ctx, db))

	var total, right int
	must(db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE s.name=COALESCE(c.name,'none'))
		FROM focus_sessions s LEFT JOIN focus_categories c
		ON c.owner_int_id=s.owner_int_id AND c.server_id=s.category_server_id`).Scan(&total, &right))
	if total != 6 || right != total {
		t.Fatalf("%d of %d sessions kept their category, want 6 of 6", right, total)
	}
	if _, err := db.Exec(ctx, `UPDATE focus_sessions SET category_server_id=
		(SELECT server_id FROM focus_categories WHERE owner_int_id=$1 LIMIT 1) WHERE owner_int_id=$2`, owners[0], owners[1]); err == nil {
		t.Fatal("a session could point to another user's category")
	}
}
