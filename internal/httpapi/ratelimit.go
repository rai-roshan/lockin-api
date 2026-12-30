package httpapi

import (
	"context"
	"lockin-api/internal/ratelimit"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Limits are the rate limits the API enforces. A nil limiter leaves that limit off.
type Limits struct {
	Overall ratelimit.Limiter // every request, per client IP
	SignIn  ratelimit.Limiter // Google sign-in, per client IP
	User    ratelimit.Limiter // authenticated requests, per user across devices
	Sync    ratelimit.Limiter // uploads, per user across devices, on top of User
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

// limitByIP applies l to every request before it reaches next.
func limitByIP(l ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := take(r.Context(), l, clientIP(r)); err != nil {
			wrap(func(http.ResponseWriter, *http.Request) (any, error) { return nil, err })(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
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
