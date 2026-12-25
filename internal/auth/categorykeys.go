package auth

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"
)

// categoryKey is what makes two category names the same: lowercase, with each run of spaces as one
// underscore. Other characters stay, so names in any script or emoji keep a meaningful key.
// After changing it, run the backfill so stored keys follow.
func categoryKey(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(name))), "_")
}

// CategoryKeyRow is one category as the backfill sees it.
type CategoryKeyRow struct {
	OwnerIntID int64
	ID         uuid.UUID
	Name       string
	Archived   bool
	Key        string
	Changed    bool // the stored key is missing or out of date
	Duplicate  bool // another category of the same owner has the same key
}

// BackfillCategoryKeys brings every stored key in line with categoryKey and returns all categories.
// It is safe to repeat. If any key would be duplicated it writes nothing and returns an error with
// the rows. A dry run never writes, and also works before migration 014 has added the column.
func BackfillCategoryKeys(ctx context.Context, db *pgxpool.Pool, dryRun bool) ([]CategoryKeyRow, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if !dryRun {
		if _, err = tx.Exec(ctx, "LOCK TABLE focus_categories IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return nil, err
		}
	}
	// Through to_jsonb, a missing key_word column reads as NULL.
	rows, err := tx.Query(ctx, `SELECT owner_int_id,id,name,archived_at IS NOT NULL,to_jsonb(c)->>'key_word'
		FROM focus_categories c ORDER BY owner_int_id,created_at,id`)
	if err != nil {
		return nil, err
	}
	type ownedKey struct {
		owner int64
		key   string
	}
	count := map[ownedKey]int{}
	categories, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CategoryKeyRow, error) {
		var c CategoryKeyRow
		var stored *string
		if err := row.Scan(&c.OwnerIntID, &c.ID, &c.Name, &c.Archived, &stored); err != nil {
			return c, err
		}
		c.Key = categoryKey(c.Name)
		c.Changed = stored == nil || *stored != c.Key
		count[ownedKey{c.OwnerIntID, c.Key}]++
		return c, nil
	})
	if err != nil {
		return nil, err
	}
	duplicates := 0
	for i := range categories {
		if count[ownedKey{categories[i].OwnerIntID, categories[i].Key}] > 1 {
			categories[i].Duplicate = true
			duplicates++
		}
	}
	if duplicates > 0 {
		return categories, fmt.Errorf("%d categories share a key with another one; nothing was changed", duplicates)
	}
	if dryRun {
		return categories, nil
	}
	// Clear every outdated key first, because one category's new key can be another's outdated one.
	batch := &pgx.Batch{}
	for _, c := range categories {
		if c.Changed {
			batch.Queue("UPDATE focus_categories SET key_word=NULL WHERE owner_int_id=$1 AND id=$2", c.OwnerIntID, c.ID)
		}
	}
	for _, c := range categories {
		if c.Changed {
			batch.Queue("UPDATE focus_categories SET key_word=$3 WHERE owner_int_id=$1 AND id=$2", c.OwnerIntID, c.ID, c.Key)
		}
	}
	if err = tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return categories, tx.Commit(ctx)
}
