package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type FocusSummary struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Start      time.Time  `json:"startedAt"`
	End        time.Time  `json:"endedAt"`
	Duration   int        `json:"durationSeconds"`
	Reason     string     `json:"completionReason"`
	CategoryID *uuid.UUID `json:"categoryId"`
	Mood       *string    `json:"mood,omitempty"`
}

type FocusPage struct {
	Sessions   []FocusSummary `json:"sessions"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

type focusCursor struct {
	Start time.Time
	ID    uuid.UUID
	From  time.Time
	To    time.Time
}

func (s *Service) FocusHistory(ctx context.Context, token, from, to, cursor string) (FocusPage, error) {
	lower, lowerError := time.Parse(time.RFC3339Nano, from)
	upper, upperError := time.Parse(time.RFC3339Nano, to)
	var page FocusPage
	if lowerError != nil || upperError != nil || !lower.Before(upper) || upper.Sub(lower) > 48*time.Hour {
		return page, Invalid
	}
	var after focusCursor
	if cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(data, &after) != nil || after.ID == uuid.Nil ||
			!lower.Equal(after.From) || !upper.Equal(after.To) || !after.Start.Before(upper) {
			return page, Invalid
		}
	}
	profile, err := s.Me(ctx, token)
	if err != nil {
		return page, err
	}
	const pageSize = 100
	var position *time.Time
	if after.ID != uuid.Nil {
		position = &after.Start
	}
	rows, err := s.db.Query(ctx, `
        SELECT f.id,f.name,f.started_at,f.ended_at,f.duration_seconds,
               COALESCE(f.completion_reason,e.payload->>'action'), f.category_id, fb.mood
        FROM focus_sessions f
        LEFT JOIN session_events e ON f.completion_reason IS NULL AND e.owner_id=f.owner_id
            AND e.session_id=f.id AND e.sequence=2
        LEFT JOIN focus_session_feedback fb ON fb.owner_id=f.owner_id AND fb.session_id=f.id
        WHERE f.owner_id=$1 AND f.started_at<$3 AND
            (f.ended_at>$2 OR (f.ended_at=f.started_at AND f.started_at>=$2))
            AND ($4::timestamptz IS NULL OR (f.started_at,f.id)<($4,$5))
        ORDER BY f.started_at DESC,f.id DESC LIMIT $6`, profile.ID, lower, upper, position, after.ID, pageSize+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	page.Sessions = make([]FocusSummary, 0)
	for rows.Next() {
		var item FocusSummary
		if err = rows.Scan(&item.ID, &item.Name, &item.Start, &item.End, &item.Duration, &item.Reason, &item.CategoryID, &item.Mood); err != nil {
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
		data, err := json.Marshal(focusCursor{last.Start, last.ID, lower, upper})
		if err != nil {
			return page, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, nil
}
