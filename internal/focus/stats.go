package focus

import (
	"context"
	"time"

	"lockin-api/internal/fault"
)

// maxStatsSpan bounds a stats request.
const maxStatsSpan = 370 * 24 * time.Hour

// DayStat is one calendar day's focused time, in the request's time zone.
type DayStat struct {
	Date           string `json:"date"`
	FocusedSeconds int64  `json:"focusedSeconds"`
	SessionCount   int    `json:"sessionCount"`
}

// CategoryStat is one category's focused time over the whole range. Sessions without a category are
// grouped by their own name, with no ID.
type CategoryStat struct {
	CategoryID     *int64 `json:"categoryId"`
	Name           string `json:"name"`
	FocusedSeconds int64  `json:"focusedSeconds"`
	SessionCount   int    `json:"sessionCount"`
}

// Stats holds totals per day and per category over the range asked for, and the streak.
type Stats struct {
	Days       []DayStat      `json:"days"`
	Categories []CategoryStat `json:"categories"`
	Streak     StreakSummary  `json:"streak"`
}

// Stats returns focused totals per day and per category from one calendar date to another in zone,
// and the streak.
func (s *Service) Stats(ctx context.Context, userID, from, to, zone string) (Stats, error) {
	loc, err := time.LoadLocation(zone)
	// Go resolves "Local" to the server's own zone, which PostgreSQL doesn't know.
	if zone == "" || zone == "Local" || err != nil {
		return Stats{}, fault.InvalidRequest
	}
	first, errFrom := time.ParseInLocation(time.DateOnly, from, loc)
	last, errTo := time.ParseInLocation(time.DateOnly, to, loc)
	if errFrom != nil || errTo != nil || last.Before(first) || last.Sub(first) > maxStatsSpan {
		return Stats{}, fault.InvalidRequest
	}
	streak, err := s.streak(ctx, userID, zone)
	if err != nil {
		return Stats{}, err
	}
	days, categories, err := s.store.Totals(ctx, userID, zone, from, to)
	return Stats{Days: days, Categories: categories, Streak: streak.summary(loc)}, err
}

// streak returns the saved streak. It counts again only when there is none yet, or when it was
// counted in another zone.
func (s *Service) streak(ctx context.Context, userID, zone string) (streak Streak, err error) {
	savedZone, saved, err := s.store.Streak(ctx, userID)
	if err != nil {
		return Streak{}, err
	}
	if saved != nil && savedZone == zone {
		return *saved, nil
	}
	err = s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		if err := tx.SetZone(ctx, zone); err != nil {
			return err
		}
		streak, err = countStreak(ctx, tx, zone)
		return err
	})
	return streak, err
}
