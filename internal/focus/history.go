package focus

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

const pageSize = 100

// Summary is a stored session.
type Summary struct {
	ServerID   int64     `json:"serverId"`
	ClientID   uuid.UUID `json:"clientId"`
	Name       string    `json:"name"`
	Start      time.Time `json:"startedAt"`
	End        time.Time `json:"endedAt"`
	Duration   int       `json:"durationSeconds"`
	Reason     string    `json:"completionReason"`
	CategoryID *int64    `json:"categoryId"`
	Mood       *string   `json:"mood,omitempty"`
	Breaks     []Break   `json:"breaks,omitempty"`
	// ExtendedSeconds is focus time after the planned end. End includes it.
	ExtendedSeconds int64 `json:"extendedSeconds,omitempty"`
}

// Page is a part of the history. NextCursor is empty on the last one.
type Page struct {
	Sessions   []Summary `json:"sessions"`
	NextCursor string    `json:"nextCursor,omitempty"`
}

// cursor also holds the window, so it can't be used with another one.
type cursor struct {
	Start    time.Time
	ServerID int64
	From     time.Time
	To       time.Time
}

// History returns the sessions that overlap a window of at most 48 hours, newest first.
func (s *Service) History(ctx context.Context, userID, from, to, after string) (Page, error) {
	lower, lowerError := time.Parse(time.RFC3339Nano, from)
	upper, upperError := time.Parse(time.RFC3339Nano, to)
	if lowerError != nil || upperError != nil || !lower.Before(upper) || upper.Sub(lower) > 48*time.Hour {
		return Page{}, fault.InvalidRequest
	}
	query := PageQuery{From: lower, To: upper, Limit: pageSize + 1}
	if after != "" {
		var c cursor
		data, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(data, &c) != nil || c.ServerID == 0 ||
			!lower.Equal(c.From) || !upper.Equal(c.To) || !c.Start.Before(upper) {
			return Page{}, fault.InvalidRequest
		}
		query.After = &Position{c.Start, c.ServerID}
	}
	sessions, err := s.store.Sessions(ctx, userID, query)
	if err != nil {
		return Page{}, err
	}
	page := Page{Sessions: sessions}
	if len(sessions) > pageSize {
		page.Sessions = sessions[:pageSize]
		last := page.Sessions[pageSize-1]
		data, err := json.Marshal(cursor{last.Start, last.ServerID, lower, upper})
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(data)
	}
	return page, s.store.AddBreaks(ctx, page.Sessions)
}
