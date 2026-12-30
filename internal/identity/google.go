package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

const googleIssuer = "https://accounts.google.com"

// Google verifies Google ID tokens.
type Google struct{ tokens *oidc.IDTokenVerifier }

// NewGoogle accepts tokens issued for audience, checked with the public keys Google publishes at
// keysURL. ctx is only for the client that fetches them, so it must outlive requests.
func NewGoogle(ctx context.Context, keysURL, audience string) Google {
	client := oidc.ClientContext(ctx, &http.Client{Timeout: 5 * time.Second})
	return NewGoogleWithKeys(oidc.NewRemoteKeySet(client, keysURL), audience)
}

// NewGoogleWithKeys accepts tokens issued for audience and signed with keys.
func NewGoogleWithKeys(keys oidc.KeySet, audience string) Google {
	return Google{oidc.NewVerifier(googleIssuer, keySet{keys}, &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}})}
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

func (g Google) Verify(ctx context.Context, idToken string) (External, error) {
	var failure error
	token, err := g.tokens.Verify(context.WithValue(ctx, fetchFailure{}, &failure), idToken)
	if failure != nil {
		return External{}, fmt.Errorf("fetching Google's keys: %w", failure)
	}
	if err != nil || token.Subject == "" {
		return External{}, BadToken
	}
	var claims struct {
		Name     *string
		Email    *string
		Verified bool `json:"email_verified"`
	}
	if token.Claims(&claims) != nil {
		return External{}, BadToken
	}
	if !claims.Verified {
		claims.Email = nil
	}
	return External{Issuer: googleIssuer, Subject: token.Subject, Name: claims.Name, Email: claims.Email}, nil
}
