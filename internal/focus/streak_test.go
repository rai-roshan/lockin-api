package focus

import (
	"testing"
	"time"
)

func TestWalkStreak(t *testing.T) {
	d := func(y, m, day int) time.Time { return civilUTC(y, m, day) }
	days := []time.Time{d(2024, 1, 1), d(2024, 1, 2), d(2024, 1, 3), d(2024, 1, 5), d(2024, 1, 6)}
	s := walkStreak(days)
	if s.Longest != 3 {
		t.Fatalf("longest = %d, want 3", s.Longest)
	}
	if !s.Start.Equal(d(2024, 1, 5)) || !s.Last.Equal(d(2024, 1, 6)) {
		t.Fatalf("current run = %v..%v, want Jan 5..Jan 6", s.Start, s.Last)
	}
	if s := walkStreak(nil); s != (Streak{}) {
		t.Fatalf("empty = %+v", s)
	}
}

func TestStreakSummaryGrace(t *testing.T) {
	loc := time.UTC
	now := time.Now().In(loc)
	day := func(offset int) time.Time {
		t := now.AddDate(0, 0, offset)
		return civilUTC(t.Year(), int(t.Month()), t.Day())
	}

	// Active today, three-day run -> alive, current 3.
	start, last := day(-2), day(0)
	if s := (Streak{&start, &last, 5}).summary(loc); s.Current != 3 || s.Best != 5 {
		t.Fatalf("active today: current=%d best=%d, want 3/5", s.Current, s.Best)
	}
	// Last active yesterday -> still alive (midnight grace).
	start, last = day(-3), day(-1)
	if s := (Streak{&start, &last, 9}).summary(loc); s.Current != 3 {
		t.Fatalf("active yesterday: current=%d, want 3", s.Current)
	}
	// Travelled west: the saved last day is still tomorrow here -> alive.
	start, last = day(-1), day(1)
	if s := (Streak{&start, &last, 9}).summary(loc); s.Current != 3 {
		t.Fatalf("active tomorrow: current=%d, want 3", s.Current)
	}
	// Last active two days ago -> lapsed, current 0 but best kept.
	start, last = day(-5), day(-2)
	s := (Streak{&start, &last, 9}).summary(loc)
	if s.Current != 0 || s.Best != 9 {
		t.Fatalf("lapsed: current=%d best=%d, want 0/9", s.Current, s.Best)
	}
	if s.LastActiveDate == nil || *s.LastActiveDate != last.Format(time.DateOnly) {
		t.Fatalf("lastActiveDate = %v, want %s", s.LastActiveDate, last.Format(time.DateOnly))
	}
	// No streak -> zeros, no last date.
	if s := (Streak{}).summary(loc); s.Current != 0 || s.Best != 0 || s.LastActiveDate != nil {
		t.Fatalf("empty streak = %+v", s)
	}
}
