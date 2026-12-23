package main

import (
	"context"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
	"lockin-api/internal/ratelimit"
	"log"
	"net/http"
	"os"
	"time"
)

const (
	sessionLifetime = 90 * 24 * time.Hour
	renewWindow     = 10 * 24 * time.Hour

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
func main() {
	migrateOnly := len(os.Args) == 2 && os.Args[1] == "migrate"
	if len(os.Args) > 1 && !migrateOnly {
		log.Fatal("usage: lockin-api [migrate]")
	}
	ctx := context.Background()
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
	client := oidc.ClientContext(ctx, &http.Client{Timeout: 5 * time.Second})
	keys := oidc.NewRemoteKeySet(client, "https://www.googleapis.com/oauth2/v3/certs")
	verifier := oidc.NewVerifier("https://accounts.google.com", keys, &oidc.Config{ClientID: required("GOOGLE_AUDIENCE"), SupportedSigningAlgs: []string{"RS256"}})
	s := auth.New(db, verifier, auth.NewPostgresSessions(db, sessionLifetime), renewWindow)
	go func() {
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if s.DeleteExpiredSessions(ctx) != nil {
				log.Print("session cleanup failed")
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
	log.Fatal(server.ListenAndServe())
}
