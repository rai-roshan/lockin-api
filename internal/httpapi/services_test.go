package httpapi_test

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/focus"
	"lockin-api/internal/httpapi"
	"lockin-api/internal/identity"
	"lockin-api/internal/metrics"
	"lockin-api/internal/postgres"
)

var defaultSessions = identity.Config{Lifetime: 90 * 24 * time.Hour, RenewWindow: 10 * 24 * time.Hour}

// services builds the services on db. Without a verifier nobody can sign in, and a nil product
// counts nothing.
func services(db *pgxpool.Pool, google identity.Verifier, product *metrics.Product, sessions identity.Config) httpapi.Services {
	return httpapi.Services{
		Identity: identity.New(postgres.NewAccounts(db), postgres.NewSessions(db), google, product, sessions),
		Focus:    focus.New(postgres.NewFocus(db), product),
		Healthy:  func(ctx context.Context) error { return postgres.Check(ctx, db) },
	}
}
