package auth

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
)

type Fault string

func (f Fault) Error() string { return string(f) }

const (
	Invalid      Fault = "INVALID_REQUEST"
	BadProof     Fault = "INVALID_DEVICE_PROOF"
	BadIdentity  Fault = "INVALID_GOOGLE_TOKEN"
	BadChallenge Fault = "INVALID_CHALLENGE"
	Conflict     Fault = "ACTIVE_LOGIN_EXISTS"
	Expired      Fault = "ACCESS_TOKEN_EXPIRED"
	Unauthorized Fault = "INVALID_LOGIN"
	RetryExpired Fault = "SIGNIN_RETRY_EXPIRED"
)

type Service struct {
	db       *pgxpool.Pool
	verifier *oidc.IDTokenVerifier
	box      cipher.AEAD
	proofURL string
}

func New(db *pgxpool.Pool, verifier *oidc.IDTokenVerifier, key []byte, url string) (*Service, error) {
	if len(key) != 32 {
		return nil, errors.New("expected 32-byte retry key")
	}
	b, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	box, e := cipher.NewGCMWithRandomNonce(b)
	return &Service{db, verifier, box, url}, e
}

type Challenge struct {
	ID      string    `json:"challengeId"`
	Nonce   string    `json:"nonce"`
	Expires time.Time `json:"expiresAt"`
}
type Login struct {
	User         string    `json:"userId"`
	New          bool      `json:"isNewUser"`
	ID           string    `json:"loginSessionId"`
	Access       string    `json:"accessToken"`
	AccessUntil  time.Time `json:"accessExpiresAt"`
	Refresh      string    `json:"refreshToken"`
	RefreshUntil time.Time `json:"refreshExpiresAt"`
}
type Profile struct {
	ID    string  `json:"id"`
	Name  *string `json:"displayName"`
	Email *string `json:"email"`
}

func secret() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func digest(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
func (s *Service) Challenge(ctx context.Context, installation string, k Key) (Challenge, error) {
	var c Challenge
	if uuid.Validate(installation) != nil {
		return c, Invalid
	}
	if _, err := k.public(); err != nil {
		return c, err
	}
	c.Nonce = secret()
	c.Expires = time.Now().UTC().Add(5 * time.Minute)
	err := s.db.QueryRow(ctx, "INSERT INTO challenges(installation,device_key,nonce,expires) VALUES($1,$2,$3,$4) RETURNING id", installation, k.encoded(), c.Nonce, c.Expires).Scan(&c.ID)
	return c, err
}
func (s *Service) Me(ctx context.Context, token string) (Profile, error) {
	var p Profile
	var expired bool
	err := s.db.QueryRow(ctx, `SELECT u.id,u.display_name,u.email,l.access_until<=now() FROM logins l JOIN users u ON u.id=l.user_id WHERE l.active AND l.refresh_until>now() AND access_hash=$1`, digest(token)).Scan(&p.ID, &p.Name, &p.Email, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, Unauthorized
	}
	if err == nil && expired {
		return p, Expired
	}
	return p, err
}
func (s *Service) SignIn(ctx context.Context, id, raw, attempt, dpop string) (Login, error) {
	var out Login
	if uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || raw == "" {
		return out, Invalid
	}
	tx, e := s.db.Begin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var device, key, nonce string
	var expires time.Time
	var used bool
	e = tx.QueryRow(ctx, "SELECT installation,device_key,nonce,expires,consumed FROM challenges WHERE id=$1 FOR UPDATE", id).Scan(&device, &key, &nonce, &expires, &used)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, BadChallenge
	}
	if e != nil {
		return out, e
	}
	jti, e := proof(dpop, key, s.proofURL)
	if e != nil {
		return out, e
	}
	tag, e := tx.Exec(ctx, "INSERT INTO proofs VALUES($1,$2,now()+interval '3 minutes') ON CONFLICT DO NOTHING", key, jti)
	if e != nil {
		return out, e
	}
	if tag.RowsAffected() == 0 {
		return out, BadProof
	}
	if used {
		var encrypted, fp []byte
		e = tx.QueryRow(ctx, `SELECT ciphertext,fingerprint FROM challenges c JOIN logins l ON l.id=c.login_id WHERE c.id=$1 AND attempt=$2 AND retry_until>clock_timestamp() AND l.active AND l.access_until>clock_timestamp() FOR SHARE OF l`, id, attempt).Scan(&encrypted, &fp)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, RetryExpired
		}
		if e != nil {
			return out, e
		}
		if !bytes.Equal(fp, digest(raw)) {
			return out, BadChallenge
		}
		data, e := s.box.Open(nil, nil, encrypted, []byte(id))
		if e != nil {
			return out, e
		}
		if e = json.Unmarshal(data, &out); e != nil {
			return out, e
		}
		return out, tx.Commit(ctx)
	}
	if !expires.After(time.Now()) {
		return out, BadChallenge
	}
	token, e := s.verifier.Verify(ctx, raw)
	if e != nil || token.Nonce != nonce || token.Subject == "" {
		return out, BadIdentity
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
	// The identity upsert serializes concurrent onboarding. Its user FK is checked at commit.
	candidate := uuid.NewString()
	e = tx.QueryRow(ctx, `INSERT INTO auth_identities(issuer,subject,user_id)
 VALUES('https://accounts.google.com',$1,$2) ON CONFLICT(issuer,subject)
 DO UPDATE SET subject=excluded.subject RETURNING user_id`, token.Subject, candidate).Scan(&out.User)
	if e != nil {
		return out, e
	}
	out.New = out.User == candidate
	_, e = tx.Exec(ctx, `INSERT INTO users(id,display_name,email) VALUES($1,$2,$3)
 ON CONFLICT(id) DO UPDATE SET display_name=coalesce(excluded.display_name,users.display_name),
 email=coalesce(excluded.email,users.email)`, out.User, claims.Name, claims.Email)
	if e != nil {
		return out, e
	}
	var other bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM logins WHERE user_id=$1 AND active AND refresh_until>now() AND (installation<>$2 OR device_key<>$3))`, out.User, device, key).Scan(&other)
	if e != nil {
		return out, e
	}
	if other {
		return out, Conflict
	}
	if _, e = tx.Exec(ctx, "UPDATE logins SET active=false WHERE user_id=$1 AND active", out.User); e != nil {
		return out, e
	}
	now := time.Now().UTC()
	out.Access = secret()
	out.Refresh = secret()
	out.AccessUntil = now.Add(15 * time.Minute)
	out.RefreshUntil = now.Add(30 * 24 * time.Hour)
	e = tx.QueryRow(ctx, `INSERT INTO logins(user_id,installation,device_key,access_hash,refresh_hash,access_until,refresh_until) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, out.User, device, key, digest(out.Access), digest(out.Refresh), out.AccessUntil, out.RefreshUntil).Scan(&out.ID)
	if e != nil {
		return out, e
	}
	data, e := json.Marshal(out)
	if e != nil {
		return out, e
	}
	sealed := s.box.Seal(nil, nil, data, []byte(id))
	_, e = tx.Exec(ctx, `UPDATE challenges SET consumed=true,attempt=$2,fingerprint=$3,ciphertext=$4,retry_until=clock_timestamp()+interval '2 minutes',login_id=$5 WHERE id=$1`, id, attempt, digest(raw), sealed, out.ID)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
