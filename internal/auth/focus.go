package auth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const InvalidSession Fault = "INVALID_SESSION"
const SessionConflict Fault = "SESSION_CONFLICT"

// maxClockLead is how far a phone's clock may run ahead of the server's. A session further in the
// future would hold the streak's last day there, and show no current streak until that day.
const maxClockLead = 24 * time.Hour

type FocusSession struct {
	ClientID         uuid.UUID    `json:"clientId"`
	Name             string       `json:"name"`
	CategoryID       *int64       `json:"categoryId,omitempty"`
	StartedAt        time.Time    `json:"startedAt"`
	EndedAt          time.Time    `json:"endedAt"`
	DurationSeconds  int64        `json:"durationSeconds"`
	CompletionReason string       `json:"completionReason"`
	Mood             *string      `json:"mood,omitempty"`
	MoodSubmittedAt  *time.Time   `json:"moodSubmittedAt,omitempty"`
	Breaks           []FocusBreak `json:"breaks,omitempty"`
	// ExtendedSeconds is focus time after the planned end, until the person finished the session.
	ExtendedSeconds int64 `json:"extendedSeconds,omitempty"`
}

type SessionReceipt struct {
	ClientID string `json:"clientId"`
	ServerID int64  `json:"serverId"`
	Inserted bool   `json:"-"` // true only when this call wrote a new row (not an idempotent replay)
	Category string `json:"-"` // the category's key when Inserted, or empty without a category
}

// plannedEnd is where the planned focus time ran out, and where extra time begins.
func (s FocusSession) plannedEnd() time.Time {
	return s.EndedAt.Add(-time.Duration(s.ExtendedSeconds) * time.Second)
}

func validSessionMood(mood string) bool {
	return mood == "neutral" || mood == "good" || mood == "great" || mood == "skipped"
}

func (s FocusSession) valid() bool {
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
	if s.EndedAt.Sub(s.StartedAt) > maxSessionSpan {
		return false
	}
	if s.ExtendedSeconds < 0 || s.ExtendedSeconds > int64(maxSessionSpan/time.Second) {
		return false
	}
	if len(s.Breaks) > maxBreaks {
		return false
	}
	// Breaks belong to the planned time, so none may reach into the extra time.
	away, ok := breakTime(s.Breaks, s.StartedAt, s.plannedEnd())
	if !ok {
		return false
	}
	// DurationSeconds is the planned focus time, so breaks move the end.
	deadline := s.StartedAt.Add(time.Duration(s.DurationSeconds)*time.Second + away)
	switch s.CompletionReason {
	case "end":
		if !s.plannedEnd().Equal(deadline) {
			return false
		}
	case "finish_early":
		if s.ExtendedSeconds != 0 || s.EndedAt.Before(s.StartedAt) || !s.EndedAt.Before(deadline) {
			return false
		}
	default:
		return false
	}
	if s.Mood != nil {
		if !validSessionMood(*s.Mood) {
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
func (s FocusSession) focused() time.Duration {
	away, _ := breakTime(s.Breaks, s.StartedAt, s.EndedAt)
	return s.EndedAt.Sub(s.StartedAt) - away
}

func applyFocus(ctx context.Context, tx pgx.Tx, ownerIntID int64, session FocusSession) (SessionReceipt, error) {
	var receipt SessionReceipt
	session.StartedAt = session.StartedAt.UTC()
	session.EndedAt = session.EndedAt.UTC()

	var existingServerID int64
	err := tx.QueryRow(ctx, `-- name: focus_find
		SELECT server_id FROM focus_sessions WHERE owner_int_id=$1 AND client_id=$2`,
		ownerIntID, session.ClientID).Scan(&existingServerID)
	if err == nil {
		// The first upload's reply can be lost, and the answer picked before the retry. Save it now:
		// the app deletes its copy once this session is "ok".
		if err = saveMood(ctx, tx, existingServerID, session); err != nil {
			return receipt, err
		}
		return SessionReceipt{ClientID: session.ClientID.String(), ServerID: existingServerID}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return receipt, err
	}

	var category string
	if session.CategoryID != nil {
		var key *string
		var name string
		var archived *time.Time
		err = tx.QueryRow(ctx, `-- name: focus_category
		SELECT key_word,name,archived_at FROM focus_categories WHERE owner_int_id=$1 AND server_id=$2`,
			ownerIntID, *session.CategoryID).Scan(&key, &name, &archived)
		if errors.Is(err, pgx.ErrNoRows) {
			return receipt, InvalidSession
		}
		if err != nil {
			return receipt, err
		}
		// A phone that was offline when the category was deleted can still upload its sessions.
		if archived != nil && !session.EndedAt.After(*archived) {
			return receipt, CategoryDeleted
		}
		if key != nil {
			category = *key
		} else { // from before the key_word backfill
			category = categoryKey(name)
		}
	}

	var collision bool
	err = tx.QueryRow(ctx, `-- name: focus_overlap
		SELECT EXISTS(SELECT 1 FROM focus_sessions
		WHERE owner_int_id=$1 AND $2::timestamptz<$3::timestamptz
		AND started_at<ended_at AND started_at<$3 AND ended_at>$2
		AND started_at>=$2::timestamptz - $4::interval)`,
		ownerIntID, session.StartedAt, session.EndedAt, maxSessionSpan).Scan(&collision)
	if err != nil {
		return receipt, err
	}
	if collision {
		return receipt, SessionConflict
	}

	var serverID int64
	err = tx.QueryRow(ctx, `-- name: focus_insert
		INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason,category_server_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING server_id`,
		ownerIntID, session.ClientID, strings.TrimSpace(session.Name), session.StartedAt, session.EndedAt,
		session.DurationSeconds, session.CompletionReason, session.CategoryID).Scan(&serverID)
	if err != nil {
		return receipt, err
	}

	if err = saveMetadata(ctx, tx, serverID, session); err != nil {
		return receipt, err
	}

	if err = saveMood(ctx, tx, serverID, session); err != nil {
		return receipt, err
	}

	return SessionReceipt{ClientID: session.ClientID.String(), ServerID: serverID, Inserted: true, Category: category}, nil
}

// saveMood stores the answer sent with a session, if there is one. The first stored answer stands.
func saveMood(ctx context.Context, tx pgx.Tx, serverID int64, session FocusSession) error {
	if session.Mood == nil || *session.Mood == "skipped" {
		return nil
	}
	_, err := tx.Exec(ctx, `-- name: focus_mood_insert
		INSERT INTO focus_session_feedback(session_server_id,mood,submitted_at)
		VALUES ($1,$2,$3) ON CONFLICT (session_server_id) DO NOTHING`,
		serverID, *session.Mood, session.MoodSubmittedAt.UTC().Truncate(time.Microsecond))
	return err
}

func lockOwner(ctx context.Context, tx pgx.Tx, userID string) (int64, error) {
	var ownerIntID int64
	err := tx.QueryRow(ctx, `-- name: owner_lock
		SELECT int_id FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&ownerIntID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, Unauthorized
	}
	return ownerIntID, err
}
