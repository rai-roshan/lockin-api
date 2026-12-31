package httpapi

import (
	"net/http"

	"lockin-api/internal/fault"
)

func (a api) signIn(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := take(r.Context(), a.limits.SignIn, clientIP(r)); err != nil {
		return nil, err
	}
	var body struct {
		Token          string `json:"googleIdToken"`
		InstallationID string `json:"installationId"`
	}
	if err := decode(r, &body); err != nil {
		return nil, err
	}
	return a.Identity.SignIn(r.Context(), body.Token, body.InstallationID)
}

// logout has no user limit, so a limited user can still sign out.
func (a api) logout(_ http.ResponseWriter, r *http.Request) (any, error) {
	token, ok := bearer(r)
	if !ok {
		return nil, fault.InvalidLogin
	}
	return nil, a.Identity.Logout(r.Context(), token)
}

func (a api) me(r *http.Request, userID string) (any, error) {
	return a.Identity.Me(r.Context(), userID)
}
