package postgres

import (
	"context"
	"embed"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrations holds the SQL in migrations/, in order. A migration's version is its position, from 1,
// and its file name starts with that number.
var migrations = readMigrations()

func readMigrations() []string {
	files, err := migrationFiles.ReadDir("migrations") // sorted by name
	if err != nil {
		panic(err)
	}
	all := make([]string, len(files))
	for i, file := range files {
		if !strings.HasPrefix(file.Name(), fmt.Sprintf("%03d_", i+1)) {
			panic("migration out of sequence: " + file.Name())
		}
		sql, err := migrationFiles.ReadFile("migrations/" + file.Name())
		if err != nil {
			panic(err)
		}
		all[i] = string(sql)
	}
	return all
}

// Migrate applies the migrations the database does not have yet, all or none.
func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	tx, e := db.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	// A migration may take longer than a request is allowed to; see LimitWaits.
	if _, e = tx.Exec(ctx, "SET LOCAL statement_timeout=0; SET LOCAL lock_timeout=0"); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(45389122)"); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_versions(version integer PRIMARY KEY)"); e != nil {
		return e
	}
	for index, migration := range migrations {
		version := index + 1
		var applied bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM schema_versions WHERE version=$1)", version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		if _, err := tx.Exec(ctx, migration); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO schema_versions VALUES($1)", version); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
