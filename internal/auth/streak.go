package auth

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// streakThreshold is the focused time (seconds) a day needs to count towards a streak.
const streakThreshold = 10 * 60

// maxStatsSpan bounds a /v1/focus-stats request.
const maxStatsSpan = 370 * 24 * time.Hour

const dateLayout = "2006-01-02"

// breakJoin attaches each session's total break seconds. f must be the focus_sessions alias.
// LATERAL makes it read only those sessions' breaks, not every user's.
const breakJoin = `LEFT JOIN LATERAL (SELECT SUM(duration_seconds) AS sec
	FROM focus_session_metadata WHERE type='break' AND focus_session_id=f.server_id) b ON true`

// DayStat is one calendar day's focused time, in the request's time zone.
type DayStat struct {
	Date           string `json:"date"`
	FocusedSeconds int64  `json:"focusedSeconds"`
	SessionCount   int    `json:"sessionCount"`
}

// StreakSummary is the account's current and best daily-focus streak.
type StreakSummary struct {
	Current        int     `json:"current"`
	Best           int     `json:"best"`
	LastActiveDate *string `json:"lastActiveDate,omitempty"`
}

// CategoryStat is one category's focused time over the whole range. Sessions without a category are
// grouped by their own name, with no ID.
type CategoryStat struct {
	CategoryID     *int64 `json:"categoryId"`
	Name           string `json:"name"`
	FocusedSeconds int64  `json:"focusedSeconds"`
	SessionCount   int    `json:"sessionCount"`
}

// StatsResult answers /v1/focus-stats: totals per day and per category over the range, plus the streak.
type StatsResult struct {
	Days       []DayStat      `json:"days"`
	Categories []CategoryStat `json:"categories"`
	Streak     StreakSummary  `json:"streak"`
}

// FocusStats returns focused totals per day and per category over [from,to] (calendar dates in tz),
// and the streak.
func (s *Service) FocusStats(ctx context.Context, userID, from, to, tzName string) (StatsResult, error) {
	var result StatsResult
	loc, err := time.LoadLocation(tzName)
	// Go resolves "Local" to the server's own zone, which PostgreSQL doesn't know.
	if tzName == "" || tzName == "Local" || err != nil {
		return result, Invalid
	}
	fromD, errFrom := time.ParseInLocation(dateLayout, from, loc)
	toD, errTo := time.ParseInLocation(dateLayout, to, loc)
	if errFrom != nil || errTo != nil || toD.Before(fromD) || toD.Sub(fromD) > maxStatsSpan {
		return result, Invalid
	}

	var ownerIntID int64
	if err := s.db.QueryRow(ctx, `-- name: stats_owner
		SELECT int_id FROM users WHERE id=$1`, userID).Scan(&ownerIntID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return result, Unauthorized
		}
		return result, err
	}

	days, categories, err := s.focusTotals(ctx, ownerIntID, tzName, from, to)
	if err != nil {
		return result, err
	}
	streak, err := s.ensureStreak(ctx, userID, ownerIntID, tzName, loc)
	if err != nil {
		return result, err
	}
	result.Days = days
	result.Categories = categories
	result.Streak = streak
	return result, nil
}

