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

type SessionFeedback struct {
	Session     uuid.UUID `json:"sessionId"`
	Mood        string    `json:"mood"`
	SubmittedAt time.Time `json:"submittedAt"`
}

func validMood(mood string) bool {
	return mood == "neutral" || mood == "good" || mood == "great"
}

func (s *Service) SubmitFeedback(ctx context.Context, userID, session, mood string, submitted time.Time) (SessionFeedback, bool, error) {
	var result SessionFeedback
	clientID, err := uuid.Parse(session)
	if err != nil || clientID == uuid.Nil || !validMood(mood) || submitted.IsZero() {
		return result, false, InvalidFeedback
	}
	submitted = submitted.UTC().Truncate(time.Microsecond)
	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return result, false, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, false, err
	}
	defer tx.Rollback(ctx)
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return result, false, err
	}
	result, inserted, err := applyFeedback(ctx, tx, ownerIntID, clientID, mood, submitted)
	if err != nil {
		return result, inserted, err
	}
	return result, inserted, tx.Commit(ctx)
}

func applyFeedback(ctx context.Context, tx pgx.Tx, ownerIntID int64, clientID uuid.UUID, mood string, submitted time.Time) (SessionFeedback, bool, error) {
	var result SessionFeedback
	var serverID int64
	var started time.Time
	err := tx.QueryRow(ctx, `-- name: feedback_session
		SELECT server_id, started_at FROM focus_sessions WHERE owner_int_id=$1 AND client_id=$2`,
		ownerIntID, clientID).Scan(&serverID, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, false, SessionNotFound
	}
	if err != nil {
		return result, false, err
	}
	if submitted.Before(started) {
		return result, false, InvalidFeedback
	}
	tag, err := tx.Exec(ctx, `-- name: feedback_insert
		INSERT INTO focus_session_feedback(session_server_id,mood,submitted_at)
		VALUES ($1,$2,$3) ON CONFLICT (session_server_id) DO NOTHING`, serverID, mood, submitted)
	if err != nil {
		return result, false, err
	}
	if tag.RowsAffected() == 1 {
		return SessionFeedback{clientID, mood, submitted}, true, nil
	}
	result.Session = clientID
	err = tx.QueryRow(ctx, `-- name: feedback_existing
		SELECT mood, submitted_at FROM focus_session_feedback WHERE session_server_id=$1`,
		serverID).Scan(&result.Mood, &result.SubmittedAt)
	if err != nil {
		return result, false, err
	}
	result.SubmittedAt = result.SubmittedAt.UTC()
	if result.Mood != mood {
		return SessionFeedback{}, false, FeedbackExists
	}
	return result, false, nil
}
