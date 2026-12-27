package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	sdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// histogram collects reader and returns the points of the named histogram, one string of
// "key=value" labels per point.
func histogram(t *testing.T, reader *sdk.ManualReader, name string) []string {
	t.Helper()
	var all metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &all); err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, s := range all.ScopeMetrics {
		for _, m := range s.Metrics {
			if data, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == name {
				for _, p := range data.DataPoints {
					found = append(found, p.Attributes.Encoded(attribute.DefaultEncoder()))
				}
			}
		}
	}
	slices.Sort(found)
	return found
}

func TestHTTPLabelsRequestsByRoute(t *testing.T) {
	reader := sdk.NewManualReader()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("POST /things", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) })
	mux.HandleFunc("GET /panics", func(w http.ResponseWriter, r *http.Request) { panic("boom") })
	handler, err := HTTP(sdk.NewMeterProvider(sdk.WithReader(reader)), mux)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range [][2]string{
		{"GET", "/things/secret-1"}, {"GET", "/things/secret-2"}, {"POST", "/things"},
		{"GET", "/panics"}, {"GET", "/unknown/secret-3"}, {"MADEUP", "/things"},
	} {
		func() {
			defer func() { recover() }()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(request[0], request[1], nil))
		}()
	}
	want := []string{
		"http.request.method=GET,http.response.status_code=200,http.route=/things/{id}",
		"http.request.method=GET,http.response.status_code=404,http.route=none",
		"http.request.method=GET,http.response.status_code=500,http.route=/panics",
		"http.request.method=POST,http.response.status_code=409,http.route=/things",
		"http.request.method=_OTHER,http.response.status_code=405,http.route=none",
	}
	if got := histogram(t, reader, "http.server.request.duration"); !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestQueryName(t *testing.T) {
	for sql, want := range map[string]string{
		"-- name: session_lookup\n\t\tSELECT 1": "session_lookup",
		"select 1":                              "SELECT",
		"-- a migration\nCREATE TABLE x()":      "CREATE",
	} {
		if got := queryName(context.Background(), sql); got != want {
			t.Errorf("%q: got %q want %q", sql, got, want)
		}
	}
}

func TestTraceQueriesSendsOnlyTheName(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	reader := sdk.NewManualReader()
	TraceQueries(sdk.NewMeterProvider(sdk.WithReader(reader)), config)
	db, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(context.Background(), "-- name: lookup\nSELECT $1::text", "private"); err != nil {
		t.Fatal(err)
	}
	got := histogram(t, reader, "db.client.operation.duration")
	if !slices.Contains(got, "db.operation.name=lookup,db.system.name=postgresql,pgx.operation.type=query") {
		t.Fatalf("no named query in %q", got)
	}
	if all := strings.Join(got, "\n"); strings.Contains(all, "private") || strings.Contains(all, config.ConnConfig.Host) {
		t.Fatalf("labels hold more than the name: %s", all)
	}
}

func TestStartSendsOnShutdown(t *testing.T) {
	var sends atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/otlp/v1/metrics" && r.Header.Get("Authorization") == "Basic abc=" {
			sends.Add(1)
		}
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL+"/otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Basic%20abc%3D")
	provider, stop, err := Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	handler, err := HTTP(provider, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sends.Load() != 1 {
		t.Fatalf("got %d signed sends, want 1", sends.Load())
	}
}

func TestStopGivesUpAtItsDeadline(t *testing.T) {
	release := make(chan struct{})
	collector := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer collector.Close()
	defer close(release)
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	_, stop, err := Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if stop(ctx) == nil {
		t.Fatal("want an error when the endpoint does not answer")
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("stop took %s", took)
	}
}

func TestStartWithoutEndpointDoesNothing(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	provider, stop, err := Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.(*sdk.MeterProvider); ok {
		t.Fatal("measurements are on without an endpoint")
	}
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
