package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"lockin-api/internal/auth"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

type created struct{ body any }

type endpoint func(http.ResponseWriter, *http.Request) (any, error)

func wrap(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := uuid.Must(uuid.NewV7()).String()
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 131072)
		result, e := fn(w, r)
		if e != nil {
			status := http.StatusServiceUnavailable
			code := "SERVICE_UNAVAILABLE"
			var f auth.Fault
			if errors.As(e, &f) {
				code = string(f)
				switch f {
				case auth.Invalid:
					status = 400
				case auth.InvalidBatch, auth.InvalidCategory, auth.InvalidFeedback:
					status = 422
				case auth.CategoryNotFound, auth.SessionNotFound:
					status = http.StatusNotFound
				case auth.CategoryConflict, auth.SessionConflict, auth.FeedbackExists:
					status = 409
				case auth.SyncTooLarge:
					status = http.StatusRequestEntityTooLarge
				default:
					status = 401
				}
			}
			w.WriteHeader(status)
			result = map[string]string{"code": code, "requestId": id}
		}
		if e == nil && result == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if response, ok := result.(created); ok {
			w.WriteHeader(http.StatusCreated)
			result = response.body
		}
		json.NewEncoder(w).Encode(result)
	}
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return auth.Invalid
	}
	return nil
}

func bearer(r *http.Request) (string, bool) {
	kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

// authed validates the session token, hands the handler the authenticated user ID, and surfaces a
// renewed token in response headers when the session is near expiry.
func authed(s *auth.Service, fn func(*http.Request, string) (any, error)) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		token, ok := bearer(r)
		if !ok {
			return nil, auth.Unauthorized
		}
		userID, renewal, err := s.Authenticate(r.Context(), token)
		if err != nil {
			return nil, err
		}
		if renewal != nil {
			w.Header().Set("Lockin-Session-Token", renewal.Token)
			w.Header().Set("Lockin-Session-Expires-At", renewal.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return fn(r, userID)
	}
}

func New(s *auth.Service) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /v1/auth/google", wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Token          string `json:"googleIdToken"`
			InstallationID string `json:"installationId"`
		}
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return s.SignIn(r.Context(), b.Token, b.InstallationID)
	}))
	m.HandleFunc("POST /v1/auth/logout", wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		token, ok := bearer(r)
		if !ok {
			return nil, auth.Unauthorized
		}
		return nil, s.Logout(r.Context(), token)
	}))
	m.HandleFunc("GET /v1/me", wrap(authed(s, func(r *http.Request, userID string) (any, error) {
		return s.Me(r.Context(), userID)
	})))
	m.HandleFunc("POST /v1/focus-sessions/{sessionId}/events", wrap(authed(s, func(r *http.Request, userID string) (any, error) {
		var batch auth.Batch
		if decode(r, &batch) != nil {
			return nil, auth.InvalidBatch
		}
		return s.SyncFocus(r.Context(), userID, r.PathValue("sessionId"), batch)
	})))
	m.HandleFunc("GET /v1/focus-sessions", wrap(authed(s, func(r *http.Request, userID string) (any, error) {
		q := r.URL.Query()
		return s.FocusHistory(r.Context(), userID, q.Get("from"), q.Get("to"), q.Get("cursor"))
	})))
	m.HandleFunc("POST /v1/sync", wrap(authed(s, func(r *http.Request, userID string) (any, error) {
		var req auth.SyncRequest
		if decode(r, &req) != nil {
			return nil, auth.Invalid
		}
		return s.Sync(r.Context(), userID, req)
	})))
	registerCategoryRoutes(m, s)
	registerFeedbackRoutes(m, s)
	return m
}
