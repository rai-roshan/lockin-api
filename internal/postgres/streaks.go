package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"lockin-api/internal/fault"
	"lockin-api/internal/focus"
)

// breakJoin attaches each session's total break seconds. f must be the focus_sessions alias.
// LATERAL makes it read only those sessions' breaks, not every user's.
const breakJoin = `LEFT JOIN LATERAL (SELECT SUM(duration_seconds) AS sec
	FROM focus_session_metadata WHERE type='break' AND focus_session_id=f.server_id) b ON true`

// DailyTotals sums focused seconds (session span minus its breaks) per local day, bounding
// started_at by the UTC span of the local range so the (owner, started_at) index serves it.
func (f Focus) DailyTotals(ctx context.Context, userID, zone, from, to string) ([]focus.DayStat, error) {
	rows, err := f.db.Query(ctx, `-- name: stats_daily
		SELECT to_char((f.started_at AT TIME ZONE $2)::date, 'YYYY-MM-DD') AS d,
		       SUM(EXTRACT(EPOCH FROM (f.ended_at - f.started_at)) - COALESCE(b.sec, 0))::bigint AS sec,
		       COUNT(*) AS cnt
		FROM focus_sessions f `+breakJoin+`
		WHERE f.owner_int_id = (SELECT int_id FROM users WHERE id=$1)
		  AND f.started_at >= ($3::timestamp AT TIME ZONE $2)
		  AND f.started_at <  (($4::date + 1)::timestamp AT TIME ZONE $2)
		GROUP BY 1 ORDER BY 1`, userID, zone, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	days := make([]focus.DayStat, 0)
	for rows.Next() {
		var d focus.DayStat
		if err := rows.Scan(&d.Date, &d.FocusedSeconds, &d.SessionCount); err != nil {
			return nil, err
		}
		days = append(days, d)
	}
	return days, rows.Err()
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
