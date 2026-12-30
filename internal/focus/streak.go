package focus

import (
	"context"
	"time"
)

// streakThreshold is the focused time a day needs to count towards a streak.
const streakThreshold = 10 * time.Minute

// Streak is the run of active days that ends on the most recent one, and the length of the longest
// run ever. Start and Last are calendar dates, or nil before the first active day.
type Streak struct {
	Start, Last *time.Time
	Longest     int
}

// StreakSummary is the account's current and best daily-focus streak.
type StreakSummary struct {
	Current        int     `json:"current"`
	Best           int     `json:"best"`
	LastActiveDate *string `json:"lastActiveDate,omitempty"`
}

// refreshStreak brings the saved streak in step with the sessions. It does nothing until the user's
// time zone is known: the first stats request saves the zone and counts the streak.
func refreshStreak(ctx context.Context, tx Tx) error {
	zone, err := tx.Zone(ctx)
	if err != nil || zone == "" {
		return err
	}
	_, err = countStreak(ctx, tx, zone)
	return err
}

// countStreak extends the saved streak with the active days in zone. Every day of the saved run
// keeps counting and the best run never shrinks, because the sessions that earned them may have been
// deleted with their category.
func countStreak(ctx context.Context, tx Tx, zone string) (Streak, error) {
	days, err := tx.ActiveDays(ctx, zone, streakThreshold)
	if err != nil {
		return Streak{}, err
	}
	streak := walkStreak(days)
	streak.Longest, err = tx.SaveStreak(ctx, streak)
	return streak, err
}

// walkStreak takes active days ascending (unique) and returns the best run length, and the start and
// last day of the run that ends on the most recent active day.
func walkStreak(days []time.Time) Streak {
	if len(days) == 0 {
		return Streak{}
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
	return Streak{Start: &runStart, Last: &runEnd, Longest: best}
}

// summary derives the shown current streak from the saved one. The current streak is alive
// only while the last active day is today or yesterday in the user's zone (the midnight grace), or
// tomorrow: after travelling west, the saved day can be ahead of the new zone's for some hours.
func (s Streak) summary(loc *time.Location) StreakSummary {
	sum := StreakSummary{Best: s.Longest}
	if s.Start == nil || s.Last == nil {
		return sum
	}
	start, last := *s.Start, *s.Last
	text := last.Format(time.DateOnly)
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
