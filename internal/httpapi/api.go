// Package httpapi translates HTTP requests into calls on the services, and their results and errors
// into responses.
//
// Each route is an endpoint inside the middleware it needs: respond around everything, signedIn for
// a caller with a session, and limitUser for a limit of its own.
package httpapi

import (
	"context"
	"net/http"
	"time"

	"lockin-api/internal/focus"
	"lockin-api/internal/identity"
	"lockin-api/internal/ratelimit"
)

const (
	maxBody = 128 << 10
	// Fits a full batch of sessions with the most breaks allowed.
	maxSyncBody = 512 << 10
)

// Services are what the API makes available over HTTP.
type Services struct {
	Identity *identity.Service
	Focus    *focus.Service
	Healthy  func(context.Context) error // nil error when the database answers
}

// Limits are the rate limits the API enforces. A nil limiter leaves that limit off.
type Limits struct {
	Overall ratelimit.Limiter // every request, per client IP
	SignIn  ratelimit.Limiter // Google sign-in, per client IP
	User    ratelimit.Limiter // authenticated requests, per user across devices
	Sync    ratelimit.Limiter // uploads, per user across devices, on top of User
}

type api struct {
	Services
	limits Limits
}

// New builds the API. Limits are passed in, so where requests are counted is the caller's choice.
func New(services Services, limits Limits) http.Handler {
	a := api{services, limits}
	m := http.NewServeMux()
	// Not /healthz: Cloud Run reserves some paths ending in z.
	m.Handle("GET /health", respond(maxBody, a.health))

	m.Handle("POST /v1/auth/google", respond(maxBody, a.signIn))
	m.Handle("POST /v1/auth/logout", respond(maxBody, a.logout))
	m.Handle("GET /v1/me", respond(maxBody, a.signedIn(a.me)))

	m.Handle("POST /v1/sync", respond(maxSyncBody, a.signedIn(limitUser(limits.Sync, a.sync))))
	m.Handle("GET /v1/focus-sessions", respond(maxBody, a.signedIn(a.history)))
	m.Handle("POST /v1/focus-sessions/{sessionId}/feedback", respond(maxBody, a.signedIn(a.submitFeedback)))
	m.Handle("GET /v1/focus-stats", respond(maxBody, a.signedIn(a.stats)))

	m.Handle("GET /v1/focus-categories", respond(maxBody, a.signedIn(a.categories)))
	m.Handle("POST /v1/focus-categories", respond(maxBody, a.signedIn(a.createCategory)))
	m.Handle("PATCH /v1/focus-categories/{categoryId}", respond(maxBody, a.signedIn(a.updateCategory)))
	m.Handle("DELETE /v1/focus-categories/{categoryId}", respond(maxBody, a.signedIn(a.deleteCategory)))
	return limitByIP(limits.Overall, m)
}

func (a api) health(_ http.ResponseWriter, r *http.Request) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.Healthy(ctx); err != nil {
		return nil, err
	}
	return map[string]string{"status": "ok"}, nil
}
