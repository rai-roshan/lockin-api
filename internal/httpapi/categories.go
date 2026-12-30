package httpapi

import (
	"net/http"
	"strconv"

	"lockin-api/internal/focus"
)

func (a api) categories(r *http.Request, userID string) (any, error) {
	include := r.URL.Query().Get("includeArchived")
	if include != "" && include != "false" && include != "true" {
		return nil, focus.InvalidCategory
	}
	categories, err := a.Focus.Categories(r.Context(), userID, include == "true")
	return struct {
		Categories []focus.Category `json:"categories"`
	}{categories}, err
}

func (a api) createCategory(r *http.Request, userID string) (any, error) {
	var body struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if decode(r, &body) != nil {
		return nil, focus.InvalidCategory
	}
	category, added, err := a.Focus.CreateCategory(r.Context(), userID, body.Name, body.Color)
	if added {
		return created{category}, err
	}
	return category, err
}

func (a api) updateCategory(r *http.Request, userID string) (any, error) {
	id, err := categoryID(r)
	var body struct {
		Name     *string `json:"name"`
		Color    *string `json:"color"`
		Archived *bool   `json:"archived"`
	}
	if err != nil || decode(r, &body) != nil ||
		(body.Archived != nil && (!*body.Archived || body.Name != nil || body.Color != nil)) {
		return nil, focus.InvalidCategory
	}
	return a.Focus.UpdateCategory(r.Context(), userID, id, body.Name, body.Color, body.Archived != nil)
}

func (a api) deleteCategory(r *http.Request, userID string) (any, error) {
	id, err := categoryID(r)
	if err != nil {
		return nil, focus.InvalidCategory
	}
	return a.Focus.DeleteCategory(r.Context(), userID, id)
}

func categoryID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("categoryId"), 10, 64)
}
