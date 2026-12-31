package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"lockin-api/internal/focus"
)

const categoryColumns = "server_id,name,COALESCE(key_word,''),color,created_at,updated_at,archived_at"

func readCategory(row pgx.Row) (focus.Category, error) {
	var c focus.Category
	err := row.Scan(&c.ID, &c.Name, &c.Key, &c.Color, &c.CreatedAt, &c.UpdatedAt, &c.ArchivedAt)
	if err != nil {
		return focus.Category{}, categoryError(err)
	}
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
	if c.ArchivedAt != nil {
		utc := c.ArchivedAt.UTC()
		c.ArchivedAt = &utc
	}
	return c, nil
}

// categoryError reports a taken key or name as a conflict.
func categoryError(err error) error {
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" {
		switch constraint.ConstraintName {
		case "focus_category_key", "focus_category_active_name":
			return focus.CategoryConflict
		}
	}
	return orNotFound(err)
}

func (f Focus) Categories(ctx context.Context, userID string, includeArchived bool) ([]focus.Category, error) {
	rows, err := f.db.Query(ctx, `-- name: category_list
		SELECT `+categoryColumns+`
		FROM focus_categories WHERE owner_int_id=(SELECT int_id FROM users WHERE id=$1) AND ($2 OR archived_at IS NULL)
		ORDER BY lower(name),server_id`, userID, includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	categories := make([]focus.Category, 0)
	for rows.Next() {
		c, err := readCategory(rows)
		if err != nil {
			return nil, err
		}
		categories = append(categories, c)
	}
	return categories, rows.Err()
}

func (o ownerTx) Category(ctx context.Context, id int64) (focus.Category, error) {
	return readCategory(o.tx.QueryRow(ctx, `-- name: category_read
		SELECT `+categoryColumns+` FROM focus_categories WHERE owner_int_id=$1 AND server_id=$2`, o.owner, id))
}

func (o ownerTx) CountCategories(ctx context.Context, key string) (focus.CategoryCount, error) {
	var c focus.CategoryCount
	err := o.tx.QueryRow(ctx, `-- name: category_count
		SELECT count(*) FILTER (WHERE archived_at IS NULL), count(*), COALESCE(bool_or(key_word=$2),false),
		       COALESCE(bool_or(key_word=$2 AND archived_at IS NOT NULL),false)
		FROM focus_categories WHERE owner_int_id=$1`, o.owner, key).Scan(&c.Active, &c.All, &c.Known, &c.Archived)
	return c, err
}

func (o ownerTx) AddCategory(ctx context.Context, name, key, color string) (focus.Category, error) {
	return readCategory(o.tx.QueryRow(ctx, `-- name: category_insert
		INSERT INTO focus_categories(owner_int_id,name,key_word,color) VALUES($1,$2,$3,$4)
		RETURNING `+categoryColumns, o.owner, name, key, color))
}

func (o ownerTx) RestoreCategory(ctx context.Context, key, name, color string) (focus.Category, error) {
	return readCategory(o.tx.QueryRow(ctx, `-- name: category_restore
		UPDATE focus_categories SET name=$3, color=COALESCE(NULLIF($4,''),color), archived_at=NULL,
		    updated_at=CASE WHEN name<>$3 OR ($4<>'' AND color<>$4) OR archived_at IS NOT NULL
		                    THEN clock_timestamp() ELSE updated_at END
		WHERE owner_int_id=$1 AND key_word=$2 RETURNING `+categoryColumns, o.owner, key, name, color))
}

func (o ownerTx) ChangeCategory(ctx context.Context, id int64, change focus.CategoryChange) (focus.Category, error) {
	return readCategory(o.tx.QueryRow(ctx, `-- name: category_update
		UPDATE focus_categories SET name=COALESCE($3,name), key_word=COALESCE($6,key_word), color=COALESCE($5,color),
		    archived_at=CASE WHEN $4 THEN COALESCE(archived_at,clock_timestamp()) ELSE archived_at END,
		    updated_at=CASE WHEN ($4 AND archived_at IS NULL) OR ($3 IS NOT NULL AND name<>$3)
		                         OR ($5 IS NOT NULL AND color<>$5)
		                    THEN clock_timestamp() ELSE updated_at END
		WHERE owner_int_id=$1 AND server_id=$2 RETURNING `+categoryColumns,
		o.owner, id, change.Name, change.Archive, change.Color, change.Key))
}

func (o ownerTx) DeleteCategorySessions(ctx context.Context, id int64) error {
	_, err := o.tx.Exec(ctx, `-- name: category_sessions_delete
		DELETE FROM focus_sessions WHERE owner_int_id=$1 AND category_server_id=$2`, o.owner, id)
	return err
}
