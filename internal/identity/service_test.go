package identity

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"lockin-api/internal/fault"
)

const day = 24 * time.Hour

type fakeSessions struct {
	Sessions
	found   Session
	err     error
	added   bool
	next    Session
	hash    []byte
	revoked string
}

func (f *fakeSessions) Find(context.Context, []byte) (Session, error) { return f.found, f.err }

func (f *fakeSessions) Succeed(_ context.Context, _, next Session, tokenHash []byte, _ time.Duration) (bool, error) {
	f.next, f.hash = next, tokenHash
	return f.added, f.err
}

func (f *fakeSessions) RevokeDevice(_ context.Context, _, installationID string) error {
	f.revoked = installationID
	return nil
}

func service(sessions Sessions) *Service {
	return New(nil, sessions, nil, nil, Config{Lifetime: 90 * day, RenewWindow: 10 * day})
}

func TestRenew(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		name              string
		signedIn, expires time.Duration // from now
		refused           bool          // the device got a successor a moment ago
		wantExpiry        time.Duration // from now; zero for no renewal
	}{
		{"not yet", -80 * day, 11 * day, false, 0},
		{"near expiry", -85 * day, 5 * day, false, 90 * day},
		{"recent successor", -85 * day, 5 * day, true, 0},
		{"up to a year after sign-in", -360 * day, 2 * day, false, 5 * day},
		{"a year is over", -363 * day, 2 * day, false, 0},
	} {
		store := &fakeSessions{added: !c.refused}
		renewal := service(store).Renew(context.Background(), Session{SignedInAt: now.Add(c.signedIn), ExpiresAt: now.Add(c.expires), InstallationID: "phone"})
		if (renewal != nil) != (c.wantExpiry != 0) {
			t.Errorf("%s: renewal = %v", c.name, renewal)
			continue
		}
		if renewal == nil {
			continue
		}
		if off := renewal.ExpiresAt.Sub(now.Add(c.wantExpiry)).Abs(); off > time.Minute {
			t.Errorf("%s: expires %s from the expected time", c.name, off)
		}
		if !bytes.Equal(store.hash, hash(renewal.Token)) || !store.next.SignedInAt.Equal(now.Add(c.signedIn)) || store.next.InstallationID != "phone" {
			t.Errorf("%s: stored %+v", c.name, store.next)
		}
	}
}

func TestUnknownTokens(t *testing.T) {
	ctx := context.Background()
	s := service(&fakeSessions{err: ErrNoSession})
	if _, err := s.Authenticate(ctx, "token"); err != fault.InvalidLogin {
		t.Errorf("Authenticate: %v", err)
	}
	if err := s.Logout(ctx, "token"); err != nil {
		t.Errorf("Logout: %v", err)
	}
	// An outage must not look like a signed-out user.
	down := errors.New("connection lost")
	s = service(&fakeSessions{err: down})
	if _, err := s.Authenticate(ctx, "token"); !errors.Is(err, down) {
		t.Errorf("Authenticate during an outage: %v", err)
	}
	if err := s.Logout(ctx, "token"); !errors.Is(err, down) {
		t.Errorf("Logout during an outage: %v", err)
	}
}
