package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/focus"
)

func TestDeleteFocusCategory(t *testing.T) {
	h := newCategoryHarness(t)
	ctx := context.Background()
	owner, token := h.login()
	_, otherToken := h.login()
	const collection = "/v1/focus-categories"

	add := func(name string) int64 {
		t.Helper()
		w := h.call(http.MethodPost, collection, token, map[string]string{"name": name})
		var c focus.Category
		if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil || c.ID <= 0 {
			t.Fatalf("add %s: %s", name, w.Body)
		}
		return c.ID
	}
	session := func(category int64, start time.Time) focus.SyncSession {
		return focus.SyncSession{ClientID: uuid.NewString(), Name: "S", CategoryID: &category, StartedAt: start,
			EndedAt: start.Add(20 * time.Minute), DurationSeconds: 1200, CompletionReason: "end"}
	}
	upload := func(want string, sessions ...focus.SyncSession) {
		t.Helper()
		res, err := h.svc.Focus.Sync(ctx, owner.String(), focus.SyncRequest{Sessions: sessions})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Sessions {
			if r.Status != want {
				t.Fatalf("status = %s, want %s", r.Status, want)
			}
		}
	}
	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := h.db.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	sessionsIn := func(category int64) int {
		t.Helper()
		return count("SELECT count(*) FROM focus_sessions WHERE category_server_id=$1", category)
	}
	streak := func(tz string, current, best int) {
		t.Helper()
		loc, err := time.LoadLocation(tz)
		if err != nil {
			t.Fatal(err)
		}
		today := time.Now().In(loc).Format(time.DateOnly)
		res, err := h.svc.Focus.Stats(ctx, owner.String(), today, today, tz)
		if err != nil {
			t.Fatal(err)
		}
		if res.Streak.Current != current || res.Streak.Best != best {
			t.Fatalf("streak in %s = %d/%d, want %d/%d", tz, res.Streak.Current, res.Streak.Best, current, best)
		}
	}

	reading, work := add("Reading"), add("Work")
	// Noon UTC on each past day. Reading holds an old five-day run and the last four days.
	now := time.Now().UTC()
	noon := func(ago int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()-ago, 12, 0, 0, 0, time.UTC)
	}
	streak("UTC", 0, 0) // saves the time zone
	var readingSessions []focus.SyncSession
	for _, ago := range []int{20, 19, 18, 17, 16, 4, 3, 2, 1} {
		readingSessions = append(readingSessions, session(reading, noon(ago)))
	}
	paused := &readingSessions[len(readingSessions)-1]
	paused.EndedAt = paused.EndedAt.Add(time.Minute)
	paused.Breaks = []focus.Break{{Type: "break", StartedAt: paused.StartedAt.Add(time.Minute), DurationSeconds: 60}}
	upload("ok", readingSessions...)
	upload("ok", session(work, noon(3).Add(time.Hour)))
	streak("UTC", 4, 5)
	h.expect(h.call(http.MethodPost, "/v1/focus-sessions/"+paused.ClientID+"/feedback", token,
		map[string]any{"mood": "good", "submittedAt": time.Now().UTC()}), 201, "")

	pausedID := count("SELECT server_id FROM focus_sessions WHERE client_id=$1", paused.ClientID)
	details := func() (metadata, feedback int) {
		return count("SELECT count(*) FROM focus_session_metadata WHERE focus_session_id=$1", pausedID),
			count("SELECT count(*) FROM focus_session_feedback WHERE session_server_id=$1", pausedID)
	}
	if metadata, feedback := details(); metadata != 1 || feedback != 1 {
		t.Fatalf("breaks and moods stored: %d and %d, want 1 and 1", metadata, feedback)
	}

	path := categoryPath(reading)
	h.expect(h.call(http.MethodDelete, path, otherToken, nil), 404, "CATEGORY_NOT_FOUND")
	h.expect(h.call(http.MethodDelete, collection+"/abc", token, nil), 422, "INVALID_CATEGORY")
	if sessionsIn(reading) != 9 {
		t.Fatal("a refused delete removed sessions")
	}

	first := h.call(http.MethodDelete, path, token, nil)
	h.expect(first, 200, "")
	var deleted focus.Category
	if err := json.Unmarshal(first.Body.Bytes(), &deleted); err != nil || deleted.ArchivedAt == nil {
		t.Fatalf("not archived: %s", first.Body)
	}
	if sessionsIn(reading) != 0 || sessionsIn(work) != 1 {
		t.Fatalf("sessions left: reading %d, work %d; want 0 and 1", sessionsIn(reading), sessionsIn(work))
	}
	if metadata, feedback := details(); metadata != 0 || feedback != 0 {
		t.Fatalf("breaks and moods left: %d and %d", metadata, feedback)
	}

	// The streak holds right away, after a new session, and in a zone where yesterday is another day.
	streak("UTC", 4, 5)
	late := session(reading, noon(2).Add(3*time.Hour)) // from a phone that was offline
	upload("CATEGORY_DELETED", late, readingSessions[0])
	upload("ok", session(work, noon(1).Add(5*time.Hour)))
	streak("UTC", 4, 5)
	streak("Pacific/Pago_Pago", 4, 5)
	streak("UTC", 4, 5)

	// A session still running when its category was deleted is kept, also when the delete is repeated.
	running := session(reading, deleted.ArchivedAt.Add(-10*time.Minute))
	upload("ok", running)
	if again := h.call(http.MethodDelete, path, token, nil); again.Code != 200 || again.Body.String() != first.Body.String() {
		t.Fatalf("repeat changed the category: %s", again.Body)
	}
	if sessionsIn(reading) != 1 {
		t.Fatal("repeating the delete removed a later session")
	}

	// Installed apps archive with PATCH, which keeps the sessions.
	h.expect(h.call(http.MethodPatch, categoryPath(work), token, map[string]bool{"archived": true}), 200, "")
	h.expect(h.call(http.MethodDelete, categoryPath(work), token, nil), 200, "")
	if sessionsIn(work) != 2 {
		t.Fatalf("archiving left %d sessions, want 2", sessionsIn(work))
	}
}
