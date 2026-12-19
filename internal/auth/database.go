package auth

import (
	"context"
	_ "embed"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/001_auth.sql
var initial string

//go:embed migrations/002_rotation.sql
var rotation string

//go:embed migrations/003_focus.sql
var focus string

//go:embed migrations/004_early_finish.sql
var earlyFinish string

//go:embed migrations/005_focus_history.sql
var focusHistory string

//go:embed migrations/006_focus_categories.sql
var focusCategories string

//go:embed migrations/007_focus_category_color.sql
var focusCategoryColor string

//go:embed migrations/008_focus_session_feedback.sql
var focusSessionFeedback string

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
	for index, migration := range []string{initial, rotation, focus, earlyFinish, focusHistory, focusCategories, focusCategoryColor, focusSessionFeedback} {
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
func Cleanup(ctx context.Context, db *pgxpool.Pool) error {
	if _, err := db.Exec(ctx, "UPDATE spent_refresh_tokens SET response=NULL WHERE retry_until<now() AND response IS NOT NULL"); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, "DELETE FROM spent_refresh_tokens s USING logins l WHERE s.login_id=l.id AND l.absolute_until<now()"); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, "DELETE FROM challenges WHERE (consumed AND retry_until<now()) OR (NOT consumed AND expires<now())"); err != nil {
		return err
	}
	_, err := db.Exec(ctx, "DELETE FROM proofs WHERE expires<now()")
	return err
}
