package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSessionWithBreaksIsValid(t *testing.T) {
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	rest := func(after, seconds int) FocusBreak {
		return FocusBreak{Type: "break", StartedAt: start.Add(time.Duration(after) * time.Second), DurationSeconds: int64(seconds)}
	}
	many := make([]FocusBreak, 100)
	for i := range many {
		many[i] = rest(i*2, 1)
	}
	for _, c := range []struct {
		name    string
		planned int64
		reason  string
		length  int // seconds from start to end
		breaks  []FocusBreak
		want    bool
	}{
		{"no breaks", 600, "end", 600, nil, true},
		{"one break moves the end", 600, "end", 900, []FocusBreak{rest(60, 300)}, true},
		{"end not moved", 600, "end", 600, []FocusBreak{rest(60, 300)}, false},
		{"end moved without a break", 600, "end", 900, nil, false},
		{"several breaks", 600, "end", 960, []FocusBreak{rest(60, 300), rest(400, 60)}, true},
		{"back to back breaks", 600, "end", 720, []FocusBreak{rest(60, 60), rest(120, 60)}, true},
		{"many short breaks", 600, "end", 700, many, true},
		{"break at the very start", 600, "end", 660, []FocusBreak{rest(0, 60)}, true},
		{"break in the last second", 600, "end", 1800, []FocusBreak{rest(599, 1200)}, true},
		{"finish early after a break", 600, "finish_early", 700, []FocusBreak{rest(60, 300)}, true},
		{"finish early at the shifted end", 600, "finish_early", 900, []FocusBreak{rest(60, 300)}, false},
		{"finish early without a second of focus", 600, "finish_early", 300, []FocusBreak{rest(0, 300)}, true},
		{"overlapping breaks", 600, "end", 960, []FocusBreak{rest(60, 300), rest(100, 60)}, false},
		{"breaks out of order", 600, "end", 960, []FocusBreak{rest(400, 60), rest(60, 300)}, false},
		{"break before the session", 600, "end", 660, []FocusBreak{rest(-10, 60)}, false},
		{"break past the end", 600, "finish_early", 300, []FocusBreak{rest(200, 200)}, false},
		{"empty break", 600, "end", 600, []FocusBreak{rest(60, 0)}, false},
		{"reserved type", 600, "end", 660, []FocusBreak{{Type: "extended", StartedAt: start, DurationSeconds: 60}}, false},
		{"longer than a day", 86400, "end", 90000, []FocusBreak{rest(60, 3600)}, true},
		{"longer than two days", 86400, "end", 172801, []FocusBreak{rest(60, 86401)}, false},
	} {
		session := FocusSession{ClientID: uuid.New(), Name: "Focus", StartedAt: start,
			EndedAt: start.Add(time.Duration(c.length) * time.Second), DurationSeconds: c.planned,
			CompletionReason: c.reason, Breaks: c.breaks}
		if got := session.valid(); got != c.want {
			t.Errorf("%s: valid = %v, want %v", c.name, got, c.want)
		}
	}
}
