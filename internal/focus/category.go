package focus

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"lockin-api/internal/fault"
)

var (
	InvalidCategory  = fault.New(fault.Invalid, "INVALID_CATEGORY")
	CategoryConflict = fault.New(fault.Conflict, "CATEGORY_CONFLICT")
	CategoryNotFound = fault.New(fault.NotFound, "CATEGORY_NOT_FOUND")
	CategoryLimit    = fault.New(fault.Conflict, "CATEGORY_LIMIT")
	// CategoryDeleted is a sync status: the session ended before its category was deleted.
	CategoryDeleted = fault.New(fault.Conflict, "CATEGORY_DELETED")
)

// Limits on one user's categories. Deleted ones keep their row, so they have a limit of their own.
const (
	maxCategories    = 200
	maxCategoryNames = 1000 // deleted ones included
)

type Category struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Key        string     `json:"-"` // empty until the backfill has run
	Color      string     `json:"color"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ArchivedAt *time.Time `json:"archivedAt"`
}

// CategoryKey is what makes two category names the same: lowercase, with each run of spaces as one
// underscore. Other characters stay, so names in any script or emoji keep a meaningful key.
// After changing it, run the backfill so stored keys follow.
func CategoryKey(name string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(name))), "_")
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

func (s *Service) Categories(ctx context.Context, userID string, includeArchived bool) ([]Category, error) {
	return s.store.Categories(ctx, userID, includeArchived)
}

// CreateCategory adds a category, or updates the owner's category with the same key, restoring it
// if it was archived. That makes a retry safe, although the ID comes from the store. An empty color
// keeps the existing category's colour. It reports whether a category was added.
func (s *Service) CreateCategory(ctx context.Context, userID, name, color string) (category Category, added bool, err error) {
	name, err = categoryName(name)
	if err != nil || (color != "" && !categoryColors[color]) {
		return Category{}, false, InvalidCategory
	}
	key := CategoryKey(name)
	err = s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		count, err := tx.CountCategories(ctx, key)
		if err != nil {
			return err
		}
		if count.full() {
			return CategoryLimit
		}
		category, err = tx.RestoreCategory(ctx, key, name, color)
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if color == "" {
			color = DefaultCategoryColor
		}
		category, err = tx.AddCategory(ctx, name, key, color)
		added = err == nil
		return err
	})
	if err != nil {
		return Category{}, false, err
	}
	return category, added, nil
}

// full reports whether there is no room for the key that was counted.
func (c CategoryCount) full() bool {
	addsActive := !c.Known || c.Archived
	return (addsActive && c.Active >= maxCategories) || (!c.Known && c.All >= maxCategoryNames)
}

// UpdateCategory renames or recolours a category, or archives it, but not both at once.
func (s *Service) UpdateCategory(ctx context.Context, userID string, id int64, name, color *string, archive bool) (category Category, err error) {
	edits := name != nil || color != nil
	if edits == archive {
		return Category{}, InvalidCategory
	}
	change := CategoryChange{Color: color, Archive: archive}
	if name != nil {
		clean, err := categoryName(*name)
		if err != nil {
			return Category{}, err
		}
		key := CategoryKey(clean)
		change.Name, change.Key = &clean, &key
	}
	if color != nil && !categoryColors[*color] {
		return Category{}, InvalidCategory
	}
	err = s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		category, err = tx.ChangeCategory(ctx, id, change)
		return err
	})
	return category, categoryError(err)
}

// DeleteCategory archives a category and permanently deletes its sessions, with their breaks and
// moods. The streak stays as it was. An archived category is left alone, so a retry is safe.
func (s *Service) DeleteCategory(ctx context.Context, userID string, id int64) (category Category, err error) {
	err = s.store.InOwnerTx(ctx, userID, func(tx Tx) error {
		category, err = tx.Category(ctx, id)
		if err != nil || category.ArchivedAt != nil {
			return err
		}
		// Save the streak while the sessions that earned it are still here.
		if err := refreshStreak(ctx, tx); err != nil {
			return err
		}
		if err := tx.DeleteCategorySessions(ctx, id); err != nil {
			return err
		}
		category, err = tx.ChangeCategory(ctx, id, CategoryChange{Archive: true})
		return err
	})
	return category, categoryError(err)
}

func categoryError(err error) error {
	if errors.Is(err, ErrNotFound) {
		return CategoryNotFound
	}
	return err
}
