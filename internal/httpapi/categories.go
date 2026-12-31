package httpapi

import (
	"net/http"
	"strconv"

	"lockin-api/internal/focus"
	"lockin-api/internal/ratelimit"
)

func registerCategoryRoutes(m *http.ServeMux, s Services, limit ratelimit.Limiter) {
	m.HandleFunc("GET /v1/focus-categories", wrap(authed(s.Identity, limit, func(r *http.Request, userID string) (any, error) {
		include := r.URL.Query().Get("includeArchived")
		if include != "" && include != "false" && include != "true" {
			return nil, focus.InvalidCategory
		}
		categories, err := s.Focus.Categories(r.Context(), userID, include == "true")
		return struct {
			Categories []focus.Category `json:"categories"`
		}{categories}, err
	})))
	m.HandleFunc("POST /v1/focus-categories", wrap(authed(s.Identity, limit, func(r *http.Request, userID string) (any, error) {
		var body struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if decode(r, &body) != nil {
			return nil, focus.InvalidCategory
		}
		category, inserted, err := s.Focus.CreateCategory(r.Context(), userID, body.Name, body.Color)
		if inserted && err == nil {
			return created{category}, nil
		}
		return category, err
	})))
	m.HandleFunc("PATCH /v1/focus-categories/{categoryId}", wrap(authed(s.Identity, limit, func(r *http.Request, userID string) (any, error) {
		id, err := strconv.ParseInt(r.PathValue("categoryId"), 10, 64)
		var body struct {
			Name     *string `json:"name"`
			Color    *string `json:"color"`
			Archived *bool   `json:"archived"`
		}
		if err != nil || decode(r, &body) != nil ||
			(body.Archived != nil && (!*body.Archived || body.Name != nil || body.Color != nil)) {
			return nil, focus.InvalidCategory
		}
		return s.Focus.UpdateCategory(r.Context(), userID, id, body.Name, body.Color, body.Archived != nil)
	})))
	m.HandleFunc("DELETE /v1/focus-categories/{categoryId}", wrap(authed(s.Identity, limit, func(r *http.Request, userID string) (any, error) {
		id, err := strconv.ParseInt(r.PathValue("categoryId"), 10, 64)
		if err != nil {
			return nil, focus.InvalidCategory
		}
		return s.Focus.DeleteCategory(r.Context(), userID, id)
	})))
}
