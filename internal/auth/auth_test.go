package auth

import (
	"errors"
	"log/slog"
	"net/netip"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const secret, password = "a-long-enough-secret", "correct horse"

var here, elsewhere = netip.MustParseAddr("192.168.1.5"), netip.MustParseAddr("192.168.1.6")

func newService(t *testing.T, secret string) *Service {
	t.Helper()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a, err := New(t.Context(), s, secret, bcrypt.MinCost, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestSetup(t *testing.T) {
	a, ctx := newService(t, secret), t.Context()
	for _, tc := range []struct {
		secret, name, password string
		want                   error
	}{
		{"wrong", "me", password, ErrWrongSecret}, {"", "me", password, ErrWrongSecret},
		{secret, " ", password, ErrBadUserName}, {secret, "me", "short", ErrWeakPassword},
	} {
		if _, err := a.SetUp(ctx, here, tc.secret, tc.name, tc.password); !errors.Is(err, tc.want) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	token, err := a.SetUp(ctx, here, secret, "me", password)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Valid(ctx, token); !ok {
		t.Error("setup did not sign in")
	}
	if _, err := a.SetUp(ctx, here, secret, "thief", password); !errors.Is(err, ErrAlreadySetUp) {
		t.Errorf("set up twice: %v", err)
	}
}

func TestGeneratedSecret(t *testing.T) {
	a := newService(t, "")
	if len(a.secret) < 20 {
		t.Fatalf("weak generated secret %q", a.secret)
	}
	if _, err := a.SetUp(t.Context(), here, "", "me", password); !errors.Is(err, ErrWrongSecret) {
		t.Errorf("an empty secret was accepted: %v", err)
	}
}

func TestLoginAndSessions(t *testing.T) {
	a, ctx := newService(t, secret), t.Context()
	if _, err := a.SetUp(ctx, here, secret, "Me", password); err != nil {
		t.Fatal(err)
	}
	token, err := a.Login(ctx, here, "me", password)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "x", token + "x"} {
		if ok, _ := a.Valid(ctx, bad); ok {
			t.Errorf("token %q accepted", bad)
		}
	}
	if err := a.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Valid(ctx, token); ok {
		t.Error("still signed in after signing out")
	}
	old, _ := a.Login(ctx, here, "me", password)
	if _, err := a.ChangePassword(ctx, here, "wrong password", "another password"); !errors.Is(err, ErrWrongLogin) {
		t.Error(err)
	}
	fresh, err := a.ChangePassword(ctx, here, password, "another password")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Valid(ctx, old); ok {
		t.Error("an old session survived the password change")
	}
	if ok, _ := a.Valid(ctx, fresh); !ok {
		t.Error("signed out by the own password change")
	}
}

func TestThrottling(t *testing.T) {
	a, ctx := newService(t, secret), t.Context()
	if _, err := a.SetUp(ctx, here, secret, "me", password); err != nil {
		t.Fatal(err)
	}
	for range maxFailures {
		if _, err := a.Login(ctx, here, "me", "nope"); !errors.Is(err, ErrWrongLogin) {
			t.Fatal(err)
		}
	}
	if _, err := a.Login(ctx, here, "me", password); !errors.Is(err, ErrThrottled) {
		t.Errorf("not throttled: %v", err)
	}
	if _, err := a.Login(ctx, elsewhere, "me", password); err != nil {
		t.Errorf("another device was locked out: %v", err)
	}
}
