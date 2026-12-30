package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/focus"
	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
	"lockin-api/internal/metrics"
	"lockin-api/internal/postgres"
	"lockin-api/internal/ratelimit"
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

// setUpLogs makes log entries JSON on Cloud Run, with the field names Cloud Logging reads.
func setUpLogs() {
	if os.Getenv("K_SERVICE") == "" {
		return
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) > 0 {
			return a
		}
		switch a.Key {
		case slog.MessageKey:
			a.Key = "message"
		case slog.LevelKey:
			a.Key = "severity"
			if a.Value.String() == slog.LevelWarn.String() {
				a.Value = slog.StringValue("WARNING")
			}
		}
		return a
	}})))
	// What still goes through log is log.Fatal.
	slog.SetLogLoggerLevel(slog.LevelError)
}

func required(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatal("missing ", name)
	}
	return v
}

// serve handles requests on listener until ctx is cancelled, then stops accepting connections and
// waits up to drain for in-flight requests. Requests that outlast drain are closed and reported as an error.
func serve(ctx context.Context, server *http.Server, listener net.Listener, drain time.Duration) error {
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	if err := server.Shutdown(drainCtx); err != nil {
		return errors.Join(err, server.Close())
	}
	return nil
}

// backfillCategoryKeys prints every category with its key, and exits with an error if keys would clash.
func backfillCategoryKeys(ctx context.Context, db *pgxpool.Pool, dryRun bool) {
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
		log.Fatal("category key backfill failed: ", err)
	}
	if dryRun {
		fmt.Printf("Dry run: %d of %d categories need a new key, no duplicates. Nothing was changed.\n", changed, len(categories))
	} else {
		fmt.Printf("Updated %d of %d categories. Every category has a key.\n", changed, len(categories))
	}
}

func main() {
	setUpLogs()
	command := strings.Join(os.Args[1:], " ")
	switch command {
	case "", "migrate", "backfill-category-keys", "backfill-category-keys --dry-run":
	default:
		log.Fatal("usage: lockin-api [migrate | backfill-category-keys [--dry-run]]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" && os.Getenv("PGHOST") == "" {
		log.Fatal("set DATABASE_URL or PostgreSQL connection environment variables")
	}
	config, e := pgxpool.ParseConfig(databaseURL)
	if e != nil {
		log.Fatal("invalid database configuration")
	}
	postgres.LimitWaits(config)
	if ca := os.Getenv("DATABASE_CA_CERT"); ca != "" {
		if e := postgres.VerifyServer(config, ca); e != nil {
			log.Fatal("invalid DATABASE_CA_CERT: ", e)
		}
	} else if os.Getenv("K_SERVICE") != "" {
		slog.Warn("DATABASE_CA_CERT is not set, so the database server's identity is not checked")
	}
	meters, stopMetrics, e := metrics.Start(ctx)
	if e != nil {
		log.Fatal("invalid metrics configuration: ", e)
	}
	metrics.TraceQueries(meters, config)
	db, e := pgxpool.NewWithConfig(ctx, config)
	if e != nil {
		log.Fatal("invalid database configuration")
	}
	defer db.Close()
	if command == "backfill-category-keys --dry-run" {
		backfillCategoryKeys(ctx, db, true)
		return
	}
	if e := postgres.Migrate(ctx, db); e != nil {
		log.Fatal("database migration failed: ", e)
	}
	switch command {
	case "migrate":
		return
	case "backfill-category-keys":
		backfillCategoryKeys(ctx, db, false)
		return
	}
	// Not ctx: sign-ins still draining after SIGTERM may need to fetch Google's keys.
	google := identity.NewGoogle(context.Background(), googleKeys, required("GOOGLE_AUDIENCE"))
	product, e := metrics.NewProduct(meters)
	if e != nil {
		log.Fatal("cannot count product metrics: ", e)
	}
	services := httpapi.Services{
		Identity: identity.New(postgres.NewAccounts(db), postgres.NewSessions(db), google, product,
			identity.Config{Lifetime: sessionLifetime, RenewWindow: renewWindow}),
		Focus:   focus.New(postgres.NewFocus(db), product),
		Healthy: func(ctx context.Context) error { return postgres.Check(ctx, db) },
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	// Counts live in this process, so the limits are exact only while Cloud Run runs one instance.
	limits := httpapi.Limits{
		Overall: ratelimit.NewMemory(overallPerIP, time.Minute),
		SignIn:  ratelimit.NewMemory(signInPerIP, time.Minute),
		User:    ratelimit.NewMemory(requestsPerUser, time.Minute),
		Sync:    ratelimit.NewMemory(uploadsPerUser, time.Minute),
	}
	if e := metrics.RecordPool(meters, db); e != nil {
		log.Fatal("cannot measure the connection pool: ", e)
	}
	handler, e := metrics.HTTP(meters, httpapi.New(services, limits))
	if e != nil {
		log.Fatal("cannot measure requests: ", e)
	}
	server := http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	listener, e := net.Listen("tcp", addr)
	if e != nil {
		log.Fatal(e)
	}
	served := serve(ctx, &server, listener, drainTimeout)
	flushCtx, cancel := context.WithTimeout(context.Background(), metrics.FlushTimeout)
	defer cancel()
	if e := stopMetrics(flushCtx); e != nil {
		slog.Warn("last metrics were not sent", "error", e)
	}
	if served != nil {
		log.Fatal("server stopped: ", served)
	}
	slog.Info("server stopped cleanly")
}
