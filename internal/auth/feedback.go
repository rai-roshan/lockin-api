package auth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	InvalidFeedback Fault = "INVALID_FEEDBACK"
	SessionNotFound Fault = "SESSION_NOT_FOUND"
	FeedbackExists  Fault = "FEEDBACK_EXISTS"
)

// SessionFeedback is the optional, write-once answer to "How did that session feel?".
type SessionFeedback struct {
	Session     uuid.UUID `json:"sessionId"`
	Mood        string    `json:"mood"`
	SubmittedAt time.Time `json:"submittedAt"`
}

func validMood(mood string) bool {
	return mood == "neutral" || mood == "good" || mood == "great"
}

// SubmitFeedback stores the first answer for a session. Repeating the same mood returns the
// stored answer (inserted=false); a different mood after one is stored is FeedbackExists.
func (s *Service) SubmitFeedback(ctx context.Context, userID, session, mood string, submitted time.Time) (SessionFeedback, bool, error) {
	var result SessionFeedback
	id, err := uuid.Parse(session)
	if err != nil || id == uuid.Nil || !validMood(mood) || submitted.IsZero() {
		return result, false, InvalidFeedback
	}
	submitted = submitted.UTC().Truncate(time.Microsecond)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, false, err
	}
	defer tx.Rollback(ctx)
	owner, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return result, false, err
	}
	result, inserted, err := applyFeedback(ctx, tx, owner, id, mood, submitted)
	if err != nil {
		return result, inserted, err
	}
	return result, inserted, tx.Commit(ctx)
}

// applyFeedback stores one validated answer within an open transaction or savepoint, under a held
// owner lock. It is shared by the single-session endpoint and the bulk /v1/sync endpoint, and does
// not begin or commit the transaction itself. A mood co-submitted with its session in /v1/sync
// finds the session row already present, because sessions are applied before feedback.
func applyFeedback(ctx context.Context, tx pgx.Tx, owner string, id uuid.UUID, mood string, submitted time.Time) (SessionFeedback, bool, error) {
	var result SessionFeedback
	var started time.Time
	err := tx.QueryRow(ctx, "SELECT started_at FROM focus_sessions WHERE owner_id=$1 AND id=$2", owner, id).Scan(&started)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, false, SessionNotFound
	}
	if err != nil {
		return result, false, err
	}
	// The answer's time comes from the phone's clock and cannot predate the session.
	// We do not cap how far ahead it may be: nothing reads submittedAt, and rejecting a
	// future time only lost answers from phones whose clock was set wrong.
	if submitted.Before(started) {
		return result, false, InvalidFeedback
	}
	tag, err := tx.Exec(ctx, `INSERT INTO focus_session_feedback(owner_id,session_id,mood,submitted_at)
VALUES ($1,$2,$3,$4) ON CONFLICT (owner_id,session_id) DO NOTHING`, owner, id, mood, submitted)
	if err != nil {
		return result, false, err
	}
	if tag.RowsAffected() == 1 {
		return SessionFeedback{id, mood, submitted}, true, nil
	}
	result.Session = id
	err = tx.QueryRow(ctx, "SELECT mood, submitted_at FROM focus_session_feedback WHERE owner_id=$1 AND session_id=$2", owner, id).Scan(&result.Mood, &result.SubmittedAt)
	if err != nil {
		return result, false, err
	}
	result.SubmittedAt = result.SubmittedAt.UTC()
	if result.Mood != mood {
		return SessionFeedback{}, false, FeedbackExists
	}
	return result, false, nil
}
