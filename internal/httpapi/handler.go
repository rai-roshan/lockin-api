package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"lockin-api/internal/auth"
	"lockin-api/internal/ratelimit"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type created struct{ body any }

type endpoint func(http.ResponseWriter, *http.Request) (any, error)

const (
	maxBody = 128 << 10
	// Fits a full batch of sessions with the most breaks allowed.
	maxSyncBody = 512 << 10
)

func wrap(fn endpoint) http.HandlerFunc { return wrapSized(maxBody, fn) }

func wrapSized(limit int64, fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := uuid.Must(uuid.NewV7()).String()
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		result, e := fn(w, r)
		if e != nil {
			status := http.StatusServiceUnavailable
			code := "SERVICE_UNAVAILABLE"
			var f auth.Fault
			var limited rateLimited
			if errors.As(e, &limited) {
				status = http.StatusTooManyRequests
				code = limited.Error()
				seconds := int(math.Ceil(limited.retryAfter.Seconds()))
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
			} else if errors.As(e, &f) {
				code = string(f)
				switch f {
				case auth.Invalid:
					status = 400
				case auth.InvalidSession, auth.InvalidCategory, auth.InvalidFeedback:
					status = 422
				case auth.CategoryNotFound, auth.SessionNotFound:
					status = http.StatusNotFound
				case auth.CategoryConflict, auth.CategoryLimit, auth.SessionConflict, auth.FeedbackExists:
					status = 409
				case auth.SyncTooLarge:
					status = http.StatusRequestEntityTooLarge
				default:
					status = 401
				}
			}
			if status == http.StatusServiceUnavailable {
				logFailure(r, id, e)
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

// logFailure records why a request got a 503, under the request ID the caller was given.
func logFailure(r *http.Request, id string, e error) {
	level := slog.LevelError
	if errors.Is(r.Context().Err(), context.Canceled) {
		level = slog.LevelInfo // the caller hung up
	}
	slog.Log(r.Context(), level, "request failed", "requestId", id, "method", r.Method, "route", r.Pattern, "error", e.Error())
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		err = d.Decode(new(any))
	}
	var tooLarge *http.MaxBytesError
	switch {
	case err == io.EOF:
		return nil
	case errors.As(err, &tooLarge) && tooLarge.Limit == maxSyncBody:
		return auth.SyncTooLarge
	}
	return auth.Invalid
}

func bearer(r *http.Request) (string, bool) {
	kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

func authed(s *auth.Service, limit ratelimit.Limiter, fn func(*http.Request, string) (any, error)) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		token, ok := bearer(r)
		if !ok {
			return nil, auth.Unauthorized
		}
		session, err := s.Authenticate(r.Context(), token)
		if err != nil {
			return nil, err
		}
		if err := take(r.Context(), limit, session.UserID); err != nil {
			return nil, err
		}
		if renewal := s.Renew(r.Context(), session); renewal != nil {
			w.Header().Set("Lockin-Session-Token", renewal.Token)
			w.Header().Set("Lockin-Session-Expires-At", renewal.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return fn(r, session.UserID)
	}
}

// New builds the API. Limits are passed in, so where requests are counted is the caller's choice.
func New(s *auth.Service, limits Limits) http.Handler {
	m := http.NewServeMux()
	// Not /healthz: Cloud Run reserves some paths ending in z.
	m.HandleFunc("GET /health", wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if e := s.CheckDatabase(ctx); e != nil {
			return nil, e
		}
		return map[string]string{"status": "ok"}, nil
	}))
	m.HandleFunc("POST /v1/auth/google", wrap(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if e := take(r.Context(), limits.SignIn, clientIP(r)); e != nil {
			return nil, e
		}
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
	m.HandleFunc("GET /v1/me", wrap(authed(s, limits.User, func(r *http.Request, userID string) (any, error) {
		return s.Me(r.Context(), userID)
	})))
	m.HandleFunc("GET /v1/focus-sessions", wrap(authed(s, limits.User, func(r *http.Request, userID string) (any, error) {
		q := r.URL.Query()
		return s.FocusHistory(r.Context(), userID, q.Get("from"), q.Get("to"), q.Get("cursor"))
	})))
	m.HandleFunc("GET /v1/focus-stats", wrap(authed(s, limits.User, func(r *http.Request, userID string) (any, error) {
		q := r.URL.Query()
		return s.FocusStats(r.Context(), userID, q.Get("from"), q.Get("to"), q.Get("tz"))
	})))
	m.HandleFunc("POST /v1/sync", wrapSized(maxSyncBody, authed(s, limits.User, func(r *http.Request, userID string) (any, error) {
		if err := take(r.Context(), limits.Sync, userID); err != nil {
			return nil, err
		}
		var req auth.SyncRequest
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		return s.Sync(r.Context(), userID, req)
	})))
	registerCategoryRoutes(m, s, limits.User)
	registerFeedbackRoutes(m, s, limits.User)
	return limitByIP(limits.Overall, m)
}
