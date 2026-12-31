package auth

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestWalkStreak(t *testing.T) {
	d := func(y, m, day int) time.Time { return civilUTC(y, m, day) }
	days := []time.Time{d(2024, 1, 1), d(2024, 1, 2), d(2024, 1, 3), d(2024, 1, 5), d(2024, 1, 6)}
	longest, start, last := walkStreak(days)
	if longest != 3 {
		t.Fatalf("longest = %d, want 3", longest)
	}
	if !start.Equal(d(2024, 1, 5)) || !last.Equal(d(2024, 1, 6)) {
		t.Fatalf("current run = %v..%v, want Jan 5..Jan 6", start, last)
	}
	if l, s, e := walkStreak(nil); l != 0 || s != nil || e != nil {
		t.Fatalf("empty = %d,%v,%v, want 0,nil,nil", l, s, e)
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
	if s := streakSummary(5, &start, &last, loc); s.Current != 3 || s.Best != 5 {
		t.Fatalf("active today: current=%d best=%d, want 3/5", s.Current, s.Best)
	}
	// Last active yesterday -> still alive (midnight grace).
	start, last = day(-3), day(-1)
	if s := streakSummary(9, &start, &last, loc); s.Current != 3 {
		t.Fatalf("active yesterday: current=%d, want 3", s.Current)
	}
	// Travelled west: the saved last day is still tomorrow here -> alive.
	start, last = day(-1), day(1)
	if s := streakSummary(9, &start, &last, loc); s.Current != 3 {
		t.Fatalf("active tomorrow: current=%d, want 3", s.Current)
	}
	// Last active two days ago -> lapsed, current 0 but best kept.
	start, last = day(-5), day(-2)
	s := streakSummary(9, &start, &last, loc)
	if s.Current != 0 || s.Best != 9 {
		t.Fatalf("lapsed: current=%d best=%d, want 0/9", s.Current, s.Best)
	}
	if s.LastActiveDate == nil || *s.LastActiveDate != last.Format(dateLayout) {
		t.Fatalf("lastActiveDate = %v, want %s", s.LastActiveDate, last.Format(dateLayout))
	}
	// No streak -> zeros, no last date.
	if s := streakSummary(0, nil, nil, loc); s.Current != 0 || s.Best != 0 || s.LastActiveDate != nil {
		t.Fatalf("empty streak = %+v", s)
	}
}

// testDB spins up an isolated schema with all migrations applied, or skips.
func testDB(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	schema := "focus_test_" + uuid.New().String()[:8]
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	config.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	return ctx, db
}

func TestFocusStats(t *testing.T) {
	ctx, db := testDB(t)
	svc := &Service{db: db}
	const tz = "America/New_York"
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}

	owner := uuid.New()
	var ownerIntID int64
	if err := db.QueryRow(ctx, "INSERT INTO users(id) VALUES($1) RETURNING int_id", owner).Scan(&ownerIntID); err != nil {
		t.Fatal(err)
	}

	// localNoon returns a UTC instant that falls on the given local day in tz, away from midnight.
	now := time.Now().In(loc)
	localNoon := func(offset int) time.Time {
		d := now.AddDate(0, 0, offset)
		return time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, loc).UTC()
	}
	insert := func(startOffset int, focusedSeconds, breakSeconds int) {
		t.Helper()
		started := localNoon(startOffset)
		ended := started.Add(time.Duration(focusedSeconds+breakSeconds) * time.Second)
		var serverID int64
		err := db.QueryRow(ctx, `INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason)
			VALUES($1,$2,'S',$3,$4,$5,'end') RETURNING server_id`,
			ownerIntID, uuid.New(), started, ended, focusedSeconds).Scan(&serverID)
		if err != nil {
			t.Fatal(err)
		}
		if breakSeconds > 0 {
			if _, err := db.Exec(ctx, `INSERT INTO focus_session_metadata(focus_session_id,type,start_time,duration_seconds)
				VALUES($1,'break',$2,$3)`, serverID, started.Add(time.Minute), breakSeconds); err != nil {
				t.Fatal(err)
			}
		}
	}

	// today-5: 1800s (counts). today-4: 700s focused with a 300s break (counts, tests break subtraction).
	// today-3, today-2: nothing (gap). today-1: 300s only (in bars, below streak threshold).
	// today: 300s + 400s = 700s (counts via running total, two sessions).
	insert(-5, 1800, 0)
	insert(-4, 700, 300)
	insert(-1, 300, 0)
	insert(0, 300, 0)
	insert(0, 400, 0)

	from := now.AddDate(0, 0, -5).Format(dateLayout)
	to := now.Format(dateLayout)
	res, err := svc.FocusStats(ctx, owner.String(), from, to, tz)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]DayStat{}
	for _, d := range res.Days {
		got[d.Date] = d
	}
	if len(got) != 4 {
		t.Fatalf("days = %d (%+v), want 4", len(got), res.Days)
	}
	wantSec := map[int]int64{-5: 1800, -4: 700, -1: 300, 0: 700}
	for off, sec := range wantSec {
		date := now.AddDate(0, 0, off).Format(dateLayout)
		if got[date].FocusedSeconds != sec {
			t.Fatalf("%s focusedSeconds = %d, want %d", date, got[date].FocusedSeconds, sec)
		}
	}
	today := now.Format(dateLayout)
	if got[today].SessionCount != 2 {
		t.Fatalf("today sessionCount = %d, want 2", got[today].SessionCount)
	}

	// Active days {today-5, today-4, today}: best run is today-5..today-4 (2); current run is today only (1).
	if res.Streak.Best != 2 {
		t.Fatalf("best = %d, want 2", res.Streak.Best)
	}
	if res.Streak.Current != 1 {
		t.Fatalf("current = %d, want 1", res.Streak.Current)
	}
	if res.Streak.LastActiveDate == nil || *res.Streak.LastActiveDate != today {
		t.Fatalf("lastActiveDate = %v, want %s", res.Streak.LastActiveDate, today)
	}

	// The first read stored the row and the time zone; a second read takes the fast path.
	var storedTZ string
	var longest int
	if err := db.QueryRow(ctx, `SELECT u.time_zone, st.longest FROM users u
		JOIN focus_streak st ON st.owner_int_id=u.int_id WHERE u.int_id=$1`, ownerIntID).Scan(&storedTZ, &longest); err != nil {
		t.Fatal(err)
	}
	if storedTZ != tz || longest != 2 {
		t.Fatalf("stored tz=%q longest=%d, want %q/2", storedTZ, longest, tz)
	}
	if res2, err := svc.FocusStats(ctx, owner.String(), from, to, tz); err != nil || res2.Streak.Best != 2 || res2.Streak.Current != 1 {
		t.Fatalf("fast-path read: %+v err=%v", res2.Streak, err)
	}

	// A bad time zone or range is rejected.
	if _, err := svc.FocusStats(ctx, owner.String(), from, to, "Not/AZone"); err != Invalid {
		t.Fatalf("bad tz err = %v, want Invalid", err)
	}
	if _, err := svc.FocusStats(ctx, owner.String(), to, from, tz); err != Invalid {
		t.Fatalf("reversed range err = %v, want Invalid", err)
	}
}

