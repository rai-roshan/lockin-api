package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"lockin-api/internal/fault"
	"lockin-api/internal/focus"
)

// Focus implements focus.Store. Its other methods are beside the tables they read.
type Focus struct {
	db     *pgxpool.Pool
	writes *turns
}

func NewFocus(db *pgxpool.Pool) Focus { return Focus{db, &turns{}} }

// ownerTx implements focus.Tx for the user whose row the transaction has locked.
type ownerTx struct {
	tx    pgx.Tx
	owner int64
}

func (f Focus) InOwnerTx(ctx context.Context, userID string, fn func(focus.Tx) error) error {
	done, err := f.writes.take(ctx, userID)
	if err != nil {
		return err
	}
	defer done()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	owner := ownerTx{tx: tx}
	err = tx.QueryRow(ctx, `-- name: owner_lock
		SELECT int_id FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&owner.owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return fault.InvalidLogin
	}
	if err != nil {
		return err
	}
	if err := fn(owner); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (o ownerTx) Savepoint(ctx context.Context, fn func() error) error {
	savepoint, err := o.tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(); err != nil {
		// Without the rollback the outer transaction can't go on, so the caller must not take err for
		// a problem with this item alone.
		if e := savepoint.Rollback(ctx); e != nil {
			return fmt.Errorf("undoing after %v: %w", err, e)
		}
		return err
	}
	return savepoint.Commit(ctx)
}

// orNotFound names the error for a query without rows.
func orNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return focus.ErrNotFound
	}
	return err
}
