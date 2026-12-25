package auth

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCategoryKey(t *testing.T) {
	for name, want := range map[string]string{
		"Deep Work":            "deep_work",
		"  deep \u00a0  WORK ": "deep_work",
		"deep_work":            "deep_work",
		"Deep-Work":            "deep-work",
		"🏃 Run":                "🏃_run",
		"ДИЗАЙН код":           "дизайн_код",
		"読書\u3000時間":           "読書_時間",
		"CAFÉ":                 "café",
		"Cafe\u0301":           "café",
	} {
		if got := categoryKey(name); got != want {
			t.Errorf("categoryKey(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestBackfillCategoryKeys(t *testing.T) {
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
	schema := "category_keys_" + uuid.New().String()[:8]
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	defer func() { _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); must(err) }()
	config.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, config)
	must(err)
	defer db.Close()
	must(Migrate(ctx, db))
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, sql, args...)
		must(err)
	}

	// Go back to the schema that production has before this release, with two users' categories.
	exec("ALTER TABLE focus_categories DROP COLUMN key_word")
	exec("DELETE FROM schema_versions WHERE version=14")
	owners := make([]int64, 2)
	for i := range owners {
		must(db.QueryRow(ctx, "INSERT INTO users(id) VALUES($1) RETURNING int_id", uuid.New()).Scan(&owners[i]))
	}
	add := func(owner int64, name string, archived bool) uuid.UUID {
		t.Helper()
		id := uuid.New()
		exec("INSERT INTO focus_categories(owner_int_id,id,name,archived_at) VALUES($1,$2,$3,CASE WHEN $4 THEN now() END)", owner, id, name, archived)
		return id
	}
	deep := add(owners[0], "Deep Work", false)
	run := add(owners[0], "🏃 Run", true)
	other := add(owners[1], "deep work", false)

	backfill := func(dryRun bool, wantChanged int) {
		t.Helper()
		rows, err := BackfillCategoryKeys(ctx, db, dryRun)
		must(err)
		changed := 0
		for _, row := range rows {
			if row.Changed {
				changed++
			}
		}
		if changed != wantChanged {
			t.Fatalf("%d keys out of date, want %d: %+v", changed, wantChanged, rows)
		}
	}
	expectKeys := func(want map[uuid.UUID]string) {
		t.Helper()
		for id, key := range want {
			var got *string
			must(db.QueryRow(ctx, "SELECT key_word FROM focus_categories WHERE id=$1", id).Scan(&got))
			if (got == nil && key != "") || (got != nil && *got != key) {
				t.Fatalf("category %s has key %v, want %q", id, got, key)
			}
		}
	}

	backfill(true, 3) // the column doesn't exist yet
	must(Migrate(ctx, db))
	backfill(true, 3)
	expectKeys(map[uuid.UUID]string{deep: "", run: "", other: ""})
	backfill(false, 3)
	expectKeys(map[uuid.UUID]string{deep: "deep_work", run: "🏃_run", other: "deep_work"})
	backfill(false, 0)

	// The previous API version renames without touching keys, so two keys can end up swapped.
	exec("UPDATE focus_categories SET name='Swap' WHERE id=$1", deep)
	exec("UPDATE focus_categories SET name='Deep Work' WHERE id=$1", run)
	exec("UPDATE focus_categories SET name='🏃 Run' WHERE id=$1", deep)
	backfill(false, 2)
	expectKeys(map[uuid.UUID]string{deep: "🏃_run", run: "deep_work"})

	// A duplicate, here with an archived category, stops the whole run.
	duplicate := add(owners[0], "deep  work", false)
	fresh := add(owners[0], "Fresh", false)
	for _, dryRun := range []bool{true, false} {
		rows, err := BackfillCategoryKeys(ctx, db, dryRun)
		if err == nil {
			t.Fatal("duplicate keys were accepted")
		}
		marked := map[uuid.UUID]bool{}
		for _, row := range rows {
			if row.Duplicate {
				marked[row.ID] = true
			}
		}
		if len(marked) != 2 || !marked[run] || !marked[duplicate] {
			t.Fatalf("wrong duplicates reported: %+v", rows)
		}
	}
	expectKeys(map[uuid.UUID]string{duplicate: "", fresh: "", run: "deep_work"})
}
