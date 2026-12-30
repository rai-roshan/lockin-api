// Package identity knows who is calling: it signs people in and keeps their device sessions.
package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

// BadToken refuses a Google token that isn't valid for this app.
var BadToken = fault.New(fault.Unauthorized, "INVALID_GOOGLE_TOKEN")

const (
	// maxSignInAge is how long renewals can keep one sign-in alive.
	maxSignInAge = 365 * 24 * time.Hour
	// renewalGap is how long a device waits for another successor if it never received the last one.
	renewalGap = time.Hour
)

// External is a person as an outside provider knows them. Issuer and Subject identify them for good.
type External struct {
	Issuer  string
	Subject string
	Name    *string
	Email   *string // only when the provider verified it
}

// Verifier checks a token from an outside provider. It returns BadToken for a token that isn't valid,
// and any other error when that couldn't be decided.
type Verifier interface {
	Verify(ctx context.Context, token string) (External, error)
}

// Recorder counts sign-ups.
type Recorder interface {
	SignUp(ctx context.Context)
}

// Config sets how long sessions live.
type Config struct {
	Lifetime    time.Duration
	RenewWindow time.Duration // how close to expiry a session gets a successor
}

// Service signs people in and checks their sessions.
type Service struct {
	accounts Accounts
	sessions Sessions
	google   Verifier
	recorder Recorder
	config   Config
}

func New(accounts Accounts, sessions Sessions, google Verifier, recorder Recorder, config Config) *Service {
	return &Service{accounts, sessions, google, recorder, config}
}

// Profile is the public account information returned to a signed-in client.
type Profile struct {
	ID    string  `json:"id"`
	Name  *string `json:"displayName"`
	Email *string `json:"email"`
}

// SignInResult is the response to a successful Google sign-in.
type SignInResult struct {
	SessionToken string    `json:"sessionToken"`
	ExpiresAt    time.Time `json:"expiresAt"`
	User         Profile   `json:"user"`
	IsNewUser    bool      `json:"isNewUser"`
}

// Renewal is a replacement token issued when a session nears expiry.
type Renewal struct {
	Token     string
	ExpiresAt time.Time
}

func newToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hash(token string) []byte { h := sha256.Sum256([]byte(token)); return h[:] }

// SignIn verifies a Google ID token, finds or creates the account, and issues a device session.
func (s *Service) SignIn(ctx context.Context, idToken, installationID string) (SignInResult, error) {
	var out SignInResult
	if uuid.Validate(installationID) != nil || idToken == "" {
		return out, fault.InvalidRequest
	}
	who, err := s.google.Verify(ctx, idToken)
	if err != nil {
		return out, err
	}
	account, isNew, err := s.accounts.Upsert(ctx, who)
	if err != nil {
		return out, err
	}
	if isNew {
		s.recorder.SignUp(ctx)
	}
	token, now := newToken(), time.Now().UTC()
	session := Session{UserID: account.ID, InstallationID: installationID, SignedInAt: now, ExpiresAt: now.Add(s.config.Lifetime)}
	if err := s.sessions.Create(ctx, session, hash(token)); err != nil {
		return out, err
	}
	// Here rather than on a timer: Cloud Run stops idle instances long before a daily timer fires.
	if err := s.sessions.DeleteExpired(ctx); err != nil {
		slog.WarnContext(ctx, "expired sessions were not deleted", "error", err)
	}
	return SignInResult{SessionToken: token, ExpiresAt: session.ExpiresAt, User: account, IsNewUser: isNew}, nil
}

// Authenticate resolves a session token to its live session.
func (s *Service) Authenticate(ctx context.Context, token string) (Session, error) {
	session, err := s.sessions.Find(ctx, hash(token))
	if errors.Is(err, ErrNoSession) {
		return session, fault.InvalidLogin
	}
	return session, err
}

// Renew returns a Renewal when the session is close to expiry, which the caller surfaces to the
// client, and nil otherwise. The presented token stays valid until its own expiry, so neither a
// failure nor a lost response logs the user out.
func (s *Service) Renew(ctx context.Context, session Session) *Renewal {
	if time.Until(session.ExpiresAt) > s.config.RenewWindow {
		return nil
	}
	next := Session{UserID: session.UserID, InstallationID: session.InstallationID, SignedInAt: session.SignedInAt,
		ExpiresAt: time.Now().UTC().Add(s.config.Lifetime)}
	if last := session.SignedInAt.Add(maxSignInAge); next.ExpiresAt.After(last) {
		next.ExpiresAt = last
	}
	if !next.ExpiresAt.After(session.ExpiresAt) {
		return nil
	}
	token := newToken()
	added, err := s.sessions.Succeed(ctx, session, next, hash(token), renewalGap)
	if err != nil {
		slog.WarnContext(ctx, "session was not renewed", "error", err)
	}
	if err != nil || !added {
		return nil
	}
	return &Renewal{Token: token, ExpiresAt: next.ExpiresAt}
}

// Me returns the profile of a user already authenticated by Authenticate.
func (s *Service) Me(ctx context.Context, userID string) (Profile, error) {
	return s.accounts.Profile(ctx, userID)
}

// Logout revokes every session for the device that owns the presented token. A well-formed token
// that no longer resolves is treated as an already-revoked logout and succeeds.
func (s *Service) Logout(ctx context.Context, token string) error {
	session, err := s.sessions.Find(ctx, hash(token))
	if errors.Is(err, ErrNoSession) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.sessions.RevokeDevice(ctx, session.UserID, session.InstallationID)
}
