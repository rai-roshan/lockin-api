package metrics

import (
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// HTTP times every request to next by route, method and status. The route is the pattern that
// matched, such as /v1/focus-categories/{categoryId}, so IDs in paths are not recorded. Requests
// that reach no route, such as unknown paths and callers over the per-IP limit, count as "none".
func HTTP(provider metric.MeterProvider, next http.Handler) (http.Handler, error) {
	duration, err := provider.Meter(scope).Float64Histogram("http.server.request.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Time to handle a request."),
		metric.WithExplicitBucketBoundaries(0.01, 0.025, 0.05, 0.1, 0.2, 0.3, 0.5, 0.75, 1, 2, 5, 10))
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		finished := false
		defer func() {
			status := recorder.status
			if status == 0 {
				status = http.StatusOK
				if !finished { // the handler panicked before answering
					status = http.StatusInternalServerError
				}
			}
			duration.Record(r.Context(), time.Since(start).Seconds(), metric.WithAttributes(
				attribute.String("http.route", route(r)),
				attribute.String("http.request.method", method(r)),
				attribute.Int("http.response.status_code", status),
			))
		}()
		next.ServeHTTP(recorder, r)
		finished = true
	}), nil
}

// route relies on ServeMux storing the matched pattern on the request, so nothing between HTTP and
// the mux may replace the request.
func route(r *http.Request) string {
	if r.Pattern == "" {
		return "none"
	}
	if _, path, ok := strings.Cut(r.Pattern, " "); ok {
		return path
	}
	return r.Pattern
}

// method groups unusual methods, because callers can send any text as one.
func method(r *http.Request) string {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return r.Method
	}
	return "_OTHER"
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
