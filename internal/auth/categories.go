package auth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	InvalidCategory  Fault = "INVALID_CATEGORY"
	CategoryConflict Fault = "CATEGORY_CONFLICT"
	CategoryNotFound Fault = "CATEGORY_NOT_FOUND"
	CategoryLimit    Fault = "CATEGORY_LIMIT"
	// CategoryDeleted is a sync status: the session ended before its category was deleted.
	CategoryDeleted Fault = "CATEGORY_DELETED"
)

// Limits on one user's categories. Deleted ones keep their row, so they have a limit of their own.
const (
	maxCategories    = 200
	maxCategoryNames = 1000 // deleted ones included
)

type FocusCategory struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Color      string     `json:"color"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ArchivedAt *time.Time `json:"archivedAt"`
}

const categoryColumns = "server_id,name,color,created_at,updated_at,archived_at"

func readCategory(row pgx.Row) (FocusCategory, error) {
	var c FocusCategory
	err := row.Scan(&c.ID, &c.Name, &c.Color, &c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt)
	c.CreatedAt = c.CreatedAt.UTC()
	c.UpdatedAt = c.UpdatedAt.UTC()
	if c.ArchivedAt != nil {
		utc := c.ArchivedAt.UTC()
		c.ArchivedAt = &utc
	}
	return c, err
}

func categoryName(name string) (string, error) {
	if strings.ContainsFunc(name, unicode.IsControl) {
		return "", InvalidCategory
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return "", InvalidCategory
	}
	return name, nil
}

const DefaultCategoryColor = "blue"

var categoryColors = map[string]bool{
	"blue": true, "green": true, "orange": true, "red": true,
	"purple": true, "teal": true, "pink": true, "graphite": true,
}

func (s *Service) ListFocusCategories(ctx context.Context, userID string, includeArchived bool) ([]FocusCategory, error) {
	rows, err := s.db.Query(ctx, `-- name: category_list
		SELECT `+categoryColumns+`
		FROM focus_categories WHERE owner_int_id=(SELECT int_id FROM users WHERE id=$1) AND ($2 OR archived_at IS NULL)
		ORDER BY lower(name),server_id`, userID, includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	categories := make([]FocusCategory, 0)
	for rows.Next() {
		c, err := readCategory(rows)
		if err != nil {
			return nil, err
		}
		categories = append(categories, c)
	}
	return categories, rows.Err()
}

// CreateFocusCategory adds a category, or updates the owner's category with the same key, restoring it
// if it was archived. That makes a retry safe, although the ID comes from the database. An empty color
// keeps the existing category's colour. It reports whether a category was added.
func (s *Service) CreateFocusCategory(ctx context.Context, userID, name, color string) (FocusCategory, bool, error) {
	name, err := categoryName(name)
	if err != nil || (color != "" && !categoryColors[color]) {
		return FocusCategory{}, false, InvalidCategory
	}
	key := categoryKey(name)
	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return FocusCategory{}, false, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return FocusCategory{}, false, err
	}
	defer tx.Rollback(ctx)
	// Holding the owner's row means no other request can add the same key in between.
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return FocusCategory{}, false, err
	}
	var active, all int
	var known, archived bool // whether the key exists, and whether that category is deleted
	err = tx.QueryRow(ctx, `-- name: category_count
		SELECT count(*) FILTER (WHERE archived_at IS NULL), count(*), COALESCE(bool_or(key_word=$2),false),
		       COALESCE(bool_or(key_word=$2 AND archived_at IS NOT NULL),false)
		FROM focus_categories WHERE owner_int_id=$1`, ownerIntID, key).Scan(&active, &all, &known, &archived)
	if err != nil {
		return FocusCategory{}, false, err
	}
	if (active >= maxCategories && (!known || archived)) || (all >= maxCategoryNames && !known) {
		return FocusCategory{}, false, CategoryLimit
	}
	c, err := readCategory(tx.QueryRow(ctx, `-- name: category_restore
		UPDATE focus_categories SET name=$3, color=COALESCE(NULLIF($4,''),color), archived_at=NULL,
		    updated_at=CASE WHEN name<>$3 OR ($4<>'' AND color<>$4) OR archived_at IS NOT NULL
		                    THEN clock_timestamp() ELSE updated_at END
		WHERE owner_int_id=$1 AND key_word=$2 RETURNING `+categoryColumns, ownerIntID, key, name, color))
	if err == nil {
		return c, false, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return FocusCategory{}, false, categoryWriteError(err)
	}
	if color == "" {
		color = DefaultCategoryColor
	}
	c, err = readCategory(tx.QueryRow(ctx, "-- name: category_insert\nINSERT INTO focus_categories(owner_int_id,name,key_word,color) VALUES($1,$2,$3,$4) RETURNING "+categoryColumns, ownerIntID, name, key, color))
	if err != nil {
		return FocusCategory{}, false, categoryWriteError(err)
	}
	return c, true, tx.Commit(ctx)
}

func (s *Service) UpdateFocusCategory(ctx context.Context, userID string, id int64, name, color *string, archive bool) (FocusCategory, error) {
	edits := name != nil || color != nil
	if edits == archive {
		return FocusCategory{}, InvalidCategory
	}
	var key *string
	if name != nil {
		clean, err := categoryName(*name)
		if err != nil {
			return FocusCategory{}, err
		}
		cleanKey := categoryKey(clean)
		name, key = &clean, &cleanKey
	}
	if color != nil {
		if *color == "" || !categoryColors[*color] {
			return FocusCategory{}, InvalidCategory
		}
	}
	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return FocusCategory{}, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return FocusCategory{}, err
	}
	defer tx.Rollback(ctx)
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return FocusCategory{}, err
	}
	c, err := readCategory(tx.QueryRow(ctx, `-- name: category_update
		UPDATE focus_categories SET name=COALESCE($3,name), key_word=COALESCE($6,key_word), color=COALESCE($5,color),
		    archived_at=CASE WHEN $4 THEN COALESCE(archived_at,clock_timestamp()) ELSE archived_at END,
		    updated_at=CASE WHEN ($4 AND archived_at IS NULL) OR ($3 IS NOT NULL AND name<>$3)
		                         OR ($5 IS NOT NULL AND color<>$5)
		                    THEN clock_timestamp() ELSE updated_at END
		WHERE owner_int_id=$1 AND server_id=$2 RETURNING `+categoryColumns, ownerIntID, id, name, archive, color, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, CategoryNotFound
	}
	if err != nil {
		return c, categoryWriteError(err)
	}
	return c, tx.Commit(ctx)
}

// DeleteFocusCategory archives a category and permanently deletes its sessions, with their breaks and
// moods. The streak stays as it was. An archived category is left alone, so a retry is safe.
func (s *Service) DeleteFocusCategory(ctx context.Context, userID string, id int64) (FocusCategory, error) {
	done, err := s.writes.take(ctx, userID)
	if err != nil {
		return FocusCategory{}, err
	}
	defer done()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return FocusCategory{}, err
	}
	defer tx.Rollback(ctx)
	ownerIntID, err := lockOwner(ctx, tx, userID)
	if err != nil {
		return FocusCategory{}, err
	}
	var deleted bool
	var tz *string
	err = tx.QueryRow(ctx, `-- name: category_delete_state
		SELECT c.archived_at IS NOT NULL, u.time_zone
		FROM focus_categories c JOIN users u ON u.int_id=c.owner_int_id
		WHERE c.owner_int_id=$1 AND c.server_id=$2`, ownerIntID, id).Scan(&deleted, &tz)
	if errors.Is(err, pgx.ErrNoRows) {
		return FocusCategory{}, CategoryNotFound
	}
	if err != nil {
		return FocusCategory{}, err
	}
	if !deleted {
		// Save the streak while the sessions that earned it are still here. Without a time zone no
		// streak has been shown yet.
		if tz != nil {
			if _, _, _, err := recomputeStreak(ctx, tx, ownerIntID, *tz); err != nil {
				return FocusCategory{}, err
			}
		}
		if _, err := tx.Exec(ctx, `-- name: category_sessions_delete
			DELETE FROM focus_sessions WHERE owner_int_id=$1 AND category_server_id=$2`, ownerIntID, id); err != nil {
			return FocusCategory{}, err
		}
		if _, err := tx.Exec(ctx, `-- name: category_delete
			UPDATE focus_categories SET archived_at=clock_timestamp(), updated_at=clock_timestamp()
			WHERE owner_int_id=$1 AND server_id=$2`, ownerIntID, id); err != nil {
			return FocusCategory{}, err
		}
	}
	c, err := readCategory(tx.QueryRow(ctx, "-- name: category_read\nSELECT "+categoryColumns+
		" FROM focus_categories WHERE owner_int_id=$1 AND server_id=$2", ownerIntID, id))
	if err != nil {
		return c, err
	}
	return c, tx.Commit(ctx)
}

// categoryWriteError reports a taken key or name as a conflict.
func categoryWriteError(err error) error {
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" {
		switch constraint.ConstraintName {
		case "focus_category_key", "focus_category_active_name":
			return CategoryConflict
		}
	}
	return err
}
