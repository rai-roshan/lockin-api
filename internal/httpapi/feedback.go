package httpapi

import (
	"net/http"
	"time"

	"lockin-api/internal/auth"
)

func registerFeedbackRoutes(m *http.ServeMux, s *auth.Service) {
	m.HandleFunc("POST /v1/focus-sessions/{sessionId}/feedback", wrap(authed(s, func(r *http.Request, userID string) (any, error) {
		var body struct {
			Mood        string    `json:"mood"`
			SubmittedAt time.Time `json:"submittedAt"`
		}
		if decode(r, &body) != nil {
			return nil, auth.InvalidFeedback
		}
		feedback, inserted, err := s.SubmitFeedback(r.Context(), userID, r.PathValue("sessionId"), body.Mood, body.SubmittedAt)
		if inserted && err == nil {
			return created{feedback}, nil
		}
		return feedback, err
	})))
}
