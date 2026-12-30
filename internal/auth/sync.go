package auth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const SyncTooLarge Fault = "SYNC_TOO_LARGE"

const (
	MaxSyncSessions = 25
	MaxSyncFeedback = 25
)

type SyncRequest struct {
	Sessions []SyncSession  `json:"sessions"`
	Feedback []SyncFeedback `json:"feedback"`
}

type SyncSession struct {
	ClientID         string       `json:"clientId"`
	Name             string       `json:"name"`
	CategoryID       *int64       `json:"categoryId,omitempty"`
	StartedAt        time.Time    `json:"startedAt"`
	EndedAt          time.Time    `json:"endedAt"`
	DurationSeconds  int64        `json:"durationSeconds"`
	CompletionReason string       `json:"completionReason"`
	Mood             *string      `json:"mood,omitempty"`
	MoodSubmittedAt  *time.Time   `json:"moodSubmittedAt,omitempty"`
	Breaks           []FocusBreak `json:"breaks,omitempty"`
	ExtendedSeconds  int64        `json:"extendedSeconds,omitempty"`
}

type SyncFeedback struct {
	SessionClientID string    `json:"sessionClientId"`
	Mood            string    `json:"mood"`
	SubmittedAt     time.Time `json:"submittedAt"`
}

type SyncSessionResult struct {
	ClientID string `json:"clientId"`
	ServerID int64  `json:"serverId"`
	Status   string `json:"status"`
}

type SyncFeedbackResult struct {
	SessionClientID string `json:"sessionClientId"`
	Status          string `json:"status"`
}

type SyncResult struct {
	Sessions []SyncSessionResult  `json:"sessions"`
	Feedback []SyncFeedbackResult `json:"feedback"`
}

func (s *Service) Sync(ctx context.Context, userID string, req SyncRequest) (SyncResult, error) {
	var result SyncResult
	if len(req.Sessions) > MaxSyncSessions || len(req.Feedback) > MaxSyncFeedback {
		return result, SyncTooLarge
	}
	result.Sessions = make([]SyncSessionResult, 0, len(req.Sessions))
	result.Feedback = make([]SyncFeedbackResult, 0, len(req.Feedback))

	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return result, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return result, err
	}

	var saved []savedSession
	for _, in := range req.Sessions {
		sr, inserted, err := applyOneSession(ctx, tx, ownerIntID, in)
		if err != nil {
			return result, err
		}
		if inserted != nil {
			saved = append(saved, *inserted)
		}
		result.Sessions = append(result.Sessions, sr)
	}
	for _, in := range req.Feedback {
		status, err := applyOneFeedback(ctx, tx, ownerIntID, in)
		if err != nil {
			return result, err
		}
		result.Feedback = append(result.Feedback, SyncFeedbackResult{SessionClientID: in.SessionClientID, Status: status})
	}

	// Keep the maintained streak in step with the sessions just written. One recompute per sync
	// (not per session), under the owner lock this tx already holds. Skipped until the user's time
	// zone is known — the first /v1/focus-stats read stores it and recomputes then.
	if len(saved) > 0 {
		var tz *string
		if err := tx.QueryRow(ctx, `-- name: time_zone_read
		SELECT time_zone FROM users WHERE int_id=$1`, ownerIntID).Scan(&tz); err != nil {
			return result, err
		}
		if tz != nil && *tz != "" {
			if _, _, _, err := recomputeStreak(ctx, tx, ownerIntID, *tz); err != nil {
				return result, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	for _, session := range saved {
		s.product.SessionSaved(ctx, session.category, session.endedEarly, session.focused)
	}
	return result, nil
}

// savedSession is what the metrics need to know about a session written by a sync.
type savedSession struct {
	category   string
	endedEarly bool
	focused    time.Duration
}

// applyOneSession saves a session. The savedSession is nil unless this call wrote a new row.
func applyOneSession(ctx context.Context, tx pgx.Tx, ownerIntID int64, in SyncSession) (SyncSessionResult, *savedSession, error) {
	clientID, err := uuid.Parse(in.ClientID)
	session := FocusSession{
		ClientID:         clientID,
		Name:             in.Name,
		CategoryID:       in.CategoryID,
		StartedAt:        in.StartedAt,
		EndedAt:          in.EndedAt,
		DurationSeconds:  in.DurationSeconds,
		CompletionReason: in.CompletionReason,
		Mood:             in.Mood,
		MoodSubmittedAt:  in.MoodSubmittedAt,
		Breaks:           in.Breaks,
		ExtendedSeconds:  in.ExtendedSeconds,
	}
	if err != nil || !session.valid() || time.Until(session.EndedAt) > maxClockLead {
		return SyncSessionResult{ClientID: in.ClientID, Status: string(InvalidSession)}, nil, nil
	}
	status, receipt, err := inSavepointReceipt(ctx, tx, func(sp pgx.Tx) (SessionReceipt, error) {
		return applyFocus(ctx, sp, ownerIntID, session)
	})
	if err != nil {
		return SyncSessionResult{}, nil, err
	}
	result := SyncSessionResult{ClientID: in.ClientID, ServerID: receipt.ServerID, Status: status}
	if !receipt.Inserted {
		return result, nil, nil
	}
	return result, &savedSession{receipt.Category, session.CompletionReason == "finish_early", session.focused()}, nil
}

func applyOneFeedback(ctx context.Context, tx pgx.Tx, ownerIntID int64, in SyncFeedback) (string, error) {
	clientID, err := uuid.Parse(in.SessionClientID)
	if err != nil || clientID == uuid.Nil || !validMood(in.Mood) || in.SubmittedAt.IsZero() {
		return string(InvalidFeedback), nil
	}
	submitted := in.SubmittedAt.UTC().Truncate(time.Microsecond)
	return inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		_, _, e := applyFeedback(ctx, sp, ownerIntID, clientID, in.Mood, submitted)
		return e
	})
}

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

func inSavepointReceipt(ctx context.Context, tx pgx.Tx, apply func(pgx.Tx) (SessionReceipt, error)) (string, SessionReceipt, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", SessionReceipt{}, err
	}
	receipt, err := apply(sp)
	if err != nil {
		_ = sp.Rollback(ctx)
		var fault Fault
		if errors.As(err, &fault) {
			return string(fault), SessionReceipt{}, nil
		}
		return "", SessionReceipt{}, err
	}
	if err := sp.Commit(ctx); err != nil {
		return "", SessionReceipt{}, err
	}
	return "ok", receipt, nil
}
