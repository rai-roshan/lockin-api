package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/focus"
)

// extendedType is the row in focus_session_metadata that holds a session's extra time.
const extendedType = "extended"

func (o ownerTx) Session(ctx context.Context, clientID uuid.UUID) (focus.SavedSession, error) {
	var s focus.SavedSession
	err := o.tx.QueryRow(ctx, `-- name: focus_find
		SELECT server_id,started_at FROM focus_sessions WHERE owner_int_id=$1 AND client_id=$2`,
		o.owner, clientID).Scan(&s.ID, &s.StartedAt)
	return s, orNotFound(err)
}

func (o ownerTx) Overlaps(ctx context.Context, start, end time.Time) (bool, error) {
	var overlaps bool
	err := o.tx.QueryRow(ctx, `-- name: focus_overlap
		SELECT EXISTS(SELECT 1 FROM focus_sessions
		WHERE owner_int_id=$1 AND started_at<ended_at AND started_at<$3 AND ended_at>$2
		AND started_at>=$2::timestamptz - $4::interval)`,
		o.owner, start, end, focus.MaxSessionSpan).Scan(&overlaps)
	return overlaps, err
}

func (o ownerTx) AddSession(ctx context.Context, s focus.Session) (int64, error) {
	var id int64
	err := o.tx.QueryRow(ctx, `-- name: focus_insert
		INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason,category_server_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING server_id`,
		o.owner, s.ClientID, s.Name, s.StartedAt, s.EndedAt, s.DurationSeconds, s.CompletionReason, s.CategoryID).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, o.addMetadata(ctx, id, s)
}

// addMetadata stores the session's breaks and its extra time. Extra time begins where the planned
// time ended, breaks included, and runs to the session's end.
func (o ownerTx) addMetadata(ctx context.Context, sessionID int64, s focus.Session) error {
	var types []string
	var starts []time.Time
	var durations []int64
	add := func(kind string, start time.Time, seconds int64) {
		types, starts, durations = append(types, kind), append(starts, start.UTC()), append(durations, seconds)
	}
	for _, b := range s.Breaks {
		add(b.Type, b.StartedAt, b.DurationSeconds)
	}
	if s.ExtendedSeconds > 0 {
		add(extendedType, s.PlannedEnd(), s.ExtendedSeconds)
	}
	if len(types) == 0 {
		return nil
	}
	_, err := o.tx.Exec(ctx, `-- name: breaks_insert
		INSERT INTO focus_session_metadata(focus_session_id,type,start_time,duration_seconds)
		SELECT $1,* FROM unnest($2::text[],$3::timestamptz[],$4::bigint[])`, sessionID, types, starts, durations)
	return err
}

func (o ownerTx) AddMood(ctx context.Context, sessionID int64, mood string, submitted time.Time) (bool, error) {
	tag, err := o.tx.Exec(ctx, `-- name: feedback_insert
		INSERT INTO focus_session_feedback(session_server_id,mood,submitted_at)
		VALUES ($1,$2,$3) ON CONFLICT (session_server_id) DO NOTHING`, sessionID, mood, submitted)
	return tag.RowsAffected() == 1, err
}

func (o ownerTx) Mood(ctx context.Context, sessionID int64) (mood string, submitted time.Time, err error) {
	err = o.tx.QueryRow(ctx, `-- name: feedback_existing
		SELECT mood, submitted_at FROM focus_session_feedback WHERE session_server_id=$1`,
		sessionID).Scan(&mood, &submitted)
	return mood, submitted, orNotFound(err)
}

func (f Focus) Sessions(ctx context.Context, userID string, page focus.PageQuery) ([]focus.Summary, error) {
	var afterStart *time.Time
	var afterID *int64
	if page.After != nil {
		afterStart, afterID = &page.After.Start, &page.After.ID
	}
	rows, err := f.db.Query(ctx, `-- name: history_page
        SELECT f.server_id,f.client_id,f.name,f.started_at,f.ended_at,f.duration_seconds,
               f.completion_reason, f.category_server_id, fb.mood
        FROM focus_sessions f
        LEFT JOIN focus_session_feedback fb ON fb.session_server_id=f.server_id
        WHERE f.owner_int_id=(SELECT int_id FROM users WHERE id=$1) AND f.started_at<$3 AND f.started_at>=($2::timestamptz - $7::interval) AND
            (f.ended_at>$2 OR (f.ended_at=f.started_at AND f.started_at>=$2))
            AND ($4::timestamptz IS NULL OR (f.started_at,f.server_id)<($4,$5))
        ORDER BY f.started_at DESC,f.server_id DESC LIMIT $6`,
		userID, page.From, page.To, afterStart, afterID, page.Limit, focus.MaxSessionSpan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := make([]focus.Summary, 0)
	for rows.Next() {
		var s focus.Summary
		if err := rows.Scan(&s.ServerID, &s.ClientID, &s.Name, &s.Start, &s.End, &s.Duration, &s.Reason, &s.CategoryID, &s.Mood); err != nil {
			return nil, err
		}
		s.Start, s.End = s.Start.UTC(), s.End.UTC()
		sessions = append(sessions, s)
	}
	return sessions, rows.Err()
}

func (f Focus) AddBreaks(ctx context.Context, sessions []focus.Summary) error {
	if len(sessions) == 0 {
		return nil
	}
	ids := make([]int64, len(sessions))
	position := make(map[int64]int, len(sessions))
	for i, session := range sessions {
		ids[i] = session.ServerID
		position[session.ServerID] = i
	}
	rows, err := f.db.Query(ctx, `-- name: breaks_list
		SELECT focus_session_id,type,start_time,duration_seconds FROM focus_session_metadata
		WHERE focus_session_id=ANY($1) ORDER BY focus_session_id,start_time`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var b focus.Break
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
