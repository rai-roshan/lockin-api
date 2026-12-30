package focus

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

var (
	InvalidSession  = fault.New(fault.Invalid, "INVALID_SESSION")
	SessionConflict = fault.New(fault.Conflict, "SESSION_CONFLICT")
	SessionNotFound = fault.New(fault.NotFound, "SESSION_NOT_FOUND")
)

// maxClockLead is how far a phone's clock may run ahead of the server's. A session further in the
// future would hold the streak's last day there, and show no current streak until that day.
const maxClockLead = 24 * time.Hour

// finishedEarly is the completion reason of a session that ended before its planned time. The other
// reason is "end".
const finishedEarly = "finish_early"

type Session struct {
	ClientID         uuid.UUID  `json:"clientId"`
	Name             string     `json:"name"`
	CategoryID       *int64     `json:"categoryId,omitempty"`
	StartedAt        time.Time  `json:"startedAt"`
	EndedAt          time.Time  `json:"endedAt"`
	DurationSeconds  int64      `json:"durationSeconds"`
	CompletionReason string     `json:"completionReason"`
	Mood             *string    `json:"mood,omitempty"`
	MoodSubmittedAt  *time.Time `json:"moodSubmittedAt,omitempty"`
	Breaks           []Break    `json:"breaks,omitempty"`
	// ExtendedSeconds is focus time after the planned end, until the person finished the session.
	ExtendedSeconds int64 `json:"extendedSeconds,omitempty"`
}

// PlannedEnd is where the planned focus time ran out, and where extra time begins.
func (s Session) PlannedEnd() time.Time {
	return s.EndedAt.Add(-time.Duration(s.ExtendedSeconds) * time.Second)
}

func (s Session) valid() bool {
	if s.ClientID == uuid.Nil {
		return false
	}
	name := strings.TrimSpace(s.Name)
	if name == "" || utf8.RuneCountInString(name) > 1024 || strings.ContainsRune(name, 0) {
		return false
	}
	if s.CategoryID != nil && *s.CategoryID <= 0 {
		return false
	}
	if s.DurationSeconds <= 0 || s.DurationSeconds > 86400 || s.DurationSeconds%60 != 0 {
		return false
	}
	if s.StartedAt.IsZero() || s.StartedAt.Nanosecond()%1000 != 0 || s.EndedAt.Nanosecond()%1000 != 0 {
		return false
	}
	if s.EndedAt.Sub(s.StartedAt) > MaxSessionSpan {
		return false
	}
	if s.ExtendedSeconds < 0 || s.ExtendedSeconds > int64(MaxSessionSpan/time.Second) {
		return false
	}
	if len(s.Breaks) > maxBreaks {
		return false
	}
	// Breaks belong to the planned time, so none may reach into the extra time.
	away, ok := breakTime(s.Breaks, s.StartedAt, s.PlannedEnd())
	if !ok {
		return false
	}
	// DurationSeconds is the planned focus time, so breaks move the end.
	deadline := s.StartedAt.Add(time.Duration(s.DurationSeconds)*time.Second + away)
	switch s.CompletionReason {
	case "end":
		if !s.PlannedEnd().Equal(deadline) {
			return false
		}
	case finishedEarly:
		if s.ExtendedSeconds != 0 || s.EndedAt.Before(s.StartedAt) || !s.EndedAt.Before(deadline) {
			return false
		}
	default:
		return false
	}
	if s.Mood != nil {
		if !validMood(*s.Mood) && *s.Mood != skippedMood {
			return false
		}
		if s.MoodSubmittedAt == nil || s.MoodSubmittedAt.IsZero() {
			return false
		}
		if s.MoodSubmittedAt.Before(s.StartedAt) {
			return false
		}
	}
	return true
}

// focused is the time spent in the session, breaks left out.
func (s Session) focused() time.Duration {
	away, _ := breakTime(s.Breaks, s.StartedAt, s.EndedAt)
	return s.EndedAt.Sub(s.StartedAt) - away
}

// savedSession is a session that was just stored, and the key of its category, if it has one.
type savedSession struct {
	Session
	category string
}

// saveSession stores a session that is valid. Uploading one again is safe: it returns the ID it has,
// and no savedSession.
func saveSession(ctx context.Context, tx Tx, session Session) (id int64, saved *savedSession, err error) {
	session.Name = strings.TrimSpace(session.Name)
	session.StartedAt, session.EndedAt = session.StartedAt.UTC(), session.EndedAt.UTC()

	existing, err := tx.Session(ctx, session.ClientID)
	if err == nil {
		// The first upload's reply can be lost, and the answer picked before the retry. Save it now:
		// the app deletes its copy once this session is "ok".
		return existing.ID, nil, saveMood(ctx, tx, existing.ID, session)
	}
	if !errors.Is(err, ErrNotFound) {
		return 0, nil, err
	}

	var key string
	if session.CategoryID != nil {
		category, err := tx.Category(ctx, *session.CategoryID)
		if errors.Is(err, ErrNotFound) {
			return 0, nil, InvalidSession
		}
		if err != nil {
			return 0, nil, err
		}
		// A phone that was offline when the category was deleted can still upload its sessions.
		if category.ArchivedAt != nil && !session.EndedAt.After(*category.ArchivedAt) {
			return 0, nil, CategoryDeleted
		}
		if key = category.Key; key == "" { // from before the key_word backfill
			key = CategoryKey(category.Name)
		}
	}

	if session.EndedAt.After(session.StartedAt) {
		overlaps, err := tx.Overlaps(ctx, session.StartedAt, session.EndedAt)
		if err != nil {
			return 0, nil, err
		}
		if overlaps {
			return 0, nil, SessionConflict
		}
	}

	id, err = tx.AddSession(ctx, session)
	if err != nil {
		return 0, nil, err
	}
	if err := saveMood(ctx, tx, id, session); err != nil {
		return 0, nil, err
	}
	return id, &savedSession{session, key}, nil
}

// saveMood stores the answer sent with a session, if there is one. The first stored answer stands.
func saveMood(ctx context.Context, tx Tx, id int64, session Session) error {
	if session.Mood == nil || *session.Mood == skippedMood {
		return nil
	}
	_, err := tx.AddMood(ctx, id, *session.Mood, session.MoodSubmittedAt.UTC().Truncate(time.Microsecond))
	return err
}
