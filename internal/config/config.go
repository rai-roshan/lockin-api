// Package config reads the server's settings from environment variables.
package config

import (
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Database says which database to use.
type Database struct {
	Pool *pgxpool.Config
	// CA is the certificate that the server's own must be signed by. Without it the server's
	// identity isn't checked.
	CA string
}

// Config is what `lockin-api` needs to serve requests.
type Config struct {
	Address        string
	GoogleAudience string // the OAuth client ID that sign-in tokens must be issued for
}

// OnCloudRun reports whether the process runs on Cloud Run, which sets K_SERVICE.
func OnCloudRun(getenv func(string) string) bool { return getenv("K_SERVICE") != "" }

// ReadDatabase reads DATABASE_URL, or the PG* variables that PostgreSQL's own tools use.
func ReadDatabase(getenv func(string) string) (Database, error) {
	url := getenv("DATABASE_URL")
	if url == "" && getenv("PGHOST") == "" {
		return Database{}, errors.New("set DATABASE_URL or PostgreSQL connection environment variables")
	}
	pool, err := pgxpool.ParseConfig(url)
	if err != nil {
		// The cause isn't added, because it can contain parts of the URL.
		return Database{}, errors.New("invalid database configuration")
	}
	return Database{Pool: pool, CA: getenv("DATABASE_CA_CERT")}, nil
}

// Read reads what serving requests needs besides the database.
func Read(getenv func(string) string) (Config, error) {
	c := Config{Address: getenv("LISTEN_ADDR"), GoogleAudience: getenv("GOOGLE_AUDIENCE")}
	if c.GoogleAudience == "" {
		return c, errors.New("missing GOOGLE_AUDIENCE")
	}
	if c.Address == "" {
		c.Address = "127.0.0.1:8080"
	}
	return c, nil
}
