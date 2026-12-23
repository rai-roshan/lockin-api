// Package ratelimit decides whether a caller may make another request. It knows nothing about
// HTTP, users or IP addresses: callers choose the key they count by.
package ratelimit

import (
	"context"
	"sync"
	"time"
)

// Limiter counts requests per key against one limit. Memory is the shipped implementation; the
// interface lets one backed by a shared cache replace it without touching the HTTP handlers.
type Limiter interface {
	// Take spends one request for key. It returns zero when the request is allowed, or how long
	// to wait before the next one will be. A refused request spends nothing. An error means the
	// limiter could not decide, for example because its store is unreachable.
	Take(ctx context.Context, key string) (retryAfter time.Duration, err error)
}

// Memory is a token bucket per key, held in this process. Each instance of the server counts
// separately, and counts are lost on restart.
type Memory struct {
	interval time.Duration // time to refill one request
	burst    time.Duration // time to refill an empty bucket
	now      func() time.Time

	mu sync.Mutex
	// full is when each key's bucket will next be full. A missing key has a full bucket.
	full      map[string]time.Time
	nextSweep time.Time
}

// NewMemory allows bursts of limit requests per key, refilled evenly at limit requests per period.
func NewMemory(limit int, period time.Duration) *Memory {
	interval := period / time.Duration(limit)
	return &Memory{interval: interval, burst: interval * time.Duration(limit), now: time.Now, full: map[string]time.Time{}}
}

func (m *Memory) Take(_ context.Context, key string) (time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	full := m.full[key]
	if full.Before(now) {
		full = now
	}
	full = full.Add(m.interval)
	if wait := full.Sub(now) - m.burst; wait > 0 {
		return wait, nil
	}
	m.full[key] = full
	return 0, nil
}

// sweep forgets keys whose bucket has refilled, at most once per refill period. It runs inside
// Take because Cloud Run gives a background goroutine no CPU between requests.
func (m *Memory) sweep(now time.Time) {
	if now.Before(m.nextSweep) {
		return
	}
	for key, full := range m.full {
		if !full.After(now) {
			delete(m.full, key)
		}
	}
	m.nextSweep = now.Add(m.burst)
}
