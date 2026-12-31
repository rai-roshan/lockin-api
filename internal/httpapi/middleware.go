package httpapi

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"lockin-api/internal/fault"
	"lockin-api/internal/ratelimit"
)

// userEndpoint is an endpoint for a signed-in user.
type userEndpoint func(r *http.Request, userID string) (any, error)

// signedIn finds the caller's session, applies the user limit, and hands out a new token when the
// session is close to its end.
func (a api) signedIn(next userEndpoint) endpoint {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		token, ok := bearer(r)
		if !ok {
			return nil, fault.InvalidLogin
		}
		session, err := a.Identity.Authenticate(r.Context(), token)
		if err != nil {
			return nil, err
		}
		if err := take(r.Context(), a.limits.User, session.UserID); err != nil {
			return nil, err
		}
		if renewal := a.Identity.Renew(r.Context(), session); renewal != nil {
			w.Header().Set("Lockin-Session-Token", renewal.Token)
			w.Header().Set("Lockin-Session-Expires-At", renewal.ExpiresAt.UTC().Format(time.RFC3339))
		}
		return next(r, session.UserID)
	}
}

// limitUser applies a limit of its own to an endpoint, on top of the user limit.
func limitUser(l ratelimit.Limiter, next userEndpoint) userEndpoint {
	return func(r *http.Request, userID string) (any, error) {
		if err := take(r.Context(), l, userID); err != nil {
			return nil, err
		}
		return next(r, userID)
	}
}

// limitByIP applies l to every request before it reaches next. It must not replace the request:
// the metrics read the route that the mux stores on it.
func limitByIP(l ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := take(r.Context(), l, clientIP(r)); err != nil {
			respond(maxBody, func(http.ResponseWriter, *http.Request) (any, error) { return nil, err }).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateLimited is the error for a refused request.
type rateLimited struct{ retryAfter time.Duration }

func (rateLimited) Error() string { return "RATE_LIMITED" }

// take spends one request for key, returning rateLimited when none is left. A limiter that fails
// lets the request through: losing the limits for a while is better than an outage.
func take(ctx context.Context, l ratelimit.Limiter, key string) error {
	if l == nil {
		return nil
	}
	wait, err := l.Take(ctx, key)
	if err != nil {
		slog.ErrorContext(ctx, "rate limiter unavailable", "error", err)
		return nil
	}
	if wait > 0 {
		return rateLimited{wait}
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

// clientIP identifies the caller's network. Cloud Run appends the address it saw to
// X-Forwarded-For, so only the last entry can be trusted: a caller can forge the ones before it.
// A load balancer in front of Cloud Run would add its own entry and change which one to read.
// IPv6 callers are grouped by /64, because one device can use any address within its own.
func clientIP(r *http.Request) string {
	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	last := forwarded[strings.LastIndex(forwarded, ",")+1:]
	addr, err := netip.ParseAddr(strings.TrimSpace(last))
	if err != nil {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if addr, err = netip.ParseAddr(host); err != nil {
			return r.RemoteAddr
		}
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}