// focusTotals sums focused seconds (session span minus its breaks) per local day, and per category with
// the most time first. One query serves both, bounding started_at by the UTC span of the local range so
// the existing (owner, started_at) index serves it.
func (s *Service) focusTotals(ctx context.Context, ownerIntID int64, tzName, from, to string) ([]DayStat, []CategoryStat, error) {
	rows, err := s.db.Query(ctx, `-- name: stats_totals
		SELECT to_char((f.started_at AT TIME ZONE $2)::date, 'YYYY-MM-DD') AS d,
		       f.category_server_id, COALESCE(c.name, f.name) AS name,
		       SUM(EXTRACT(EPOCH FROM (f.ended_at - f.started_at)) - COALESCE(b.sec, 0))::bigint AS sec,
		       COUNT(*) AS cnt
		FROM focus_sessions f
		LEFT JOIN focus_categories c ON c.owner_int_id=f.owner_int_id AND c.server_id=f.category_server_id
		`+breakJoin+`
		WHERE f.owner_int_id = $1
		  AND f.started_at >= ($3::timestamp AT TIME ZONE $2)
		  AND f.started_at <  (($4::date + 1)::timestamp AT TIME ZONE $2)
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, ownerIntID, tzName, from, to)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	type key struct {
		id   int64 // 0 without a category
		name string
	}
	days := make([]DayStat, 0)
	categories := make([]CategoryStat, 0)
	index := map[key]int{}
	for rows.Next() {
		var date string
		var c CategoryStat
		if err := rows.Scan(&date, &c.CategoryID, &c.Name, &c.FocusedSeconds, &c.SessionCount); err != nil {
			return nil, nil, err
		}
		if len(days) == 0 || days[len(days)-1].Date != date {
			days = append(days, DayStat{Date: date})
		}
		day := &days[len(days)-1]
		day.FocusedSeconds += c.FocusedSeconds
		day.SessionCount += c.SessionCount

		k := key{name: c.Name}
		if c.CategoryID != nil {
			k.id = *c.CategoryID
		}
		if i, ok := index[k]; ok {
			categories[i].FocusedSeconds += c.FocusedSeconds
			categories[i].SessionCount += c.SessionCount
		} else {
			index[k] = len(categories)
			categories = append(categories, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	sort.SliceStable(categories, func(i, j int) bool {
		return categories[i].FocusedSeconds > categories[j].FocusedSeconds
	})
	return days, categories, nil
}

// ensureStreak reads the maintained streak row (the common path, a single query). It recomputes
// only when the row is missing or the stored time zone differs from the request's.
func (s *Service) ensureStreak(ctx context.Context, userID string, ownerIntID int64, tzName string, loc *time.Location) (StreakSummary, error) {
	var tzStored *string
	var start, last *time.Time
	var longest *int
	err := s.db.QueryRow(ctx, `-- name: streak_read
		SELECT u.time_zone, st.streak_start, st.streak_last, st.longest
		FROM users u LEFT JOIN focus_streak st ON st.owner_int_id = u.int_id WHERE u.int_id = $1`,
		ownerIntID).Scan(&tzStored, &start, &last, &longest)
	if err != nil {
		return StreakSummary{}, err
	}
	if longest == nil || tzStored == nil || *tzStored != tzName {
		return s.recomputeAndRead(ctx, userID, ownerIntID, tzName, loc)
	}
	return streakSummary(*longest, start, last, loc), nil
}

// recomputeAndRead stores the request's time zone and rebuilds the streak row under the owner lock,
// so it is consistent with concurrent session writes. Used on first read and on a time-zone change.
func (s *Service) recomputeAndRead(ctx context.Context, userID string, ownerIntID int64, tzName string, loc *time.Location) (StreakSummary, error) {
	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return StreakSummary{}, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return StreakSummary{}, err
	}
	defer tx.Rollback(ctx)
	var locked int64
	if err := tx.QueryRow(ctx, `-- name: streak_owner_lock
		SELECT int_id FROM users WHERE int_id=$1 FOR UPDATE`, ownerIntID).Scan(&locked); err != nil {
		return StreakSummary{}, err
	}
	if _, err := tx.Exec(ctx, `-- name: time_zone_save
		UPDATE users SET time_zone=$2 WHERE int_id=$1`, ownerIntID, tzName); err != nil {
		return StreakSummary{}, err
	}
	start, last, longest, err := recomputeStreak(ctx, tx, ownerIntID, tzName)
	if err != nil {
		return StreakSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StreakSummary{}, err
	}
	return streakSummary(longest, start, last, loc), nil
}

// recomputeStreak extends the streak row with the account's active days (10+ focused minutes) in
// tzName. Every day of the saved run keeps counting and the best run never shrinks, because the
// sessions that earned them may have been deleted with their category. Called under the owner lock.
func recomputeStreak(ctx context.Context, tx pgx.Tx, ownerIntID int64, tzName string) (start, last *time.Time, longest int, err error) {
	rows, err := tx.Query(ctx, `-- name: streak_days
		SELECT d FROM (
		  SELECT (f.started_at AT TIME ZONE $2)::date AS d,
		         SUM(EXTRACT(EPOCH FROM (f.ended_at - f.started_at)) - COALESCE(b.sec, 0)) AS sec
		  FROM focus_sessions f `+breakJoin+`
		  WHERE f.owner_int_id = $1 GROUP BY 1) t
		WHERE t.sec >= $3
		UNION
		SELECT generate_series(streak_start, streak_last, interval '1 day')::date
		FROM focus_streak WHERE owner_int_id = $1 AND streak_last IS NOT NULL
		ORDER BY d`, ownerIntID, tzName, streakThreshold)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	var days []time.Time
	for rows.Next() {
		var d time.Time
		if err := rows.Scan(&d); err != nil {
			return nil, nil, 0, err
		}
		days = append(days, d)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, err
	}

	longest, start, last = walkStreak(days)
	if last == nil {
		_, err = tx.Exec(ctx, `-- name: streak_none
			INSERT INTO focus_streak(owner_int_id,streak_start,streak_last,longest)
			VALUES($1,NULL,NULL,0) ON CONFLICT(owner_int_id) DO NOTHING`, ownerIntID)
	} else {
		err = tx.QueryRow(ctx, `-- name: streak_save
			INSERT INTO focus_streak(owner_int_id,streak_start,streak_last,longest)
			VALUES($1,$2,$3,$4)
			ON CONFLICT(owner_int_id) DO UPDATE
			SET streak_start=$2,streak_last=$3,longest=GREATEST(focus_streak.longest,$4) RETURNING longest`,
			ownerIntID, *start, *last, longest).Scan(&longest)
	}
	return start, last, longest, err
}

// walkStreak takes active days ascending (unique) and returns the best run length, and the start and
// last day of the run that ends on the most recent active day.
func walkStreak(days []time.Time) (longest int, start, last *time.Time) {
	if len(days) == 0 {
		return 0, nil, nil
	}
	best := 1
	runStart := days[0]
	curLen := 1
	for i := 1; i < len(days); i++ {
		if days[i-1].AddDate(0, 0, 1).Equal(days[i]) {
			curLen++
		} else {
			curLen = 1
			runStart = days[i]
		}
		if curLen > best {
			best = curLen
		}
	}
	runEnd := days[len(days)-1]
	return best, &runStart, &runEnd
}

// streakSummary derives the shown current streak from the stored row. The current streak is alive
// only while the last active day is today or yesterday in the user's zone (the midnight grace), or
// tomorrow: after travelling west, the saved day can be ahead of the new zone's for some hours.
func streakSummary(longest int, start, last *time.Time, loc *time.Location) StreakSummary {
	sum := StreakSummary{Best: longest}
	if start == nil || last == nil {
		return sum
	}
	text := last.Format(dateLayout)
	sum.LastActiveDate = &text

	now := time.Now().In(loc)
	today := civilUTC(now.Year(), int(now.Month()), now.Day())
	lastDay := civilUTC(last.Year(), int(last.Month()), last.Day())
	startDay := civilUTC(start.Year(), int(start.Month()), start.Day())

	switch daysBetween(lastDay, today) {
	case -1, 0, 1:
		sum.Current = daysBetween(startDay, lastDay) + 1
	}
	return sum
}

func civilUTC(year, month, day int) time.Time {
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

func daysBetween(from, to time.Time) int {
	return int(to.Sub(from).Round(time.Hour).Hours() / 24)
}
