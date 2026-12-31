package focus

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

var (
	InvalidFeedback = fault.New(fault.Invalid, "INVALID_FEEDBACK")
	FeedbackExists  = fault.New(fault.Conflict, "FEEDBACK_EXISTS")
)

// skippedMood comes with a session when the person closed the question. It isn't stored.
const skippedMood = "skipped"

func validMood(mood string) bool {
	return mood == "neutral" || mood == "good" || mood == "great"
}

// Feedback is the answer to how a session went.
type Feedback struct {
	Session     uuid.UUID `json:"sessionId"`
	Mood        string    `json:"mood"`
	SubmittedAt time.Time `json:"submittedAt"`
}

// SubmitFeedback saves the mood of a session that is already stored, and reports whether it is new.
func (s *Service) SubmitFeedback(ctx context.Context, userID, session, mood string, submitted time.Time) (result Feedback, added bool, err error) {
	clientID, ok := validFeedback(session, mood, submitted)
	if !ok {
		return result, false, InvalidFeedback
	}
	err = s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		result, added, err = saveFeedback(ctx, tx, clientID, mood, submitted)
		return err
	})
	return result, added, err
}

func validFeedback(session, mood string, submitted time.Time) (uuid.UUID, bool) {
	clientID, err := uuid.Parse(session)
	return clientID, err == nil && clientID != uuid.Nil && validMood(mood) && !submitted.IsZero()
}

// saveFeedback accepts the stored answer again, but not a different one.
func saveFeedback(ctx context.Context, tx Tx, clientID uuid.UUID, mood string, submitted time.Time) (Feedback, bool, error) {
	submitted = submitted.UTC().Truncate(time.Microsecond)
	session, err := tx.Session(ctx, clientID)
	if errors.Is(err, ErrNotFound) {
		return Feedback{}, false, SessionNotFound
	}
	if err != nil {
		return Feedback{}, false, err
	}
	if submitted.Before(session.StartedAt) {
		return Feedback{}, false, InvalidFeedback
	}
	added, err := tx.AddMood(ctx, session.ID, mood, submitted)
	if err != nil {
		return Feedback{}, false, err
	}
	if added {
		return Feedback{clientID, mood, submitted}, true, nil
	}
	stored, at, err := tx.Mood(ctx, session.ID)
	if err != nil {
		return Feedback{}, false, err
	}
	if stored != mood {
		return Feedback{}, false, FeedbackExists
	}
	return Feedback{clientID, stored, at.UTC()}, false, nil
}
