package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/fault"
	"lockin-api/internal/identity"
)

// Accounts implements identity.Accounts.
type Accounts struct{ db *pgxpool.Pool }

func NewAccounts(db *pgxpool.Pool) Accounts { return Accounts{db} }

func (a Accounts) Upsert(ctx context.Context, who identity.External) (identity.Profile, bool, error) {
	var account identity.Profile
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return account, false, err
	}
	defer tx.Rollback(ctx)
	// The identity upsert serialises concurrent onboarding: its unique (issuer,subject) resolves
	// racing first sign-ins to one account. The deferred user FK is checked at commit.
	candidate := uuid.Must(uuid.NewV7()).String()
	err = tx.QueryRow(ctx, `-- name: identity_upsert
 INSERT INTO auth_identities(issuer,subject,user_id)
 VALUES($3,$1,$2) ON CONFLICT(issuer,subject)
 DO UPDATE SET subject=excluded.subject RETURNING user_id`, who.Subject, candidate, who.Issuer).Scan(&account.ID)
	if err != nil {
		return account, false, err
	}
	isNew := account.ID == candidate
	err = tx.QueryRow(ctx, `-- name: user_upsert
 INSERT INTO users(id,display_name,email) VALUES($1,$2,$3)
 ON CONFLICT(id) DO UPDATE SET display_name=coalesce(excluded.display_name,users.display_name),
 email=coalesce(excluded.email,users.email) RETURNING id,display_name,email`,
		account.ID, who.Name, who.Email).Scan(&account.ID, &account.Name, &account.Email)
	if err != nil {
		return account, false, err
	}
	return account, isNew, tx.Commit(ctx)
}

func (a Accounts) Profile(ctx context.Context, userID string) (identity.Profile, error) {
	var p identity.Profile
	err := a.db.QueryRow(ctx, `-- name: user_profile
		SELECT id,display_name,email FROM users WHERE id=$1`, userID).Scan(&p.ID, &p.Name, &p.Email)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, fault.InvalidLogin
	}
	return p, err
}

// Sessions implements identity.Sessions.
type Sessions struct{ db *pgxpool.Pool }

func NewSessions(db *pgxpool.Pool) Sessions { return Sessions{db} }

func (p Sessions) Create(ctx context.Context, s identity.Session, tokenHash []byte) error {
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `-- name: session_replace
		DELETE FROM sessions WHERE user_id=$1 AND installation_id=$2`, s.UserID, s.InstallationID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `-- name: session_create
		INSERT INTO sessions(user_id,installation_id,token_hash,expires_at,signed_in_at) VALUES($1,$2,$3,$4,$5)`,
		s.UserID, s.InstallationID, tokenHash, s.ExpiresAt, s.SignedInAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p Sessions) Find(ctx context.Context, tokenHash []byte) (identity.Session, error) {
	var s identity.Session
	err := p.db.QueryRow(ctx, `-- name: session_lookup
		SELECT id,user_id,installation_id,expires_at,signed_in_at FROM sessions WHERE token_hash=$1 AND expires_at>now()`,
		tokenHash).Scan(&s.ID, &s.UserID, &s.InstallationID, &s.ExpiresAt, &s.SignedInAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, identity.ErrNoSession
	}
	s.ExpiresAt = s.ExpiresAt.UTC()
	s.SignedInAt = s.SignedInAt.UTC()
	return s, err
}

func (p Sessions) Succeed(ctx context.Context, current, next identity.Session, tokenHash []byte, gap time.Duration) (bool, error) {
	tag, err := p.db.Exec(ctx, `-- name: session_renew
		INSERT INTO sessions(user_id,installation_id,token_hash,expires_at,signed_in_at)
		SELECT $1::uuid,$2::uuid,$3,$4,$5 WHERE NOT EXISTS(SELECT 1 FROM sessions
			WHERE user_id=$1 AND installation_id=$2 AND id<>$6 AND created_at>now()-$7::interval)`,
		next.UserID, next.InstallationID, tokenHash, next.ExpiresAt, next.SignedInAt, current.ID, gap)
	return tag.RowsAffected() == 1, err
}

func (p Sessions) RevokeDevice(ctx context.Context, userID, installationID string) error {
	_, err := p.db.Exec(ctx, `-- name: session_revoke
		DELETE FROM sessions WHERE user_id=$1 AND installation_id=$2`, userID, installationID)
	return err
}

func (p Sessions) DeleteExpired(ctx context.Context) error {
	_, err := p.db.Exec(ctx, `-- name: session_cleanup
		DELETE FROM sessions WHERE expires_at<now()`)
	return err
}
