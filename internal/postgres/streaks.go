package postgres

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"lockin-api/internal/fault"
	"lockin-api/internal/focus"
)

// breakJoin attaches each session's total break seconds. f must be the focus_sessions alias.
// LATERAL makes it read only those sessions' breaks, not every user's.
const breakJoin = `LEFT JOIN LATERAL (SELECT SUM(duration_seconds) AS sec
	FROM focus_session_metadata WHERE type='break' AND focus_session_id=f.server_id) b ON true`

// Totals sums focused seconds (session span minus its breaks) per local day, and per category with
// the most time first. One query serves both, bounding started_at by the UTC span of the local range so
// the existing (owner, started_at) index serves it.
func (f Focus) Totals(ctx context.Context, userID, zone, from, to string) ([]focus.DayStat, []focus.CategoryStat, error) {
	rows, err := f.db.Query(ctx, `-- name: stats_totals
		SELECT to_char((f.started_at AT TIME ZONE $2)::date, 'YYYY-MM-DD') AS d,
		       f.category_server_id, COALESCE(c.name, f.name) AS name,
		       SUM(EXTRACT(EPOCH FROM (f.ended_at - f.started_at)) - COALESCE(b.sec, 0))::bigint AS sec,
		       COUNT(*) AS cnt
		FROM focus_sessions f
		LEFT JOIN focus_categories c ON c.owner_int_id=f.owner_int_id AND c.server_id=f.category_server_id
		`+breakJoin+`
		WHERE f.owner_int_id = (SELECT int_id FROM users WHERE id=$1)
		  AND f.started_at >= ($3::timestamp AT TIME ZONE $2)
		  AND f.started_at <  (($4::date + 1)::timestamp AT TIME ZONE $2)
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, userID, zone, from, to)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	type key struct {
		id   int64 // 0 without a category
		name string
	}
	days := make([]focus.DayStat, 0)
	categories := make([]focus.CategoryStat, 0)
	index := map[key]int{}
	for rows.Next() {
		var date string
		var c focus.CategoryStat
		if err := rows.Scan(&date, &c.CategoryID, &c.Name, &c.FocusedSeconds, &c.SessionCount); err != nil {
			return nil, nil, err
		}
		if len(days) == 0 || days[len(days)-1].Date != date {
			days = append(days, focus.DayStat{Date: date})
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

func (f Focus) Streak(ctx context.Context, userID string) (string, *focus.Streak, error) {
	var zone string
	var saved focus.Streak
	var longest *int
	err := f.db.QueryRow(ctx, `-- name: streak_read
		SELECT COALESCE(u.time_zone,''), st.streak_start, st.streak_last, st.longest
		FROM users u LEFT JOIN focus_streak st ON st.owner_int_id = u.int_id WHERE u.id = $1`,
		userID).Scan(&zone, &saved.Start, &saved.Last, &longest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, fault.InvalidLogin
	}
	if err != nil || longest == nil {
		return zone, nil, err
	}
	saved.Longest = *longest
	return zone, &saved, nil
}

func (o ownerTx) Zone(ctx context.Context) (string, error) {
	var zone string
	err := o.tx.QueryRow(ctx, `-- name: time_zone_read
		SELECT COALESCE(time_zone,'') FROM users WHERE int_id=$1`, o.owner).Scan(&zone)
	return zone, err
}

func (o ownerTx) SetZone(ctx context.Context, zone string) error {
	_, err := o.tx.Exec(ctx, `-- name: time_zone_save
		UPDATE users SET time_zone=$2 WHERE int_id=$1`, o.owner, zone)
	return err
}

func (o ownerTx) ActiveDays(ctx context.Context, zone string, minimum time.Duration) ([]time.Time, error) {
	rows, err := o.tx.Query(ctx, `-- name: streak_days
		SELECT d FROM (
		  SELECT (f.started_at AT TIME ZONE $2)::date AS d,
		         SUM(EXTRACT(EPOCH FROM (f.ended_at - f.started_at)) - COALESCE(b.sec, 0)) AS sec
		  FROM focus_sessions f `+breakJoin+`
		  WHERE f.owner_int_id = $1 GROUP BY 1) t
		WHERE t.sec >= $3
		UNION
		SELECT generate_series(streak_start, streak_last, interval '1 day')::date
		FROM focus_streak WHERE owner_int_id = $1 AND streak_last IS NOT NULL
		ORDER BY d`, o.owner, zone, int64(minimum/time.Second))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[time.Time])
}

func (o ownerTx) SaveStreak(ctx context.Context, s focus.Streak) (int, error) {
	var longest int
	err := o.tx.QueryRow(ctx, `-- name: streak_save
		INSERT INTO focus_streak(owner_int_id,streak_start,streak_last,longest) VALUES($1,$2,$3,$4)
		ON CONFLICT(owner_int_id) DO UPDATE SET streak_start=$2,streak_last=$3,longest=GREATEST(focus_streak.longest,$4)
		RETURNING longest`, o.owner, s.Start, s.Last, s.Longest).Scan(&longest)
	return longest, err
}
