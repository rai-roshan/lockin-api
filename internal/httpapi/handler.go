package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"io"
	"lockin-api/internal/auth"
	"net/http"
	"strings"
	"time"
)

type created struct{ body any }

type endpoint func(*http.Request) (any, error)

func wrap(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 32768)
		result, e := fn(r)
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
				case auth.CategoryConflict, auth.SessionConflict, auth.FeedbackExists, auth.Conflict, auth.RetryExpired, auth.RecoveryExpired:
					status = 409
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
func New(s *auth.Service) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /v1/auth/challenge", wrap(func(r *http.Request) (any, error) {
		var b struct {
			InstallationID string   `json:"installationId"`
			PublicKey      auth.Key `json:"publicKey"`
		}
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return s.Challenge(r.Context(), b.InstallationID, b.PublicKey)
	}))
	m.HandleFunc("POST /v1/auth/google", wrap(func(r *http.Request) (any, error) {
		var b struct {
			ChallengeID string `json:"challengeId"`
			Token       string `json:"googleIdToken"`
		}
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return s.SignIn(r.Context(), b.ChallengeID, b.Token, r.Header.Get("Idempotency-Key"), r.Header.Get("DPoP"))
	}))
	m.HandleFunc("POST /v1/auth/refresh", wrap(func(r *http.Request) (any, error) {
		var b struct {
			Token string `json:"refreshToken"`
		}
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return s.Refresh(r.Context(), b.Token, r.Header.Get("Idempotency-Key"), r.Header.Get("DPoP"))
	}))
	m.HandleFunc("POST /v1/auth/logout", wrap(func(r *http.Request) (any, error) {
		if kind, bearer, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(kind, "Bearer") && bearer != "" {
			return nil, s.Logout(r.Context(), bearer, "", "")
		}
		var b struct {
			Token string `json:"refreshToken"`
		}
		if e := decode(r, &b); e != nil {
			return nil, e
		}
		return nil, s.Logout(r.Context(), "", b.Token, r.Header.Get("DPoP"))
	}))
	m.HandleFunc("GET /v1/me", wrap(func(r *http.Request) (any, error) {
		kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
			return nil, auth.Unauthorized
		}
		return s.Me(r.Context(), token)
	}))
	m.HandleFunc("POST /v1/focus-sessions/{sessionId}/events", wrap(func(r *http.Request) (any, error) {
		kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
			return nil, auth.Unauthorized
		}
		var batch auth.Batch
		if decode(r, &batch) != nil {
			return nil, auth.InvalidBatch
		}
		return s.SyncFocus(r.Context(), token, r.PathValue("sessionId"), batch)
	}))
	m.HandleFunc("GET /v1/focus-sessions", wrap(func(r *http.Request) (any, error) {
		kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
			return nil, auth.Unauthorized
		}
		q := r.URL.Query()
		return s.FocusHistory(r.Context(), token, q.Get("from"), q.Get("to"), q.Get("cursor"))
	}))
	registerCategoryRoutes(m, s)
	registerFeedbackRoutes(m, s)
	return m
}