// TestFocusStatsCategories checks the totals per category over a week, in a zone where the week's edges
// fall on other UTC days.
func TestFocusStatsCategories(t *testing.T) {
	ctx, db := testDB(t)
	svc := &Service{db: db}
	const tz = "Asia/Kolkata"
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	user := func() (id uuid.UUID, intID int64) {
		t.Helper()
		id = uuid.New()
		if err := db.QueryRow(ctx, "INSERT INTO users(id) VALUES($1) RETURNING int_id", id).Scan(&intID); err != nil {
			t.Fatal(err)
		}
		return id, intID
	}
	category := func(owner int64, name string) *int64 {
		t.Helper()
		var id int64
		if err := db.QueryRow(ctx, "INSERT INTO focus_categories(owner_int_id,name) VALUES($1,$2) RETURNING server_id", owner, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return &id
	}
	insert := func(owner int64, category *int64, name string, start time.Time, focused, breakSeconds int) {
		t.Helper()
		var id int64
		if err := db.QueryRow(ctx, `INSERT INTO focus_sessions(owner_int_id,client_id,name,started_at,ended_at,duration_seconds,completion_reason,category_server_id)
			VALUES($1,$2,$3,$4,$5,$6,'end',$7) RETURNING server_id`, owner, uuid.New(), name, start.UTC(),
			start.Add(time.Duration(focused+breakSeconds)*time.Second).UTC(), focused, category).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if breakSeconds > 0 {
			if _, err := db.Exec(ctx, `INSERT INTO focus_session_metadata(focus_session_id,type,start_time,duration_seconds)
				VALUES($1,'break',$2,$3)`, id, start.Add(time.Minute).UTC(), breakSeconds); err != nil {
				t.Fatal(err)
			}
		}
	}
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, loc) }

	owner, ownerID := user()
	_, otherID := user()
	office, study := category(ownerID, "Office"), category(ownerID, "Study")
	insert(ownerID, office, "Old name", at(7, 0, 5), 1800, 0)  // the first minutes of Monday
	insert(ownerID, office, "Office", at(9, 12, 0), 1200, 300) // a break doesn't count
	insert(ownerID, study, "Study", at(9, 15, 0), 3600, 0)     // the most time, though started later
	insert(ownerID, nil, "Reading", at(13, 23, 55), 900, 0)    // the last minutes of Sunday
	insert(ownerID, nil, "Reading", at(8, 9, 0), 60, 0)        // same name, so the same group
	insert(ownerID, nil, "Office", at(8, 10, 0), 60, 0)        // a name alone doesn't join a category
	insert(ownerID, study, "Study", at(6, 23, 55), 5000, 0)    // the week before
	insert(ownerID, study, "Study", at(14, 0, 0), 5000, 0)     // the week after
	insert(otherID, category(otherID, "Office"), "Office", at(9, 9, 0), 5000, 0)

	stats, err := svc.FocusStats(ctx, owner.String(), "2026-12-07", "2026-12-13", tz)
	if err != nil {
		t.Fatal(err)
	}
	want := []CategoryStat{
		{study, "Study", 3600, 1},
		{office, "Office", 3000, 2},
		{nil, "Reading", 960, 2},
		{nil, "Office", 60, 1},
	}
	if !reflect.DeepEqual(stats.Categories, want) {
		t.Fatalf("categories = %+v, want %+v", stats.Categories, want)
	}
	wantDays := []DayStat{{"2026-12-07", 1800, 1}, {"2026-12-08", 120, 2}, {"2026-12-09", 4800, 2}, {"2026-12-13", 900, 1}}
	if !reflect.DeepEqual(stats.Days, wantDays) {
		t.Fatalf("days = %+v, want %+v", stats.Days, wantDays)
	}

	// A renamed category shows its new name for every session.
	if _, err := db.Exec(ctx, "UPDATE focus_categories SET name='Work' WHERE server_id=$1", *office); err != nil {
		t.Fatal(err)
	}
	if stats, err = svc.FocusStats(ctx, owner.String(), "2026-12-07", "2026-12-13", tz); err != nil || stats.Categories[1].Name != "Work" {
		t.Fatalf("after rename: %+v err=%v", stats.Categories, err)
	}

	// A week without sessions is an empty list, not null.
	stats, err = svc.FocusStats(ctx, owner.String(), "2026-11-02", "2026-11-08", tz)
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := json.Marshal(stats); !strings.Contains(string(body), `"days":[],"categories":[]`) {
		t.Fatalf("empty week = %s", body)
	}
}

