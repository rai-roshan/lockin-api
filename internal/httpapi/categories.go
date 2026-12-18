package httpapi

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"lockin-api/internal/auth"
)

func categoryEndpoint(fn func(*http.Request, string) (any, error)) http.HandlerFunc {
	return wrap(func(r *http.Request) (any, error) {
		kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
			return nil, auth.Unauthorized
		}
		return fn(r, token)
	})
}

func registerCategoryRoutes(m *http.ServeMux, s *auth.Service) {
	m.HandleFunc("GET /v1/focus-categories", categoryEndpoint(func(r *http.Request, token string) (any, error) {
		include := r.URL.Query().Get("includeArchived")
		if include != "" && include != "false" && include != "true" {
			return nil, auth.InvalidCategory
		}
		categories, err := s.ListFocusCategories(r.Context(), token, include == "true")
		return struct {
			Categories []auth.FocusCategory `json:"categories"`
		}{categories}, err
	}))
	m.HandleFunc("POST /v1/focus-categories", categoryEndpoint(func(r *http.Request, token string) (any, error) {
		var body struct {
			ID    uuid.UUID `json:"id"`
			Name  string    `json:"name"`
			Color string    `json:"color"`
		}
		if decode(r, &body) != nil {
			return nil, auth.InvalidCategory
		}
		category, inserted, err := s.CreateFocusCategory(r.Context(), token, body.ID, body.Name, body.Color)
		if inserted && err == nil {
			return created{category}, nil
		}
		return category, err
	}))
	m.HandleFunc("PATCH /v1/focus-categories/{categoryId}", categoryEndpoint(func(r *http.Request, token string) (any, error) {
		id, err := uuid.Parse(r.PathValue("categoryId"))
		var body struct {
			Name     *string `json:"name"`
			Color    *string `json:"color"`
			Archived *bool   `json:"archived"`
		}
		if err != nil || decode(r, &body) != nil ||
			(body.Archived != nil && (!*body.Archived || body.Name != nil || body.Color != nil)) {
			return nil, auth.InvalidCategory
		}
		return s.UpdateFocusCategory(r.Context(), token, id, body.Name, body.Color, body.Archived != nil)
	}))
}
