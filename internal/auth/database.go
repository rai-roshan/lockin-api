package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

//go:embed migrations/009_sessions.sql
var sessions string

//go:embed migrations/010_focus_cleanup.sql
var focusCleanup string

//go:embed migrations/011_drop_session_events.sql
var dropSessionEvents string

//go:embed migrations/012_id_redesign.sql
var idRedesign string

//go:embed migrations/013_focus_session_metadata.sql
var focusSessionMetadata string

//go:embed migrations/014_focus_category_key.sql
var focusCategoryKey string

//go:embed migrations/015_focus_streak.sql
var focusStreak string

//go:embed migrations/016_focus_category_int_id.sql
var focusCategoryIntID string

//go:embed migrations/017_session_signed_in_at.sql
var sessionSignedInAt string

// migrations run in order; a migration's version is its position, from 1.
var migrations = []string{initial, rotation, focus, earlyFinish, focusHistory, focusCategories, focusCategoryColor, focusSessionFeedback, sessions, focusCleanup, dropSessionEvents, idRedesign, focusSessionMetadata, focusCategoryKey, focusStreak, focusCategoryIntID, sessionSignedInAt}

const (
	// Supabase's session pooler allows 15 connections, and a deploy runs two instances for a while.
	maxConnections = 6

	// A request gives up after 10 seconds, but PostgreSQL would carry on without these.
	statementTimeout = 9 * time.Second
	lockTimeout      = 3 * time.Second
)

// LimitWaits caps the pool's connections and how long a query may run or wait for a lock.
func LimitWaits(config *pgxpool.Config) {
	config.MaxConns = maxConnections
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout=%d; SET lock_timeout=%d",
			statementTimeout.Milliseconds(), lockTimeout.Milliseconds()))
		return err
	}
}

// VerifyServer makes the pool connect only to a server whose certificate is signed by caPEM and
// names the host, like sslmode=verify-full. sslmode=require encrypts without checking either.
func VerifyServer(config *pgxpool.Config, caPEM string) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(caPEM)) {
		return errors.New("no certificate in the database CA")
	}
	config.ConnConfig.TLSConfig = &tls.Config{RootCAs: roots, ServerName: config.ConnConfig.Host, MinVersion: tls.VersionTLS12}
	config.ConnConfig.Fallbacks = nil // they could connect without TLS
	return nil
}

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
