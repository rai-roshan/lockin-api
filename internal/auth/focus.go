package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const InvalidBatch Fault = "INVALID_SESSION_BATCH"
const SessionConflict Fault = "SESSION_CONFLICT"

type FocusEvent struct {
	ID         uuid.UUID  `json:"id"`
	Sequence   int        `json:"sequence"`
	Action     string     `json:"action"`
	Timestamp  time.Time  `json:"timestamp"`
	Name       *string    `json:"name,omitempty"`
	Duration   *int64     `json:"durationSeconds,omitempty"`
	CategoryID *uuid.UUID `json:"categoryId,omitempty"`
}
type Batch struct {
	Events []FocusEvent `json:"events"`
}
type Receipt struct {
	Session uuid.UUID   `json:"sessionId"`
	Events  []uuid.UUID `json:"eventIds"`
}

func (b Batch) valid() bool {
	if len(b.Events) != 2 {
		return false
	}
	a, z := b.Events[0], b.Events[1]
	if a.ID == uuid.Nil || z.ID == uuid.Nil || a.ID == z.ID {
		return false
	}
	if a.Sequence != 1 || z.Sequence != 2 || a.Action != "create_start" {
		return false
	}
	if a.Name == nil || strings.TrimSpace(*a.Name) == "" || utf8.RuneCountInString(*a.Name) > 1024 || strings.ContainsRune(*a.Name, 0) {
		return false
	}
	if z.Name != nil || z.Duration != nil || z.CategoryID != nil || a.Duration == nil ||
		(a.CategoryID != nil && *a.CategoryID == uuid.Nil) {
		return false
	}
	seconds := *a.Duration
	if seconds <= 0 || seconds > 2147483640 || seconds%60 != 0 {
		return false
	}
	if a.Timestamp.IsZero() || a.Timestamp.Nanosecond()%1000 != 0 || z.Timestamp.Nanosecond()%1000 != 0 {
		return false
	}
	deadline := a.Timestamp.Add(time.Duration(seconds) * time.Second)
	switch z.Action {
	case "end":
		return z.Timestamp.Equal(deadline)
	case "finish_early":
		return !z.Timestamp.Before(a.Timestamp) && z.Timestamp.Before(deadline)
	default:
		return false
	}
}
func (s *Service) SyncFocus(ctx context.Context, userID, session string, batch Batch) (Receipt, error) {
	var receipt Receipt
	id, err := uuid.Parse(session)
	if err != nil || id == uuid.Nil || !batch.valid() {
		return receipt, InvalidBatch
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback(ctx)
	owner, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return receipt, err
	}
	receipt, err = applyFocus(ctx, tx, owner, id, batch)
	if err != nil {
		return receipt, err
	}
	return receipt, tx.Commit(ctx)
}

// applyFocus writes one already-validated session within an open transaction or savepoint, under a
// held owner lock. It is shared by the single-session endpoint and the bulk /v1/sync endpoint, and
// does not begin or commit the transaction itself.
func applyFocus(ctx context.Context, tx pgx.Tx, owner string, id uuid.UUID, batch Batch) (Receipt, error) {
	var receipt Receipt
	a, z := batch.Events[0], batch.Events[1]
	a.Timestamp = a.Timestamp.UTC()
	z.Timestamp = z.Timestamp.UTC()
	pa, err := json.Marshal(a)
	if err != nil {
		return receipt, err
	}
	pz, err := json.Marshal(z)
	if err != nil {
		return receipt, err
	}
	var matches, collision bool
	err = tx.QueryRow(ctx, `SELECT
 COALESCE((SELECT event_fingerprint = sha256(convert_to('v1:' || jsonb_build_array($3::jsonb,$4::jsonb)::text,'UTF8'))
     FROM focus_sessions WHERE owner_id=$1 AND id=$2),
     (SELECT count(*)=2 FROM session_events WHERE owner_id=$1 AND session_id=$2 AND payload IN ($3::jsonb,$4::jsonb))),
 EXISTS(SELECT FROM focus_sessions WHERE owner_id=$1 AND (id=$2 OR ($5::timestamptz<$6::timestamptz AND started_at<ended_at AND started_at<$6 AND ended_at>$5))) OR
 EXISTS(SELECT FROM focus_sessions WHERE owner_id=$1 AND (start_event_id IN ($7,$8) OR end_event_id IN ($7,$8))) OR
 EXISTS(SELECT FROM session_events WHERE owner_id=$1 AND id IN ($7,$8))`, owner, id, pa, pz, a.Timestamp, z.Timestamp, a.ID, z.ID).Scan(&matches, &collision)
	if err != nil {
		return receipt, err
	}
	if !matches {
		if collision {
			return receipt, SessionConflict
		}
		if a.CategoryID != nil {
			var owned bool
			err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM focus_categories WHERE owner_id=$1 AND id=$2)", owner, *a.CategoryID).Scan(&owned)
			if err != nil {
				return receipt, err
			}
			if !owned {
				return receipt, InvalidBatch
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO focus_sessions(owner_id,id,name,started_at,ended_at,duration_seconds,completion_reason,start_event_id,end_event_id,event_fingerprint,category_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,sha256(convert_to('v1:' || jsonb_build_array($10::jsonb,$11::jsonb)::text,'UTF8')),$12)`, owner, id, *a.Name, a.Timestamp, z.Timestamp, *a.Duration, z.Action, a.ID, z.ID, pa, pz, a.CategoryID)
		if err != nil {
			return receipt, err
		}
		_, err = tx.Exec(ctx, "INSERT INTO session_events(owner_id,id,session_id,sequence,payload) VALUES ($1,$2,$3,1,$4),($1,$5,$3,2,$6)", owner, a.ID, id, pa, z.ID, pz)
		if err != nil {
			return receipt, err
		}
	}
	return Receipt{id, []uuid.UUID{a.ID, z.ID}}, nil
}

// lockOwner locks a user's row so one device's concurrent uploads serialise: a retry that
// arrives while the first write is still open sees that write instead of a duplicate-key error.
// The session was already validated by the middleware, so no token is re-checked here.
func lockOwner(ctx context.Context, tx pgx.Tx, userID string) (string, error) {
	var owner string
	err := tx.QueryRow(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", userID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Unauthorized
	}
	return owner, err
}
