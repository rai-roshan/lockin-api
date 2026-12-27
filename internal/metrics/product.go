package metrics

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	// maxCategories limits how many category keywords one process reports. People type their own
	// categories, and each new one adds a series to the metrics bill.
	maxCategories = 200

	// Parentheses keep these apart from categories people name "Other" or "None".
	otherCategory = "(other)"
	noCategory    = "(none)"
)

// Product counts what people do in the app. A nil Product counts nothing.
type Product struct {
	signUps          metric.Int64Counter
	sessions         metric.Int64Counter
	categorySessions metric.Int64Counter
	focus            metric.Float64Counter

	mu         sync.Mutex
	categories map[string]bool
}

// NewProduct creates the product counters.
func NewProduct(provider metric.MeterProvider) (*Product, error) {
	meter := provider.Meter(scope)
	p := &Product{categories: map[string]bool{}}
	var err error
	if p.signUps, err = meter.Int64Counter("lockin.signups",
		metric.WithDescription("Accounts created.")); err != nil {
		return nil, err
	}
	if p.sessions, err = meter.Int64Counter("lockin.sessions",
		metric.WithDescription("Focus sessions saved, by result.")); err != nil {
		return nil, err
	}
	if p.categorySessions, err = meter.Int64Counter("lockin.category.sessions",
		metric.WithDescription("Focus sessions saved, by category keyword.")); err != nil {
		return nil, err
	}
	if p.focus, err = meter.Float64Counter("lockin.focus", metric.WithUnit("s"),
		metric.WithDescription("Focused time saved, breaks left out.")); err != nil {
		return nil, err
	}
	return p, nil
}

// SignUp counts a new account.
func (p *Product) SignUp(ctx context.Context) {
	if p != nil {
		p.signUps.Add(ctx, 1)
	}
}

// SessionSaved counts a newly saved session. category is its keyword, or empty when it has none.
func (p *Product) SessionSaved(ctx context.Context, category string, endedEarly bool, focused time.Duration) {
	if p == nil {
		return
	}
	result := "completed"
	if endedEarly {
		result = "ended_early"
	}
	p.sessions.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	p.categorySessions.Add(ctx, 1, metric.WithAttributes(attribute.String("category", p.categoryLabel(category))))
	p.focus.Add(ctx, focused.Seconds())
}

// categoryLabel returns category, or otherCategory once maxCategories different ones were seen.
func (p *Product) categoryLabel(category string) string {
	if category == "" {
		return noCategory
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.categories[category] {
		if len(p.categories) >= maxCategories {
			return otherCategory
		}
		p.categories[category] = true
	}
	return category
}
