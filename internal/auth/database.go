package auth

import (
	"context"
	_ "embed"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/001_auth.sql
var initial string

func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	tx, e := db.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(45389122)"); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_versions(version integer PRIMARY KEY)"); e != nil {
		return e
	}
	var applied bool
	if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM schema_versions WHERE version=1)").Scan(&applied); e != nil {
		return e
	}
	if !applied {
		if _, e = tx.Exec(ctx, initial); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, "INSERT INTO schema_versions VALUES(1)"); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}
func Cleanup(ctx context.Context, db *pgxpool.Pool) error {
	if _, err := db.Exec(ctx, "DELETE FROM challenges WHERE (consumed AND retry_until<now()) OR (NOT consumed AND expires<now())"); err != nil {
		return err
	}
	_, err := db.Exec(ctx, "DELETE FROM proofs WHERE expires<now()")
	return err
}
