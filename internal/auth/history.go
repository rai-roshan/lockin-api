package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type FocusSummary struct {
	ServerID   int64        `json:"serverId"`
	ClientID   uuid.UUID    `json:"clientId"`
	Name       string       `json:"name"`
	Start      time.Time    `json:"startedAt"`
	End        time.Time    `json:"endedAt"`
	Duration   int          `json:"durationSeconds"`
	Reason     string       `json:"completionReason"`
	CategoryID *int64       `json:"categoryId"`
	Mood       *string      `json:"mood,omitempty"`
	Breaks     []FocusBreak `json:"breaks,omitempty"`
	// ExtendedSeconds is focus time after the planned end. End includes it.
	ExtendedSeconds int64 `json:"extendedSeconds,omitempty"`
}

type FocusPage struct {
	Sessions   []FocusSummary `json:"sessions"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

type focusCursor struct {
	Start    time.Time
	ServerID int64
	From     time.Time
	To       time.Time
}

func (s *Service) FocusHistory(ctx context.Context, userID, from, to, cursor string) (FocusPage, error) {
	lower, lowerError := time.Parse(time.RFC3339Nano, from)
	upper, upperError := time.Parse(time.RFC3339Nano, to)
	var page FocusPage
	if lowerError != nil || upperError != nil || !lower.Before(upper) || upper.Sub(lower) > 48*time.Hour {
		return page, Invalid
	}
	var after focusCursor
	if cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(data, &after) != nil || after.ServerID == 0 ||
			!lower.Equal(after.From) || !upper.Equal(after.To) || !after.Start.Before(upper) {
			return page, Invalid
		}
	}
	const pageSize = 100
	var position *time.Time
	var afterServerID *int64
	if after.ServerID != 0 {
		position = &after.Start
		afterServerID = &after.ServerID
	}
	rows, err := s.db.Query(ctx, `-- name: history_page
        SELECT f.server_id,f.client_id,f.name,f.started_at,f.ended_at,f.duration_seconds,
               f.completion_reason, f.category_server_id, fb.mood
        FROM focus_sessions f
        LEFT JOIN focus_session_feedback fb ON fb.session_server_id=f.server_id
        WHERE f.owner_int_id=(SELECT int_id FROM users WHERE id=$1) AND f.started_at<$3 AND f.started_at>=($2::timestamptz - $7::interval) AND
            (f.ended_at>$2 OR (f.ended_at=f.started_at AND f.started_at>=$2))
            AND ($4::timestamptz IS NULL OR (f.started_at,f.server_id)<($4,$5))
        ORDER BY f.started_at DESC,f.server_id DESC LIMIT $6`, userID, lower, upper, position, afterServerID, pageSize+1, maxSessionSpan)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	page.Sessions = make([]FocusSummary, 0)
	for rows.Next() {
		var item FocusSummary
		if err = rows.Scan(&item.ServerID, &item.ClientID, &item.Name, &item.Start, &item.End, &item.Duration, &item.Reason, &item.CategoryID, &item.Mood); err != nil {
			return page, err
		}
		item.Start = item.Start.UTC()
		item.End = item.End.UTC()
		page.Sessions = append(page.Sessions, item)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	if len(page.Sessions) > pageSize {
		page.Sessions = page.Sessions[:pageSize]
		last := page.Sessions[pageSize-1]
		data, err := json.Marshal(focusCursor{last.Start, last.ServerID, lower, upper})
		if err != nil {
			return page, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, s.addMetadata(ctx, page.Sessions)
}
