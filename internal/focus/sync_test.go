package focus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeTx answers with what a test puts in it. Methods a test doesn't expect panic.
type fakeTx struct {
	Tx
	saved      map[uuid.UUID]SavedSession
	categories map[int64]Category
	busy       bool
	broken     error
	zone       string
	added      []Session
	moods      map[int64]string
	streaks    int
}

func (f *fakeTx) Savepoint(_ context.Context, fn func() error) error { return fn() }

func (f *fakeTx) Session(_ context.Context, id uuid.UUID) (SavedSession, error) {
	if s, ok := f.saved[id]; ok {
		return s, nil
	}
	return SavedSession{}, ErrNotFound
}

func (f *fakeTx) Category(_ context.Context, id int64) (Category, error) {
	if c, ok := f.categories[id]; ok {
		return c, nil
	}
	return Category{}, ErrNotFound
}

func (f *fakeTx) Overlaps(context.Context, time.Time, time.Time) (bool, error) {
	return f.busy, f.broken
}

func (f *fakeTx) AddSession(_ context.Context, s Session) (int64, error) {
	f.added = append(f.added, s)
	return int64(len(f.added)), nil
}

func (f *fakeTx) AddMood(_ context.Context, id int64, mood string, _ time.Time) (bool, error) {
	if _, ok := f.moods[id]; ok {
		return false, nil
	}
	f.moods[id] = mood
	return true, nil
}

func (f *fakeTx) Mood(_ context.Context, id int64) (string, time.Time, error) {
	return f.moods[id], time.Time{}, nil
}

func (f *fakeTx) Zone(context.Context) (string, error) { return f.zone, nil }

func (f *fakeTx) ActiveDays(context.Context, string, time.Duration) ([]time.Time, error) {
	return nil, nil
}

func (f *fakeTx) SaveStreak(context.Context, Streak) (int, error) { f.streaks++; return 0, nil }

type fakeStore struct {
	Store
	tx *fakeTx
}

func (f fakeStore) InOwnerTx(_ context.Context, _ string, fn func(Tx) error) error { return fn(f.tx) }

type fakeRecorder struct{ categories []string }

func (r *fakeRecorder) SessionSaved(_ context.Context, category string, _ bool, _ time.Duration) {
	r.categories = append(r.categories, category)
}

func upload(start time.Time, change func(*SyncSession)) SyncSession {
	s := SyncSession{ClientID: uuid.NewString(), Name: "Read", StartedAt: start, EndedAt: start.Add(10 * time.Minute),
		DurationSeconds: 600, CompletionReason: "end"}
	if change != nil {
		change(&s)
	}
	return s
}

func TestSyncDecidesEachSessionAlone(t *testing.T) {
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	stored, deleted := uuid.New(), start.Add(20*time.Minute)
	tx := &fakeTx{
		saved: map[uuid.UUID]SavedSession{stored: {ID: 90, StartedAt: start}},
		categories: map[int64]Category{
			1: {ID: 1, Name: "Deep Work"}, // no key yet
			2: {ID: 2, Name: "Old", Key: "old", ArchivedAt: &deleted},
		},
		zone: "UTC", moods: map[int64]string{},
	}
	recorder := &fakeRecorder{}
	in := func(category int64) func(*SyncSession) { return func(s *SyncSession) { s.CategoryID = &category } }
	great, at := "great", start.Add(11*time.Minute)
	cases := []struct {
		session SyncSession
		status  string
		id      int64
	}{
		{upload(start, in(1)), "ok", 1},
		{upload(start, func(s *SyncSession) { s.ClientID, s.Mood, s.MoodSubmittedAt = stored.String(), &great, &at }), "ok", 90},
		{upload(start, func(s *SyncSession) { s.ClientID = "?" }), "INVALID_SESSION", 0},
		{upload(start, in(3)), "INVALID_SESSION", 0},
		{upload(start, in(2)), "CATEGORY_DELETED", 0},
		{upload(start.Add(15*time.Minute), in(2)), "ok", 2}, // ended after the category was deleted
	}
	var request SyncRequest
	for _, c := range cases {
		request.Sessions = append(request.Sessions, c.session)
	}
	result, err := New(fakeStore{tx: tx}, recorder).Sync(context.Background(), "user", request)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		if got := result.Sessions[i]; got.Status != c.status || got.ServerID != c.id {
			t.Errorf("session %d: got %+v, want %s and %d", i, got, c.status, c.id)
		}
	}
	if len(recorder.categories) != 2 || recorder.categories[0] != "deep_work" || recorder.categories[1] != "old" {
		t.Errorf("recorded %q", recorder.categories)
	}
	if tx.moods[90] != "great" {
		t.Error("the mood sent with a stored session was lost")
	}
	if tx.streaks != 1 {
		t.Errorf("the streak was counted %d times", tx.streaks)
	}
}

func TestSyncConflictAndFailure(t *testing.T) {
	ctx, request := context.Background(), SyncRequest{Sessions: []SyncSession{upload(time.Now().Add(-time.Hour).Truncate(time.Second), nil)}}
	recorder := &fakeRecorder{}
	result, err := New(fakeStore{tx: &fakeTx{busy: true}}, recorder).Sync(ctx, "user", request)
	if err != nil || result.Sessions[0].Status != "SESSION_CONFLICT" {
		t.Fatalf("overlap: %+v, %v", result, err)
	}
	// Anything but a fault fails the upload, and nothing is counted.
	broken := errors.New("connection lost")
	if _, err := New(fakeStore{tx: &fakeTx{broken: broken}}, recorder).Sync(ctx, "user", request); !errors.Is(err, broken) {
		t.Fatalf("got %v", err)
	}
	if len(recorder.categories) != 0 {
		t.Fatalf("recorded %q", recorder.categories)
	}
}

func TestCategoryLimit(t *testing.T) {
	for _, c := range []struct {
		count CategoryCount
		full  bool
	}{
		{CategoryCount{Active: 199, All: 199}, false},
		{CategoryCount{Active: 200, All: 200}, true},
		{CategoryCount{Active: 200, All: 200, Known: true}, false}, // changes an active one
		{CategoryCount{Active: 200, All: 201, Known: true, Archived: true}, true},
		{CategoryCount{Active: 1, All: 1000}, true},
		{CategoryCount{Active: 1, All: 1000, Known: true, Archived: true}, false},
	} {
		if c.count.full() != c.full {
			t.Errorf("%+v: full = %v", c.count, !c.full)
		}
	}
}
