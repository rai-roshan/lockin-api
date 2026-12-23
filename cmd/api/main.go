package main

import (
	"context"
	"errors"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
	"lockin-api/internal/ratelimit"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	sessionLifetime = 90 * 24 * time.Hour
	renewWindow     = 10 * 24 * time.Hour
	// Cloud Run sends SIGKILL 10 seconds after SIGTERM; draining for less leaves time to close the pool.
	drainTimeout = 8 * time.Second

	// Requests per minute, which is also the largest burst.
	overallPerIP    = 300
	signInPerIP     = 10
	requestsPerUser = 60
)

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

func main() {
	migrateOnly := len(os.Args) == 2 && os.Args[1] == "migrate"
	if len(os.Args) > 1 && !migrateOnly {
		log.Fatal("usage: lockin-api [migrate]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" && os.Getenv("PGHOST") == "" {
		log.Fatal("set DATABASE_URL or PostgreSQL connection environment variables")
	}
	db, e := pgxpool.New(ctx, databaseURL)
	if e != nil {
		log.Fatal("invalid database configuration")
	}
	defer db.Close()
	if auth.Migrate(ctx, db) != nil {
		log.Fatal("database migration failed")
	}
	if migrateOnly {
		return
	}
	// Not ctx: sign-ins still draining after SIGTERM may need to fetch Google's keys.
	client := oidc.ClientContext(context.Background(), &http.Client{Timeout: 5 * time.Second})
	keys := oidc.NewRemoteKeySet(client, "https://www.googleapis.com/oauth2/v3/certs")
	verifier := oidc.NewVerifier("https://accounts.google.com", keys, &oidc.Config{ClientID: required("GOOGLE_AUDIENCE"), SupportedSigningAlgs: []string{"RS256"}})
	s := auth.New(db, verifier, auth.NewPostgresSessions(db, sessionLifetime), renewWindow)
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.DeleteExpiredSessions(ctx) != nil {
					log.Print("session cleanup failed")
				}
			}
		}
	}()
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	// Counts live in this process, so the limits are exact only while Cloud Run runs one instance.
	limits := httpapi.Limits{
		Overall: ratelimit.NewMemory(overallPerIP, time.Minute),
		SignIn:  ratelimit.NewMemory(signInPerIP, time.Minute),
		User:    ratelimit.NewMemory(requestsPerUser, time.Minute),
	}
	server := http.Server{Addr: addr, Handler: httpapi.New(s, limits), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	listener, e := net.Listen("tcp", addr)
	if e != nil {
		log.Fatal(e)
	}
	if e := serve(ctx, &server, listener, drainTimeout); e != nil {
		log.Fatal("server stopped: ", e)
	}
	log.Print("server stopped cleanly")
}
