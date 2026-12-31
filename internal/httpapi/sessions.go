package httpapi

import (
	"errors"
	"net/http"
	"time"

	"lockin-api/internal/focus"
)

func (a api) sync(r *http.Request, userID string) (any, error) {
	var body focus.SyncRequest
	if err := decode(r, &body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, focus.SyncTooLarge
		}
		return nil, err
	}
	return a.Focus.Sync(r.Context(), userID, body)
}

func (a api) history(r *http.Request, userID string) (any, error) {
	q := r.URL.Query()
	return a.Focus.History(r.Context(), userID, q.Get("from"), q.Get("to"), q.Get("cursor"))
}

func (a api) stats(r *http.Request, userID string) (any, error) {
	q := r.URL.Query()
	return a.Focus.Stats(r.Context(), userID, q.Get("from"), q.Get("to"), q.Get("tz"))
}

func (a api) submitFeedback(r *http.Request, userID string) (any, error) {
	var body struct {
		Mood        string    `json:"mood"`
		SubmittedAt time.Time `json:"submittedAt"`
	}
	if decode(r, &body) != nil {
		return nil, focus.InvalidFeedback
	}
	feedback, added, err := a.Focus.SubmitFeedback(r.Context(), userID, r.PathValue("sessionId"), body.Mood, body.SubmittedAt)
	if added {
		return created{feedback}, err
	}
	return feedback, err
}
