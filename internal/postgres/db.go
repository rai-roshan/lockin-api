// Package postgres stores the API's data in PostgreSQL. It holds all SQL, and implements the stores
// that the identity and focus packages define.
package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// Supabase's session pooler allows 15 connections, and a deploy runs two instances for a while.
	maxConnections = 6

	// A request gives up after 10 seconds, but PostgreSQL would carry on without these.
	statementTimeout = 9 * time.Second
	lockTimeout      = 3 * time.Second
)

// LimitWaits caps the pool's connections and how long a query may run or wait for a lock.
func LimitWaits(config *pgxpool.Config) {
	config.MaxConns = maxConnections
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout=%d; SET lock_timeout=%d",
			statementTimeout.Milliseconds(), lockTimeout.Milliseconds()))
		return err
	}
}

// VerifyServer makes the pool connect only to a server whose certificate is signed by caPEM and
// names the host, like sslmode=verify-full. sslmode=require encrypts without checking either.
func VerifyServer(config *pgxpool.Config, caPEM string) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(caPEM)) {
		return errors.New("no certificate in the database CA")
	}
	config.ConnConfig.TLSConfig = &tls.Config{RootCAs: roots, ServerName: config.ConnConfig.Host, MinVersion: tls.VersionTLS12}
	config.ConnConfig.Fallbacks = nil // they could connect without TLS
	return nil
}

// Check reports whether PostgreSQL answers a query.
func Check(ctx context.Context, db *pgxpool.Pool) error {
	var one int
	return db.QueryRow(ctx, `-- name: health_check
		SELECT 1`).Scan(&one)
}
