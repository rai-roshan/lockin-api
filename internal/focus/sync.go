package focus

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

var SyncTooLarge = fault.New(fault.TooLarge, "SYNC_TOO_LARGE")

const (
	MaxSyncSessions = 25
	MaxSyncFeedback = 25
)

type SyncRequest struct {
	Sessions []SyncSession  `json:"sessions"`
	Feedback []SyncFeedback `json:"feedback"`
}

// SyncSession is a Session whose ID is not checked yet, so a bad one fails alone, not the whole upload.
type SyncSession struct {
	ClientID         string     `json:"clientId"`
	Name             string     `json:"name"`
	CategoryID       *int64     `json:"categoryId,omitempty"`
	StartedAt        time.Time  `json:"startedAt"`
	EndedAt          time.Time  `json:"endedAt"`
	DurationSeconds  int64      `json:"durationSeconds"`
	CompletionReason string     `json:"completionReason"`
	Mood             *string    `json:"mood,omitempty"`
	MoodSubmittedAt  *time.Time `json:"moodSubmittedAt,omitempty"`
	Breaks           []Break    `json:"breaks,omitempty"`
	ExtendedSeconds  int64      `json:"extendedSeconds,omitempty"`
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

// Sync saves finished sessions and moods. Each item succeeds or fails alone, with "ok" or the fault's
// code as its status; any other error undoes the whole upload.
func (s *Service) Sync(ctx context.Context, userID string, req SyncRequest) (SyncResult, error) {
	if len(req.Sessions) > MaxSyncSessions || len(req.Feedback) > MaxSyncFeedback {
		return SyncResult{}, SyncTooLarge
	}
	result := SyncResult{
		Sessions: make([]SyncSessionResult, 0, len(req.Sessions)),
		Feedback: make([]SyncFeedbackResult, 0, len(req.Feedback)),
	}
	var added []*savedSession
	err := s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		for _, in := range req.Sessions {
			out, saved, err := uploadSession(ctx, tx, in)
			if err != nil {
				return err
			}
			if saved != nil {
				added = append(added, saved)
			}
			result.Sessions = append(result.Sessions, out)
		}
		for _, in := range req.Feedback {
			status, err := uploadFeedback(ctx, tx, in)
			if err != nil {
				return err
			}
			result.Feedback = append(result.Feedback, SyncFeedbackResult{in.SessionClientID, status})
		}
		if len(added) == 0 {
			return nil
		}
		return refreshStreak(ctx, tx) // once per upload, not per session
	})
	if err != nil {
		return SyncResult{}, err
	}
	for _, session := range added {
		s.recorder.SessionSaved(ctx, session.category, session.CompletionReason == finishedEarly, session.focused())
	}
	return result, nil
}

// uploadSession saves a session. The savedSession is nil unless this call stored a new one.
func uploadSession(ctx context.Context, tx Tx, in SyncSession) (SyncSessionResult, *savedSession, error) {
	result := SyncSessionResult{ClientID: in.ClientID}
	clientID, err := uuid.Parse(in.ClientID)
	session := Session{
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
		result.Status = InvalidSession.Code
		return result, nil, nil
	}
	var id int64
	var saved *savedSession
	result.Status, err = attempt(ctx, tx, func() error {
		id, saved, err = saveSession(ctx, tx, session)
		return err
	})
	result.ServerID = id
	return result, saved, err
}

func uploadFeedback(ctx context.Context, tx Tx, in SyncFeedback) (status string, err error) {
	clientID, ok := validFeedback(in.SessionClientID, in.Mood, in.SubmittedAt)
	if !ok {
		return InvalidFeedback.Code, nil
	}
	return attempt(ctx, tx, func() error {
		_, _, err := saveFeedback(ctx, tx, clientID, in.Mood, in.SubmittedAt)
		return err
	})
}

// attempt runs one item of an upload and turns a fault into its status.
func attempt(ctx context.Context, tx Tx, save func() error) (status string, err error) {
	err = tx.Savepoint(ctx, save)
	var f fault.Fault
	if errors.As(err, &f) {
		return f.Code, nil
	}
	return "ok", err
}
