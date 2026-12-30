-- Per-user daily-focus streak, maintained when sessions are synced so the streak is a single-row
-- read at request time instead of a walk over history. streak_start/streak_last are calendar dates
-- in the user's time zone; longest is the best run ever, in days.
--
-- users.time_zone is the user's IANA zone, learned from the device (the stats request carries it and
-- stores it here). The streak dates are computed in that zone; a change of zone triggers a recompute.
ALTER TABLE users ADD COLUMN time_zone text;

CREATE TABLE focus_streak (
    owner_int_id bigint PRIMARY KEY REFERENCES users(int_id) ON DELETE CASCADE,
    streak_start date,
    streak_last  date,
    longest      integer NOT NULL DEFAULT 0
);
