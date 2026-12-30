package focus

import "time"

// BreakType is the only type of break there is.
const BreakType = "break"

// MaxSessionSpan limits a session from start to end, breaks included. Stores look back this far for
// sessions that started before the time they are asked about.
const MaxSessionSpan = 48 * time.Hour

// maxBreaks limits the rows one session can store.
const maxBreaks = 200

// Break is time away during a session. It doesn't count as focus time and moves the
// session's end by its duration.
type Break struct {
	Type            string    `json:"type"`
	StartedAt       time.Time `json:"startedAt"`
	DurationSeconds int64     `json:"durationSeconds"`
}

// breakTime adds up the breaks. It reports false unless they are in order, don't overlap, and
// sit between start and end. How long one break may last is the app's rule, not checked here.
func breakTime(breaks []Break, start, end time.Time) (time.Duration, bool) {
	var total time.Duration
	earliest := start
	for _, b := range breaks {
		if b.Type != BreakType || b.DurationSeconds <= 0 || b.DurationSeconds > int64(MaxSessionSpan/time.Second) ||
			b.StartedAt.Nanosecond()%1000 != 0 || b.StartedAt.Before(earliest) {
			return 0, false
		}
		length := time.Duration(b.DurationSeconds) * time.Second
		earliest = b.StartedAt.Add(length)
		if earliest.After(end) {
			return 0, false
		}
		total += length
	}
	return total, true
}
