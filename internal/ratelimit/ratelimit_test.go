package ratelimit

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestMemory(limit int, period time.Duration) (*Memory, *time.Time) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := NewMemory(limit, period)
	m.now = func() time.Time { return now }
	return m, &now
}

func expect(t *testing.T, m *Memory, key string, want time.Duration) {
	t.Helper()
	got, err := m.Take(context.Background(), key)
	if err != nil || got != want {
		t.Fatalf("%s: got wait %v (%v), want %v", key, got, err, want)
	}
}

func TestMemoryBurstAndRefill(t *testing.T) {
	m, now := newTestMemory(10, time.Minute)
	for range 10 {
		expect(t, m, "a", 0)
	}
	// Refusals spend nothing, so the wait does not grow.
	expect(t, m, "a", 6*time.Second)
	expect(t, m, "a", 6*time.Second)
	expect(t, m, "b", 0)

	*now = now.Add(4 * time.Second)
	expect(t, m, "a", 2*time.Second)
	*now = now.Add(2 * time.Second)
	expect(t, m, "a", 0)
	expect(t, m, "a", 6*time.Second)

	// An idle bucket refills to the burst and no further.
	*now = now.Add(time.Hour)
	for range 10 {
		expect(t, m, "a", 0)
	}
	expect(t, m, "a", 6*time.Second)
}

func TestMemoryForgetsIdleKeys(t *testing.T) {
	m, now := newTestMemory(10, time.Minute)
	expect(t, m, "idle", 0)
	*now = now.Add(59 * time.Second)
	for range 10 {
		expect(t, m, "busy", 0)
	}
	*now = now.Add(time.Second)
	expect(t, m, "new", 0)
	if _, ok := m.full["idle"]; ok || len(m.full) != 2 {
		t.Fatalf("unexpected keys: %v", m.full)
	}
	expect(t, m, "busy", 5*time.Second)
}

func TestMemoryConcurrentTakes(t *testing.T) {
	m, _ := newTestMemory(50, time.Minute)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if wait, _ := m.Take(context.Background(), "a"); wait == 0 {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 50 {
		t.Fatalf("allowed %d, want 50", allowed.Load())
	}
}
