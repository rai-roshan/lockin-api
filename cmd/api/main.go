// Command api is the Lock In server. This package only reads settings and connects the parts.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // so time zones don't depend on the image

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"lockin-api/internal/config"
	"lockin-api/internal/focus"
	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
	"lockin-api/internal/metrics"
	"lockin-api/internal/postgres"
	"lockin-api/internal/ratelimit"
)

const (
	sessionLifetime = 90 * 24 * time.Hour
	renewWindow     = 10 * 24 * time.Hour
	// Cloud Run sends SIGKILL 10 seconds after SIGTERM; draining for less leaves time to send the
	// last metrics (metrics.FlushTimeout) and close the pool.
	drainTimeout = 7 * time.Second

	// Requests per minute, which is also the largest burst.
	overallPerIP    = 300
	signInPerIP     = 10
	requestsPerUser = 60
	uploadsPerUser  = 10
)

const googleKeys = "https://www.googleapis.com/oauth2/v3/certs"

const usage = "usage: lockin-api [migrate | backfill-category-keys [--dry-run]]"

func main() {
	setUpLogs()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, strings.Join(os.Args[1:], " ")); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, command string) error {
	var settings config.Config
	switch command {
	case "":
		var err error
		if settings, err = config.Read(os.Getenv); err != nil {
			return err
		}
	case "migrate", "backfill-category-keys", "backfill-category-keys --dry-run":
	default:
		return errors.New(usage)
	}
	meters, stopMetrics, err := metrics.Start(ctx)
	if err != nil {
		return fmt.Errorf("invalid metrics configuration: %w", err)
	}
	db, err := openDatabase(ctx, meters)
	if err != nil {
		return err
	}
	defer db.Close()

	if command == "backfill-category-keys --dry-run" {
		return backfillCategoryKeys(ctx, db, true)
	}
	if err := postgres.Migrate(ctx, db); err != nil {
		return fmt.Errorf("database migration failed: %w", err)
	}
	switch command {
	case "migrate":
		return nil
	case "backfill-category-keys":
		return backfillCategoryKeys(ctx, db, false)
	}

	handler, err := newHandler(db, meters, settings)
	if err != nil {
		return err
	}
	server := http.Server{Addr: settings.Address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	listener, err := net.Listen("tcp", settings.Address)
	if err != nil {
		return err
	}
	served := serve(ctx, &server, listener, drainTimeout)
	flushCtx, cancel := context.WithTimeout(context.Background(), metrics.FlushTimeout)
	defer cancel()
	if err := stopMetrics(flushCtx); err != nil {
		slog.Warn("last metrics were not sent", "error", err)
	}
	if served != nil {
		return fmt.Errorf("server stopped: %w", served)
	}
	slog.Info("server stopped cleanly")
	return nil
}

func openDatabase(ctx context.Context, meters metric.MeterProvider) (*pgxpool.Pool, error) {
	database, err := config.ReadDatabase(os.Getenv)
	if err != nil {
		return nil, err
	}
	postgres.LimitWaits(database.Pool)
	if database.CA != "" {
		if err := postgres.VerifyServer(database.Pool, database.CA); err != nil {
			return nil, fmt.Errorf("invalid DATABASE_CA_CERT: %w", err)
		}
	} else if config.OnCloudRun(os.Getenv) {
		slog.Warn("DATABASE_CA_CERT is not set, so the database server's identity is not checked")
	}
	metrics.TraceQueries(meters, database.Pool)
	db, err := pgxpool.NewWithConfig(ctx, database.Pool)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	return db, nil
}

// newHandler connects the services to their stores, and the API to the services.
func newHandler(db *pgxpool.Pool, meters metric.MeterProvider, settings config.Config) (http.Handler, error) {
	product, err := metrics.NewProduct(meters)
	if err != nil {
		return nil, fmt.Errorf("cannot count product metrics: %w", err)
	}
	if err := metrics.RecordPool(meters, db); err != nil {
		return nil, fmt.Errorf("cannot measure the connection pool: %w", err)
	}
	// Not the context of the signal: sign-ins still draining after SIGTERM may need Google's keys.
	google := identity.NewGoogle(context.Background(), googleKeys, settings.GoogleAudience)
	services := httpapi.Services{
		Identity: identity.New(postgres.NewAccounts(db), postgres.NewSessions(db), google, product,
			identity.Config{Lifetime: sessionLifetime, RenewWindow: renewWindow}),
		Focus:   focus.New(postgres.NewFocus(db), product),
		Healthy: func(ctx context.Context) error { return postgres.Check(ctx, db) },
	}
	// Counts live in this process, so the limits are exact only while Cloud Run runs one instance.
	limits := httpapi.Limits{
		Overall: ratelimit.NewMemory(overallPerIP, time.Minute),
		SignIn:  ratelimit.NewMemory(signInPerIP, time.Minute),
		User:    ratelimit.NewMemory(requestsPerUser, time.Minute),
		Sync:    ratelimit.NewMemory(uploadsPerUser, time.Minute),
	}
	handler, err := metrics.HTTP(meters, httpapi.New(services, limits))
	if err != nil {
		return nil, fmt.Errorf("cannot measure requests: %w", err)
	}
	return handler, nil
}

// backfillCategoryKeys prints every category with its key, and returns an error if keys would clash.
func backfillCategoryKeys(ctx context.Context, db *pgxpool.Pool, dryRun bool) error {
	categories, err := postgres.BackfillCategoryKeys(ctx, db, dryRun)
	changed := 0
	for _, c := range categories {
		note := ""
		if c.Changed {
			changed++
			note += " [new key]"
		}
		if c.Archived {
			note += " [deleted]"
		}
		if c.Duplicate {
			note += " [DUPLICATE]"
		}
		fmt.Printf("user %d  category %d  %q -> %s%s\n", c.OwnerIntID, c.ID, c.Name, c.Key, note)
	}
	if err != nil {
		return fmt.Errorf("category key backfill failed: %w", err)
	}
	if dryRun {
		fmt.Printf("Dry run: %d of %d categories need a new key, no duplicates. Nothing was changed.\n", changed, len(categories))
	} else {
		fmt.Printf("Updated %d of %d categories. Every category has a key.\n", changed, len(categories))
	}
	return nil
}
