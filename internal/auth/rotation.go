package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const Reauthenticate Fault = "REAUTH_REQUIRED"
const RecoveryExpired Fault = "REFRESH_RETRY_EXPIRED"

type lockedLogin struct {
	id, user, key  string
	active         bool
	current        []byte
	idle, absolute time.Time
}

// Resolve either token generation, then lock and read its current state in a fresh
// statement. Concurrent requests can discover a login before another rotation commits.
func lockRefresh(ctx context.Context, tx pgx.Tx, hash []byte) (lockedLogin, error) {
	var l lockedLogin
	err := tx.QueryRow(ctx, `SELECT id FROM logins WHERE refresh_hash=$1 UNION ALL
 SELECT login_id FROM spent_refresh_tokens WHERE token_hash=$1 LIMIT 1`, hash).Scan(&l.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, Reauthenticate
	}
	if err != nil {
		return l, err
	}
	err = tx.QueryRow(ctx, `SELECT user_id,device_key,active,refresh_hash,refresh_until,absolute_until FROM logins WHERE id=$1 FOR UPDATE`, l.id).Scan(&l.user, &l.key, &l.active, &l.current, &l.idle, &l.absolute)
	return l, err
}
func (s *Service) authorizeProof(ctx context.Context, tx pgx.Tx, key, raw, path string) error {
	id, err := proof(raw, key, strings.TrimSuffix(s.proofURL, "/google")+path)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, "INSERT INTO proofs VALUES ($1,$2,now()+interval '3 minutes') ON CONFLICT DO NOTHING", key, id)
	if err == nil && tag.RowsAffected() == 0 {
		return BadProof
	}
	return err
}
func (s *Service) Refresh(ctx context.Context, token, attempt, rawProof string) (Login, error) {
	var result Login
	if token == "" || uuid.Validate(attempt) != nil {
		return result, Invalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	hash := digest(token)
	l, err := lockRefresh(ctx, tx, hash)
	if err != nil {
		return result, err
	}
	if err = s.authorizeProof(ctx, tx, l.key, rawProof, "/refresh"); err != nil {
		return result, err
	}
	now := time.Now().UTC()
	if !l.active || !now.Before(l.idle) || !now.Before(l.absolute) {
		return result, Reauthenticate
	}
	if !bytes.Equal(hash, l.current) {
		var same bool
		var successor, sealed []byte
		var deadline time.Time
		err = tx.QueryRow(ctx, "SELECT attempt=$2,successor_hash,response,retry_until FROM spent_refresh_tokens WHERE token_hash=$1", hash, attempt).Scan(&same, &successor, &sealed, &deadline)
		if err != nil {
			return result, err
		}
		if !same {
			if _, err = tx.Exec(ctx, "UPDATE logins SET active=false WHERE id=$1", l.id); err != nil {
				return result, err
			}
			if err = tx.Commit(ctx); err != nil {
				return result, err
			}
			return result, Reauthenticate
		}
		if !now.Before(deadline) || sealed == nil || !bytes.Equal(successor, l.current) {
			return result, RecoveryExpired
		}
		data, err := s.box.Open(nil, nil, sealed, hash)
		if err != nil {
			return result, err
		}
		if err = json.Unmarshal(data, &result); err != nil {
			return result, err
		}
		return result, tx.Commit(ctx)
	}
	result = Login{User: l.user, ID: l.id, Access: secret(), Refresh: secret(), AccessUntil: now.Add(15 * time.Minute), RefreshUntil: now.Add(30 * 24 * time.Hour)}
	if result.RefreshUntil.After(l.absolute) {
		result.RefreshUntil = l.absolute.UTC()
	}
	if result.AccessUntil.After(result.RefreshUntil) {
		result.AccessUntil = result.RefreshUntil
	}
	data, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	successor := digest(result.Refresh)
	_, err = tx.Exec(ctx, "INSERT INTO spent_refresh_tokens VALUES($1,$2,$3,$4,$5,$6)", hash, l.id, attempt, successor, s.box.Seal(nil, nil, data, hash), now.Add(2*time.Minute))
	if err != nil {
		return result, err
	}
	_, err = tx.Exec(ctx, "UPDATE logins SET refresh_hash=$2,access_hash=$3,refresh_until=$4,access_until=$5 WHERE id=$1", l.id, successor, digest(result.Access), result.RefreshUntil, result.AccessUntil)
	if err != nil {
		return result, err
	}
	_, err = tx.Exec(ctx, "DELETE FROM challenges WHERE login_id=$1", l.id)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func (s *Service) Logout(ctx context.Context, bearer, token, rawProof string) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id string
	if bearer != "" {
		err = tx.QueryRow(ctx, "SELECT id FROM logins WHERE access_hash=$1 AND access_until>clock_timestamp() FOR UPDATE", digest(bearer)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return Unauthorized
		}
		if err != nil {
			return err
		}
	} else {
		if token == "" {
			return Invalid
		}
		l, err := lockRefresh(ctx, tx, digest(token))
		if err != nil {
			return err
		}
		if err = s.authorizeProof(ctx, tx, l.key, rawProof, "/logout"); err != nil {
			return err
		}
		id = l.id
	}
	if _, err = tx.Exec(ctx, "UPDATE logins SET active=false WHERE id=$1", id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