// TestStreakWriteHook checks that a /v1/sync insert maintains the streak row when the zone is known.
func TestStreakWriteHook(t *testing.T) {
	ctx, db := testDB(t)
	svc := New(db, nil, NewPostgresSessions(db, 90*24*time.Hour), 10*24*time.Hour)

	owner := uuid.New()
	var ownerIntID int64
	if err := db.QueryRow(ctx, "INSERT INTO users(id,time_zone) VALUES($1,'UTC') RETURNING int_id", owner).Scan(&ownerIntID); err != nil {
		t.Fatal(err)
	}

	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
	res, err := svc.Sync(ctx, owner.String(), SyncRequest{Sessions: []SyncSession{{
		ClientID: uuid.NewString(), Name: "Focus", StartedAt: started, EndedAt: started.Add(600 * time.Second),
		DurationSeconds: 600, CompletionReason: "end",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions[0].Status != "ok" {
		t.Fatalf("sync status = %s", res.Sessions[0].Status)
	}

	var longest int
	var last time.Time
	if err := db.QueryRow(ctx, "SELECT longest, streak_last FROM focus_streak WHERE owner_int_id=$1", ownerIntID).Scan(&longest, &last); err != nil {
		t.Fatalf("streak row not maintained on sync: %v", err)
	}
	if longest != 1 {
		t.Fatalf("longest = %d, want 1", longest)
	}
	if want := started.Format(dateLayout); last.Format(dateLayout) != want {
		t.Fatalf("streak_last = %s, want %s", last.Format(dateLayout), want)
	}
}
