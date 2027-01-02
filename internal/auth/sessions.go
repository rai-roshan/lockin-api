package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNoSession means no live session matches a token: it is missing, revoked or expired.
var ErrNoSession = errors.New("no session")

// ErrNotRenewed means a session gets no successor now: the device was given one recently, or the
// sign-in has reached its maximum age.
var ErrNotRenewed = errors.New("session not renewed")

const (
	// maxSignInAge is how long renewals can keep one Google sign-in alive.
	maxSignInAge = 365 * 24 * time.Hour
	// renewalGap is how long a device waits for another successor if it never received the last one.
	renewalGap = time.Hour
)

// Session is a device's authenticated session. Stores keep only the token hash, never the token.
type Session struct {
	ID             string
	UserID         string
	InstallationID string
	ExpiresAt      time.Time
	SignedInAt     time.Time // kept by successors
}

// SessionStore persists device sessions. PostgresSessions is the shipped implementation;
// the interface lets a cache-backed store replace it without touching the HTTP handlers.
type SessionStore interface {
	// Create issues a new token for a device, replacing any existing session for the same
	// (userID, installationID) so a re-sign-in on one device does not stack sessions.
	Create(ctx context.Context, userID, installationID string) (token string, s Session, err error)
	// Lookup returns the live session for a token, or ErrNoSession when there is none.
	Lookup(ctx context.Context, token string) (Session, error)
	// Renew issues a successor token with a full lifetime, or less near the sign-in's maximum age,
	// or returns ErrNotRenewed. The caller keeps the old token valid until its own expiry, so a
	// lost renewal response never logs the user out.
	Renew(ctx context.Context, s Session) (token string, next Session, err error)
	// RevokeDevice removes every session for one device.
	RevokeDevice(ctx context.Context, userID, installationID string) error
	// DeleteExpired removes sessions past their expiry.
	DeleteExpired(ctx context.Context) error
}

// PostgresSessions stores sessions in the sessions table.
type PostgresSessions struct {
	db       *pgxpool.Pool
	lifetime time.Duration
}

// NewPostgresSessions builds a store that issues sessions with the given lifetime.
func NewPostgresSessions(db *pgxpool.Pool, lifetime time.Duration) *PostgresSessions {
	return &PostgresSessions{db, lifetime}
}

func (p *PostgresSessions) Create(ctx context.Context, userID, installationID string) (string, Session, error) {
	token := secret()
	s := Session{UserID: userID, InstallationID: installationID, ExpiresAt: time.Now().UTC().Add(p.lifetime)}
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return "", s, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `-- name: session_replace
		DELETE FROM sessions WHERE user_id=$1 AND installation_id=$2`, userID, installationID); err != nil {
		return "", s, err
	}
	if err = tx.QueryRow(ctx, `-- name: session_create
		INSERT INTO sessions(user_id,installation_id,token_hash,expires_at) VALUES($1,$2,$3,$4) RETURNING id`, userID, installationID, digest(token), s.ExpiresAt).Scan(&s.ID); err != nil {
		return "", s, err
	}
	return token, s, tx.Commit(ctx)
}

func (p *PostgresSessions) Lookup(ctx context.Context, token string) (Session, error) {
	var s Session
	err := p.db.QueryRow(ctx, `-- name: session_lookup
		SELECT id,user_id,installation_id,expires_at,signed_in_at FROM sessions WHERE token_hash=$1 AND expires_at>now()`, digest(token)).Scan(&s.ID, &s.UserID, &s.InstallationID, &s.ExpiresAt, &s.SignedInAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNoSession
	}
	s.ExpiresAt = s.ExpiresAt.UTC()
	return s, err
}

func (p *PostgresSessions) Renew(ctx context.Context, s Session) (string, Session, error) {
	token := secret()
	next := Session{UserID: s.UserID, InstallationID: s.InstallationID, SignedInAt: s.SignedInAt, ExpiresAt: time.Now().UTC().Add(p.lifetime)}
	if last := s.SignedInAt.Add(maxSignInAge); next.ExpiresAt.After(last) {
		next.ExpiresAt = last
	}
	if !next.ExpiresAt.After(s.ExpiresAt) {
		return "", next, ErrNotRenewed
	}
	err := p.db.QueryRow(ctx, `-- name: session_renew
		INSERT INTO sessions(user_id,installation_id,token_hash,expires_at,signed_in_at)
		SELECT $1::uuid,$2::uuid,$3,$4,$5 WHERE NOT EXISTS(SELECT 1 FROM sessions
			WHERE user_id=$1 AND installation_id=$2 AND id<>$6 AND created_at>now()-$7::interval)
		RETURNING id`, s.UserID, s.InstallationID, digest(token), next.ExpiresAt, s.SignedInAt, s.ID, renewalGap).Scan(&next.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", next, ErrNotRenewed
	}
	if err != nil {
		return "", next, err
	}
	return token, next, nil
}

func (p *PostgresSessions) RevokeDevice(ctx context.Context, userID, installationID string) error {
	_, err := p.db.Exec(ctx, `-- name: session_revoke
		DELETE FROM sessions WHERE user_id=$1 AND installation_id=$2`, userID, installationID)
	return err
}

func (p *PostgresSessions) DeleteExpired(ctx context.Context) error {
	_, err := p.db.Exec(ctx, `-- name: session_cleanup
		DELETE FROM sessions WHERE expires_at<now()`)
	return err
}
