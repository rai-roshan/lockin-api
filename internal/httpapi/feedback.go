package httpapi

import (
	"net/http"
	"strings"
	"time"

	"lockin-api/internal/auth"
)

func registerFeedbackRoutes(m *http.ServeMux, s *auth.Service) {
	m.HandleFunc("POST /v1/focus-sessions/{sessionId}/feedback", wrap(func(r *http.Request) (any, error) {
		kind, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(kind, "Bearer") || token == "" {
			return nil, auth.Unauthorized
		}
		var body struct {
			Mood        string    `json:"mood"`
			SubmittedAt time.Time `json:"submittedAt"`
		}
		if decode(r, &body) != nil {
			return nil, auth.InvalidFeedback
		}
		feedback, inserted, err := s.SubmitFeedback(r.Context(), token, r.PathValue("sessionId"), body.Mood, body.SubmittedAt)
		if inserted && err == nil {
			return created{feedback}, nil
		}
		return feedback, err
	}))
}
