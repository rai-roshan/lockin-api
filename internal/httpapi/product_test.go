package httpapi_test

import (
	"context"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	sdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"lockin-api/internal/auth"
	"lockin-api/internal/metrics"
)

// countProduct makes svc count, and returns a function that reads the totals by name and label.
func countProduct(t *testing.T, svc *auth.Service) func() map[string]float64 {
	t.Helper()
	reader := sdk.NewManualReader()
	product, err := metrics.NewProduct(sdk.NewMeterProvider(sdk.WithReader(reader)))
	if err != nil {
		t.Fatal(err)
	}
	svc.CountProduct(product)
	return func() map[string]float64 {
		t.Helper()
		var all metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &all); err != nil {
			t.Fatal(err)
		}
		totals := map[string]float64{}
		add := func(name string, labels attribute.Set, value float64) {
			totals[name+"{"+labels.Encoded(attribute.DefaultEncoder())+"}"] = value
		}
		for _, s := range all.ScopeMetrics {
			for _, m := range s.Metrics {
				switch data := m.Data.(type) {
				case metricdata.Sum[int64]:
					for _, p := range data.DataPoints {
						add(m.Name, p.Attributes, float64(p.Value))
					}
				case metricdata.Sum[float64]:
					for _, p := range data.DataPoints {
						add(m.Name, p.Attributes, p.Value)
					}
				}
			}
		}
		return totals
	}
}

func TestSyncCountsNewSessionsOnce(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = auth.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	svc := auth.New(db, nil, auth.NewPostgresSessions(db, time.Hour), 0)
	totals := countProduct(t, svc)
	owner := uuid.NewString()
	if _, err := db.Exec(ctx, "INSERT INTO users(id) VALUES($1)", owner); err != nil {
		t.Fatal(err)
	}
	deep, _, err := svc.CreateFocusCategory(ctx, owner, uuid.New(), "Deep  Work", "")
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := svc.CreateFocusCategory(ctx, owner, uuid.New(), "Old One", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE focus_categories SET key_word=NULL WHERE id=$1", old.ID); err != nil {
		t.Fatal(err)
	}

	start := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Hour)
	session := func(hour int, category *uuid.UUID, length time.Duration, reason string) auth.SyncSession {
		begin := start.Add(time.Duration(hour) * time.Hour)
		return auth.SyncSession{ClientID: uuid.NewString(), Name: "Focus", CategoryID: category, StartedAt: begin,
			EndedAt: begin.Add(length), DurationSeconds: 600, CompletionReason: reason}
	}
	withBreak := session(0, &deep.ID, 15*time.Minute, "end")
	withBreak.Breaks = []auth.FocusBreak{{Type: "break", StartedAt: start.Add(time.Minute), DurationSeconds: 300}}
	early := session(1, &deep.ID, 2*time.Minute, "finish_early")
	stranger := uuid.New()
	request := auth.SyncRequest{Sessions: []auth.SyncSession{
		withBreak,
		early,
		session(2, nil, 10*time.Minute, "end"),
		session(3, &old.ID, 10*time.Minute, "end"),
		session(1, nil, 10*time.Minute, "end"),       // overlaps early
		session(5, &stranger, 10*time.Minute, "end"), // not the owner's category
		session(6, &deep.ID, 11*time.Minute, "end"),  // ends at the wrong time
	}}
	want := map[string]float64{
		"lockin.sessions{result=completed}":            3,
		"lockin.sessions{result=ended_early}":          1,
		"lockin.category.sessions{category=deep_work}": 2,
		"lockin.category.sessions{category=(none)}":    1,
		"lockin.category.sessions{category=old_one}":   1,
		"lockin.focus{}": 600 + 120 + 600 + 600,
	}
	for _, attempt := range []string{"first upload", "repeated upload"} {
		result, err := svc.Sync(ctx, owner, request)
		if err != nil {
			t.Fatal(err)
		}
		for i, status := range []string{"ok", "ok", "ok", "ok", "SESSION_CONFLICT", "INVALID_SESSION", "INVALID_SESSION"} {
			if result.Sessions[i].Status != status {
				t.Fatalf("%s: session %d is %q, want %q", attempt, i, result.Sessions[i].Status, status)
			}
		}
		if got := totals(); !maps.Equal(got, want) {
			t.Fatalf("%s: got %v want %v", attempt, got, want)
		}
	}
}
