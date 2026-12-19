package auth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SyncTooLarge is returned when a single /v1/sync request carries more items than a call may hold.
const SyncTooLarge Fault = "SYNC_TOO_LARGE"

// Per-request caps. The phone sends any overflow in the next call. These keep one request small
// enough to stay within the server's body limit even with maximum-length session names.
const (
	MaxSyncSessions = 25
	MaxSyncFeedback = 25
)

// SyncRequest is a batch of finished sessions and mood answers uploaded in one call.
type SyncRequest struct {
	Sessions []SyncSession  `json:"sessions"`
	Feedback []SyncFeedback `json:"feedback"`
}

// SyncSession is one finished session: the same two-event batch the single endpoint takes.
type SyncSession struct {
	ID     string       `json:"id"`
	Events []FocusEvent `json:"events"`
}

// SyncFeedback is one mood answer, keyed by its session.
type SyncFeedback struct {
	SessionID   string    `json:"sessionId"`
	Mood        string    `json:"mood"`
	SubmittedAt time.Time `json:"submittedAt"`
}

// SyncItemResult reports one item's outcome: "ok", or the fault code the single endpoints use.
type SyncSessionResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type SyncFeedbackResult struct {
	SessionID string `json:"sessionId"`
	Status    string `json:"status"`
}

type SyncResult struct {
	Sessions []SyncSessionResult  `json:"sessions"`
	Feedback []SyncFeedbackResult `json:"feedback"`
}

// Sync uploads a batch of sessions and mood answers in one transaction under one owner lock.
// Sessions are applied first, so a mood co-submitted with its session finds the session present.
// Each item is applied in its own savepoint, so one item's fault never fails the others: its code
// is reported in the result and the rest proceed. A real database error fails the whole request.
func (s *Service) Sync(ctx context.Context, userID string, req SyncRequest) (SyncResult, error) {
	var result SyncResult
	if len(req.Sessions) > MaxSyncSessions || len(req.Feedback) > MaxSyncFeedback {
		return result, SyncTooLarge
	}
	result.Sessions = make([]SyncSessionResult, 0, len(req.Sessions))
	result.Feedback = make([]SyncFeedbackResult, 0, len(req.Feedback))

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	owner, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return result, err
	}

	for _, in := range req.Sessions {
		status, err := applyOneSession(ctx, tx, owner, in)
		if err != nil {
			return result, err
		}
		result.Sessions = append(result.Sessions, SyncSessionResult{ID: in.ID, Status: status})
	}
	for _, in := range req.Feedback {
		status, err := applyOneFeedback(ctx, tx, owner, in)
		if err != nil {
			return result, err
		}
		result.Feedback = append(result.Feedback, SyncFeedbackResult{SessionID: in.SessionID, Status: status})
	}
	return result, tx.Commit(ctx)
}

// applyOneSession runs one session in a savepoint. It returns "ok" or a fault code for an outcome
// that belongs in the response, and a non-nil error only for a real database failure.
func applyOneSession(ctx context.Context, tx pgx.Tx, owner string, in SyncSession) (string, error) {
	id, err := uuid.Parse(in.ID)
	batch := Batch{Events: in.Events}
	if err != nil || id == uuid.Nil || !batch.valid() {
		return string(InvalidBatch), nil
	}
	return inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		_, e := applyFocus(ctx, sp, owner, id, batch)
		return e
	})
}

func applyOneFeedback(ctx context.Context, tx pgx.Tx, owner string, in SyncFeedback) (string, error) {
	id, err := uuid.Parse(in.SessionID)
	if err != nil || id == uuid.Nil || !validMood(in.Mood) || in.SubmittedAt.IsZero() {
		return string(InvalidFeedback), nil
	}
	submitted := in.SubmittedAt.UTC().Truncate(time.Microsecond)
	return inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		_, _, e := applyFeedback(ctx, sp, owner, id, in.Mood, submitted)
		return e
	})
}

// inSavepoint runs apply in a nested transaction. A fault rolls the savepoint back and is reported
// as its code; success releases it; a real database error is returned so the caller can abort.
func inSavepoint(ctx context.Context, tx pgx.Tx, apply func(pgx.Tx) error) (string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	if err := apply(sp); err != nil {
		_ = sp.Rollback(ctx)
		var fault Fault
		if errors.As(err, &fault) {
			return string(fault), nil
		}
		return "", err
	}
	if err := sp.Commit(ctx); err != nil {
		return "", err
	}
	return "ok", nil
}
