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
	CategoryID       *uuid.UUID   `json:"categoryId,omitempty"`
	StartedAt        time.Time    `json:"startedAt"`
	EndedAt          time.Time    `json:"endedAt"`
	DurationSeconds  int64        `json:"durationSeconds"`
	CompletionReason string       `json:"completionReason"`
	Mood             *string      `json:"mood,omitempty"`
	MoodSubmittedAt  *time.Time   `json:"moodSubmittedAt,omitempty"`
	Breaks           []FocusBreak `json:"breaks,omitempty"`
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

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return result, err
	}

	for _, in := range req.Sessions {
		sr, err := applyOneSession(ctx, tx, ownerIntID, in)
		if err != nil {
			return result, err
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
	return result, tx.Commit(ctx)
}

func applyOneSession(ctx context.Context, tx pgx.Tx, ownerIntID int64, in SyncSession) (SyncSessionResult, error) {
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
	}
	if err != nil || !session.valid() {
		return SyncSessionResult{ClientID: in.ClientID, Status: string(InvalidSession)}, nil
	}
	status, receipt, err := inSavepointReceipt(ctx, tx, func(sp pgx.Tx) (SessionReceipt, error) {
		return applyFocus(ctx, sp, ownerIntID, session)
	})
	if err != nil {
		return SyncSessionResult{}, err
	}
	return SyncSessionResult{ClientID: in.ClientID, ServerID: receipt.ServerID, Status: status}, nil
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
