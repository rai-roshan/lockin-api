package main

import (
	"context"
	"encoding/base64"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5/pgxpool"
	"lockin-api/internal/auth"
	"lockin-api/internal/httpapi"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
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
	key, e := base64.StdEncoding.DecodeString(required("RETRY_KEY"))
	if e != nil {
		log.Fatal("invalid RETRY_KEY")
	}
	s, e := auth.New(db, verifier, key, strings.TrimRight(required("PUBLIC_ORIGIN"), "/")+"/v1/auth/google")
	if e != nil {
		log.Fatal(e)
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			if auth.Cleanup(ctx, db) != nil {
				log.Print("auth cleanup failed")
			}
		}
	}()
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	server := http.Server{Addr: addr, Handler: httpapi.New(s), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	log.Fatal(server.ListenAndServe())
}
