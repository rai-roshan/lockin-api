package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/metrics"
)

type Fault string

func (f Fault) Error() string { return string(f) }

const (
	Invalid      Fault = "INVALID_REQUEST"
	BadIdentity  Fault = "INVALID_GOOGLE_TOKEN"
	Unauthorized Fault = "INVALID_LOGIN"
)

// Service verifies Google identities and manages Lock In sessions. PostgreSQL is the authority
// for accounts; the SessionStore is the authority for live logins.
type Service struct {
	db       *pgxpool.Pool
	verifier *oidc.IDTokenVerifier
	sessions SessionStore
	// renew is how much remaining lifetime triggers a token rotation on a protected request.
	renew time.Duration
	// product counts sign-ups and sessions; nil counts nothing.
	product *metrics.Product
	// writes spaces out one user's writes.
	writes turns
}

// New builds a Service. renewWindow is how close to expiry a session is rotated.
func New(db *pgxpool.Pool, verifier *oidc.IDTokenVerifier, sessions SessionStore, renewWindow time.Duration) *Service {
	return &Service{db: db, verifier: verifier, sessions: sessions, renew: renewWindow}
}

// CountProduct makes the Service count sign-ups and saved sessions. Call it before serving requests.
func (s *Service) CountProduct(p *metrics.Product) { s.product = p }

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

func secret() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func digest(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// SignIn verifies a Google ID token, finds or creates the account, and issues a device session.
func (s *Service) SignIn(ctx context.Context, idToken, installationID string) (SignInResult, error) {
	var out SignInResult
	if uuid.Validate(installationID) != nil || idToken == "" {
		return out, Invalid
	}
	token, err := verifyGoogle(ctx, s.verifier, idToken)
	if err != nil {
		return out, err
	}
	var claims struct {
		Name     *string
		Email    *string
		Verified bool `json:"email_verified"`
	}
	if token.Claims(&claims) != nil {
		return out, BadIdentity
	}
	if !claims.Verified {
		claims.Email = nil
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// The identity upsert serialises concurrent onboarding: its unique (issuer,subject) resolves
	// racing first sign-ins to one account. The deferred user FK is checked at commit.
	candidate := uuid.Must(uuid.NewV7()).String()
	err = tx.QueryRow(ctx, `-- name: identity_upsert
 INSERT INTO auth_identities(issuer,subject,user_id)
 VALUES($3,$1,$2) ON CONFLICT(issuer,subject)
 DO UPDATE SET subject=excluded.subject RETURNING user_id`, token.Subject, candidate, googleIssuer).Scan(&out.User.ID)
	if err != nil {
		return out, err
	}
	out.IsNewUser = out.User.ID == candidate
	err = tx.QueryRow(ctx, `-- name: user_upsert
 INSERT INTO users(id,display_name,email) VALUES($1,$2,$3)
 ON CONFLICT(id) DO UPDATE SET display_name=coalesce(excluded.display_name,users.display_name),
 email=coalesce(excluded.email,users.email) RETURNING id,display_name,email`,
		out.User.ID, claims.Name, claims.Email).Scan(&out.User.ID, &out.User.Name, &out.User.Email)
	if err != nil {
		return out, err
	}
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	if out.IsNewUser {
		s.product.SignUp(ctx)
	}
	sessionToken, session, err := s.sessions.Create(ctx, out.User.ID, installationID)
	if err != nil {
		return out, err
	}
	// Here rather than on a timer: Cloud Run stops idle instances long before a daily timer fires.
	if err := s.sessions.DeleteExpired(ctx); err != nil {
		slog.WarnContext(ctx, "expired sessions were not deleted", "error", err)
	}
	out.SessionToken = sessionToken
	out.ExpiresAt = session.ExpiresAt
	return out, nil
}

// Authenticate resolves a session token to its live session.
func (s *Service) Authenticate(ctx context.Context, token string) (Session, error) {
	session, err := s.sessions.Lookup(ctx, token)
	if errors.Is(err, ErrNoSession) {
		return session, Unauthorized
	}
	return session, err
}

// Renew returns a Renewal when the session is close to expiry, which the caller surfaces to the
// client, and nil otherwise. The presented token stays valid, so a failure is not fatal.
func (s *Service) Renew(ctx context.Context, session Session) *Renewal {
	if time.Until(session.ExpiresAt) > s.renew {
		return nil
	}
	token, next, err := s.sessions.Renew(ctx, session)
	if err != nil {
		if !errors.Is(err, ErrNotRenewed) {
			slog.WarnContext(ctx, "session was not renewed", "error", err)
		}
		return nil
	}
	return &Renewal{Token: token, ExpiresAt: next.ExpiresAt}
}

// CheckDatabase reports whether PostgreSQL answers a query.
func (s *Service) CheckDatabase(ctx context.Context) error {
	var one int
	return s.db.QueryRow(ctx, `-- name: health_check
		SELECT 1`).Scan(&one)
}

// Me returns the profile of a user already authenticated by Authenticate.
func (s *Service) Me(ctx context.Context, userID string) (Profile, error) {
	var p Profile
	err := s.db.QueryRow(ctx, `-- name: user_profile
		SELECT id,display_name,email FROM users WHERE id=$1`, userID).Scan(&p.ID, &p.Name, &p.Email)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, Unauthorized
	}
	return p, err
}

// Logout revokes every session for the device that owns the presented token. A well-formed token
// that no longer resolves is treated as an already-revoked logout and succeeds.
func (s *Service) Logout(ctx context.Context, token string) error {
	session, err := s.sessions.Lookup(ctx, token)
	if errors.Is(err, ErrNoSession) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.sessions.RevokeDevice(ctx, session.UserID, session.InstallationID)
}
