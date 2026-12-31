package focus

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSessionWithExtraTimeIsValid(t *testing.T) {
	start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	rest := func(after, seconds int) Break {
		return Break{Type: "break", StartedAt: start.Add(time.Duration(after) * time.Second), DurationSeconds: int64(seconds)}
	}
	for _, c := range []struct {
		name     string
		reason   string
		length   int // seconds from start to end, for 600 planned seconds
		extended int64
		breaks   []Break
		want     bool
	}{
		{"extra time moves the end", "end", 1000, 400, nil, true},
		{"one second", "end", 601, 1, nil, true},
		{"end without the extra time", "end", 600, 400, nil, false},
		{"end past the extra time", "end", 1100, 400, nil, false},
		{"with a break", "end", 1300, 400, []Break{rest(60, 300)}, true},
		{"break up to the planned end", "end", 1300, 400, []Break{rest(600, 300)}, true},
		{"break into the extra time", "end", 1300, 400, []Break{rest(700, 300)}, false},
		{"finish early", "finish_early", 500, 100, nil, false},
		{"negative", "end", 500, -100, nil, false},
		{"up to two days", "end", 172800, 172200, nil, true},
		{"longer than two days", "end", 172801, 172201, nil, false},
		{"overflowing", "end", 600, 1 << 62, nil, false},
	} {
		session := Session{ClientID: uuid.New(), Name: "Focus", StartedAt: start,
			EndedAt: start.Add(time.Duration(c.length) * time.Second), DurationSeconds: 600,
			CompletionReason: c.reason, Breaks: c.breaks, ExtendedSeconds: c.extended}
		if got := session.valid(); got != c.want {
			t.Errorf("%s: valid = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSessionWithBreaksIsValid(t *testing.T) {
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	rest := func(after, seconds int) Break {
		return Break{Type: "break", StartedAt: start.Add(time.Duration(after) * time.Second), DurationSeconds: int64(seconds)}
	}
	many := make([]Break, 100)
	for i := range many {
		many[i] = rest(i*2, 1)
	}
	for _, c := range []struct {
		name    string
		planned int64
		reason  string
		length  int // seconds from start to end
		breaks  []Break
		want    bool
	}{
		{"no breaks", 600, "end", 600, nil, true},
		{"one break moves the end", 600, "end", 900, []Break{rest(60, 300)}, true},
		{"end not moved", 600, "end", 600, []Break{rest(60, 300)}, false},
		{"end moved without a break", 600, "end", 900, nil, false},
		{"several breaks", 600, "end", 960, []Break{rest(60, 300), rest(400, 60)}, true},
		{"back to back breaks", 600, "end", 720, []Break{rest(60, 60), rest(120, 60)}, true},
		{"many short breaks", 600, "end", 700, many, true},
		{"break at the very start", 600, "end", 660, []Break{rest(0, 60)}, true},
		{"break in the last second", 600, "end", 1800, []Break{rest(599, 1200)}, true},
		{"finish early after a break", 600, "finish_early", 700, []Break{rest(60, 300)}, true},
		{"finish early at the shifted end", 600, "finish_early", 900, []Break{rest(60, 300)}, false},
		{"finish early without a second of focus", 600, "finish_early", 300, []Break{rest(0, 300)}, true},
		{"overlapping breaks", 600, "end", 960, []Break{rest(60, 300), rest(100, 60)}, false},
		{"breaks out of order", 600, "end", 960, []Break{rest(400, 60), rest(60, 300)}, false},
		{"break before the session", 600, "end", 660, []Break{rest(-10, 60)}, false},
		{"break past the end", 600, "finish_early", 300, []Break{rest(200, 200)}, false},
		{"empty break", 600, "end", 600, []Break{rest(60, 0)}, false},
		{"reserved type", 600, "end", 660, []Break{{Type: "extended", StartedAt: start, DurationSeconds: 60}}, false},
		{"longer than a day", 86400, "end", 90000, []Break{rest(60, 3600)}, true},
		{"longer than two days", 86400, "end", 172801, []Break{rest(60, 86401)}, false},
	} {
		session := Session{ClientID: uuid.New(), Name: "Focus", StartedAt: start,
			EndedAt: start.Add(time.Duration(c.length) * time.Second), DurationSeconds: c.planned,
			CompletionReason: c.reason, Breaks: c.breaks}
		if got := session.valid(); got != c.want {
			t.Errorf("%s: valid = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSessionBreakLimit(t *testing.T) {
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for count, want := range map[int]bool{maxBreaks: true, maxBreaks + 1: false} {
		breaks := make([]Break, count)
		for i := range breaks {
			breaks[i] = Break{Type: BreakType, StartedAt: start.Add(time.Duration(2*i) * time.Second), DurationSeconds: 1}
		}
		s := Session{ClientID: uuid.New(), Name: "Read", StartedAt: start, DurationSeconds: 3600, CompletionReason: "end",
			EndedAt: start.Add(time.Hour + time.Duration(count)*time.Second), Breaks: breaks}
		if s.valid() != want {
			t.Errorf("%d breaks: valid = %v", count, !want)
		}
	}
}
