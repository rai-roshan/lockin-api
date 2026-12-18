package auth

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	InvalidCategory  Fault = "INVALID_CATEGORY"
	CategoryConflict Fault = "CATEGORY_CONFLICT"
	CategoryNotFound Fault = "CATEGORY_NOT_FOUND"
)

type FocusCategory struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Color      string     `json:"color"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ArchivedAt *time.Time `json:"archivedAt"`
}

const categoryColumns = "id,name,color,created_at,updated_at,archived_at"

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

// DefaultCategoryColor is the palette key used when a category is created without one.
const DefaultCategoryColor = "blue"

var categoryColors = map[string]bool{
	"blue": true, "green": true, "orange": true, "red": true,
	"purple": true, "teal": true, "pink": true, "graphite": true,
}

func categoryColor(color string) (string, error) {
	if color == "" {
		return DefaultCategoryColor, nil
	}
	if !categoryColors[color] {
		return "", InvalidCategory
	}
	return color, nil
}

func (s *Service) ListFocusCategories(ctx context.Context, token string, includeArchived bool) ([]FocusCategory, error) {
	profile, err := s.Me(ctx, token)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT "+categoryColumns+`
		FROM focus_categories WHERE owner_id=$1 AND ($2 OR archived_at IS NULL)
		ORDER BY lower(name),id`, profile.ID, includeArchived)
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

func (s *Service) CreateFocusCategory(ctx context.Context, token string, id uuid.UUID, name, color string) (FocusCategory, bool, error) {
	name, err := categoryName(name)
	if err != nil || id == uuid.Nil {
		return FocusCategory{}, false, InvalidCategory
	}
	if color, err = categoryColor(color); err != nil {
		return FocusCategory{}, false, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return FocusCategory{}, false, err
	}
	defer tx.Rollback(ctx)
	owner, err := lockFocusOwner(ctx, tx, token)
	if err != nil {
		return FocusCategory{}, false, err
	}
	c, err := readCategory(tx.QueryRow(ctx, "SELECT "+categoryColumns+" FROM focus_categories WHERE owner_id=$1 AND id=$2", owner, id))
	if err == nil {
		if c.Name != name || c.Color != color {
			return FocusCategory{}, false, CategoryConflict
		}
		return c, false, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return FocusCategory{}, false, err
	}
	c, err = readCategory(tx.QueryRow(ctx, "INSERT INTO focus_categories(owner_id,id,name,color) VALUES($1,$2,$3,$4) RETURNING "+categoryColumns, owner, id, name, color))
	if err != nil {
		return FocusCategory{}, false, categoryWriteError(err)
	}
	return c, true, tx.Commit(ctx)
}

// UpdateFocusCategory renames and/or recolours a category, or archives it.
// Archiving cannot be combined with other changes.
func (s *Service) UpdateFocusCategory(ctx context.Context, token string, id uuid.UUID, name, color *string, archive bool) (FocusCategory, error) {
	edits := name != nil || color != nil
	if id == uuid.Nil || edits == archive {
		return FocusCategory{}, InvalidCategory
	}
	if name != nil {
		clean, err := categoryName(*name)
		if err != nil {
			return FocusCategory{}, err
		}
		name = &clean
	}
	if color != nil {
		if *color == "" || !categoryColors[*color] {
			return FocusCategory{}, InvalidCategory
		}
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return FocusCategory{}, err
	}
	defer tx.Rollback(ctx)
	owner, err := lockFocusOwner(ctx, tx, token)
	if err != nil {
		return FocusCategory{}, err
	}
	c, err := readCategory(tx.QueryRow(ctx, `
		UPDATE focus_categories SET name=COALESCE($3,name), color=COALESCE($5,color),
		    archived_at=CASE WHEN $4 THEN COALESCE(archived_at,clock_timestamp()) ELSE archived_at END,
		    updated_at=CASE WHEN ($4 AND archived_at IS NULL) OR ($3 IS NOT NULL AND name<>$3)
		                         OR ($5 IS NOT NULL AND color<>$5)
		                    THEN clock_timestamp() ELSE updated_at END
		WHERE owner_id=$1 AND id=$2 RETURNING `+categoryColumns, owner, id, name, archive, color))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, CategoryNotFound
	}
	if err != nil {
		return c, categoryWriteError(err)
	}
	return c, tx.Commit(ctx)
}

func categoryWriteError(err error) error {
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" && constraint.ConstraintName == "focus_category_active_name" {
		return CategoryConflict
	}
	return err
}
