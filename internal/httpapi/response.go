package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"lockin-api/internal/fault"
)

// requestTimeout is how long a request may run before it is given up with a 503.
const requestTimeout = 10 * time.Second

// endpoint answers a request with what to send as JSON, or an error. A nil result sends 204. It may
// set headers, but doesn't write the response.
type endpoint func(http.ResponseWriter, *http.Request) (any, error)

// created is a result that is sent with 201.
type created struct{ body any }

// respond runs an endpoint and writes its answer. It gives the request an ID, a time limit and a
// limit on its body.
func respond(bodyLimit int64, run endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.Must(uuid.NewV7()).String()
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)

		result, err := run(w, r)
		if err != nil {
			refuse(w, r, id, err)
			return
		}
		status := http.StatusOK
		if c, ok := result.(created); ok {
			status, result = http.StatusCreated, c.body
		}
		if result == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(result)
	})
}

// refuse answers with an error's code. What isn't the caller's fault is a 503, and is logged.
func refuse(w http.ResponseWriter, r *http.Request, id string, err error) {
	status, code := http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"
	var limited rateLimited
	var f fault.Fault
	switch {
	case errors.As(err, &limited):
		status, code = http.StatusTooManyRequests, "RATE_LIMITED"
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.retryAfter.Seconds()))))
	case errors.As(err, &f):
		status, code = statuses[f.Kind], f.Code
	default:
		logFailure(r, id, err)
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "requestId": id})
}

var statuses = map[fault.Kind]int{
	fault.Malformed:    http.StatusBadRequest,
	fault.Unauthorized: http.StatusUnauthorized,
	fault.Invalid:      http.StatusUnprocessableEntity,
	fault.NotFound:     http.StatusNotFound,
	fault.Conflict:     http.StatusConflict,
	fault.TooLarge:     http.StatusRequestEntityTooLarge,
}

// logFailure records why a request got a 503, under the request ID the caller was given.
func logFailure(r *http.Request, id string, e error) {
	level := slog.LevelError
	if errors.Is(r.Context().Err(), context.Canceled) {
		level = slog.LevelInfo // the caller hung up
	}
	slog.Log(r.Context(), level, "request failed", "requestId", id, "method", r.Method, "route", r.Pattern, "error", e.Error())
}

// decode reads the JSON body into v and refuses unknown fields. An empty body leaves v as it is.
// The error is fault.InvalidRequest, and also says what was wrong.
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		err = d.Decode(new(any)) // there must be nothing after it
	}
	switch err {
	case io.EOF:
		return nil
	case nil:
		return fault.InvalidRequest
	}
	return fmt.Errorf("%w: %w", fault.InvalidRequest, err)
}
