package identity

import (
	"context"
	"errors"
	"time"
)

// Accounts stores who has signed in.
type Accounts interface {
	// Upsert finds the account of an external identity, or creates it, and refreshes the name and
	// email. It reports whether the account is new.
	Upsert(ctx context.Context, who External) (account Profile, isNew bool, err error)
	// Profile returns fault.InvalidLogin when the user doesn't exist.
	Profile(ctx context.Context, userID string) (Profile, error)
}

// ErrNoSession means no live session matches a token: it is missing, revoked or expired.
var ErrNoSession = errors.New("no session")

// Session is a device's authenticated session.
type Session struct {
	ID             string
	UserID         string
	InstallationID string
	ExpiresAt      time.Time
	SignedInAt     time.Time // kept by successors
}

// Sessions stores device sessions by the hash of their token. It never sees a token.
type Sessions interface {
	// Create adds a session and removes the device's others, so signing in again on one device does
	// not stack sessions.
	Create(ctx context.Context, s Session, tokenHash []byte) error
	// Find returns the live session with this hash, or ErrNoSession.
	Find(ctx context.Context, tokenHash []byte) (Session, error)
	// Succeed adds next beside current, which stays valid. It does nothing and reports false when
	// the device was given another session within gap.
	Succeed(ctx context.Context, current, next Session, tokenHash []byte, gap time.Duration) (bool, error)
	// RevokeDevice removes every session of one device.
	RevokeDevice(ctx context.Context, userID, installationID string) error
	// DeleteExpired removes sessions past their expiry.
	DeleteExpired(ctx context.Context) error
}
