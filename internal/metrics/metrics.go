// Package metrics measures the API and pushes the results to an OpenTelemetry endpoint.
package metrics

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdk "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	notrace "go.opentelemetry.io/otel/trace/noop"
)

const scope = "lockin-api"

// Start returns the provider that measurements go through, and a function that sends what is left
// and stops. Totals are sent every minute to OTEL_EXPORTER_OTLP_ENDPOINT, with
// OTEL_EXPORTER_OTLP_HEADERS for sign-in. Without an endpoint nothing is measured.
//
// On Cloud Run with request-based billing the process only runs during requests, startup and
// shutdown, so in a quiet spell totals wait for the next of those.
func Start(ctx context.Context) (metric.MeterProvider, func(context.Context) error, error) {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return noop.NewMeterProvider(), func(context.Context) error { return nil }, nil
	}
	exporter, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, nil, err
	}
	// The instance ID keeps the totals of each process apart, because every start counts from zero.
	attributes := []attribute.KeyValue{
		attribute.String("service.name", "lockin-api"),
		attribute.String("service.instance.id", uuid.NewString()),
	}
	if revision := os.Getenv("K_REVISION"); revision != "" { // set by Cloud Run
		attributes = append(attributes, attribute.String("service.version", revision))
	}
	provider := sdk.NewMeterProvider(
		sdk.WithReader(sdk.NewPeriodicReader(exporter)),
		sdk.WithResource(resource.NewSchemaless(attributes...)),
	)
	if err := runtime.Start(runtime.WithMeterProvider(provider)); err != nil {
		return nil, nil, err
	}
	return provider, provider.Shutdown, nil
}

// TraceQueries times every query of pools made from config.
func TraceQueries(provider metric.MeterProvider, config *pgxpool.Config) {
	config.ConnConfig.Tracer = otelpgx.NewTracer(
		otelpgx.WithMeterProvider(provider),
		otelpgx.WithTracerProvider(notrace.NewTracerProvider()),
		otelpgx.WithMetricOperationName(queryName),
	)
}

// RecordPool reports how busy the connection pool is.
func RecordPool(provider metric.MeterProvider, db *pgxpool.Pool) error {
	return otelpgx.RecordStats(db,
		otelpgx.WithStatsMeterProvider(provider),
		// Replaces the default name, which includes the database host.
		otelpgx.WithStatsAttributes(attribute.String("db.client.connection.pool.name", "lockin")),
	)
}

// queryName returns the name in a query's leading "-- name:" comment, or else its first SQL word.
func queryName(ctx context.Context, sql string) string {
	if rest, ok := strings.CutPrefix(sql, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, "\n")
		return strings.TrimSpace(name)
	}
	return otelpgx.SQLOperationName(ctx, sql)
}

// FlushTimeout is how long the final send may take during shutdown.
const FlushTimeout = 1500 * time.Millisecond
