// Package focus holds the rules for focus sessions, their breaks, moods and categories, and the
// daily streak. It knows nothing about HTTP or SQL.
package focus

import (
	"context"
	"time"
)

// Recorder counts saved sessions. category is its key, or empty without one.
type Recorder interface {
	SessionSaved(ctx context.Context, category string, endedEarly bool, focused time.Duration)
}

// Service applies the rules and saves the results in its store.
type Service struct {
	store    Store
	recorder Recorder
}

func New(store Store, recorder Recorder) *Service { return &Service{store, recorder} }
