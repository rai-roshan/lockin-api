package auth

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Types of rows in focus_session_metadata.
const (
	breakType    = "break"
	extendedType = "extended"
)

// maxSessionSpan limits a session from start to end, breaks included. History and overlap
// queries look back this far for sessions that started before their window.
const maxSessionSpan = 48 * time.Hour

// maxBreaks limits the rows one session can store.
const maxBreaks = 200

// FocusBreak is time away during a session. It doesn't count as focus time and moves the
// session's end by its duration.
type FocusBreak struct {
	Type            string    `json:"type"`
	StartedAt       time.Time `json:"startedAt"`
	DurationSeconds int64     `json:"durationSeconds"`
}

// breakTime adds up the breaks. It reports false unless they are in order, don't overlap, and
// sit between start and end. How long one break may last is the app's rule, not checked here.
func breakTime(breaks []FocusBreak, start, end time.Time) (time.Duration, bool) {
	var total time.Duration
	earliest := start
	for _, b := range breaks {
		if b.Type != breakType || b.DurationSeconds <= 0 || b.DurationSeconds > int64(maxSessionSpan/time.Second) ||
			b.StartedAt.Nanosecond()%1000 != 0 || b.StartedAt.Before(earliest) {
			return 0, false
		}
		length := time.Duration(b.DurationSeconds) * time.Second
		earliest = b.StartedAt.Add(length)
		if earliest.After(end) {
			return 0, false
		}
		total += length
	}
	return total, true
}

// saveMetadata stores the session's breaks and its extra time. Extra time begins where the planned
// time ended, breaks included, and runs to the session's end.
func saveMetadata(ctx context.Context, tx pgx.Tx, sessionID int64, session FocusSession) error {
	breaks := session.Breaks
	if session.ExtendedSeconds > 0 {
		extended := FocusBreak{
			Type:            extendedType,
			StartedAt:       session.plannedEnd(),
			DurationSeconds: session.ExtendedSeconds,
		}
		breaks = append(slices.Clone(breaks), extended)
	}
	if len(breaks) == 0 {
		return nil
	}
	types := make([]string, len(breaks))
	starts := make([]time.Time, len(breaks))
	durations := make([]int64, len(breaks))
	for i, b := range breaks {
		types[i], starts[i], durations[i] = b.Type, b.StartedAt.UTC(), b.DurationSeconds
	}
	_, err := tx.Exec(ctx, `-- name: breaks_insert
		INSERT INTO focus_session_metadata(focus_session_id,type,start_time,duration_seconds)
		SELECT $1,* FROM unnest($2::text[],$3::timestamptz[],$4::bigint[])`, sessionID, types, starts, durations)
	return err
}

// addMetadata fills in the breaks of the given sessions, oldest first, and their extra time.
func (s *Service) addMetadata(ctx context.Context, sessions []FocusSummary) error {
	if len(sessions) == 0 {
		return nil
	}
	ids := make([]int64, len(sessions))
	position := make(map[int64]int, len(sessions))
	for i, session := range sessions {
		ids[i] = session.ServerID
		position[session.ServerID] = i
	}
	rows, err := s.db.Query(ctx, `-- name: breaks_list
		SELECT focus_session_id,type,start_time,duration_seconds FROM focus_session_metadata
		WHERE focus_session_id=ANY($1) ORDER BY focus_session_id,start_time`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var b FocusBreak
		if err := rows.Scan(&id, &b.Type, &b.StartedAt, &b.DurationSeconds); err != nil {
			return err
		}
		b.StartedAt = b.StartedAt.UTC()
		session := &sessions[position[id]]
		if b.Type == extendedType {
			session.ExtendedSeconds = b.DurationSeconds
		} else {
			session.Breaks = append(session.Breaks, b)
		}
	}
	return rows.Err()
}
