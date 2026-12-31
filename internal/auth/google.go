package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const googleIssuer = "https://accounts.google.com"

// NewGoogleVerifier checks Google ID tokens issued for audience, using the public keys Google
// publishes at keysURL. ctx is only for the client that fetches them, so it must outlive requests.
func NewGoogleVerifier(ctx context.Context, keysURL, audience string) *oidc.IDTokenVerifier {
	client := oidc.ClientContext(ctx, &http.Client{Timeout: 5 * time.Second})
	keys := keySet{oidc.NewRemoteKeySet(client, keysURL)}
	return oidc.NewVerifier(googleIssuer, keys, &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}})
}

// keySet reports a failure to fetch keys through the context. The verifier flattens every error
// from a key set into text, which would make a Google outage look like a forged token.
type keySet struct{ oidc.KeySet }

type fetchFailure struct{}

func (k keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	payload, err := k.KeySet.VerifySignature(ctx, jwt)
	// RemoteKeySet wraps the cause only when fetching failed; a wrong signature wraps nothing.
	if cause := errors.Unwrap(err); cause != nil {
		if failure, ok := ctx.Value(fetchFailure{}).(*error); ok {
			*failure = cause
		}
	}
	return payload, err
}

// verifyGoogle returns BadIdentity for a token that isn't valid, and any other error when that
// couldn't be decided.
func verifyGoogle(ctx context.Context, verifier *oidc.IDTokenVerifier, idToken string) (*oidc.IDToken, error) {
	var failure error
	token, err := verifier.Verify(context.WithValue(ctx, fetchFailure{}, &failure), idToken)
	if failure != nil {
		return nil, fmt.Errorf("fetching Google's keys: %w", failure)
	}
	if err != nil || token.Subject == "" {
		return nil, BadIdentity
	}
	return token, nil
}
