package auth

import (
	"errors"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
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
	a, err := New(s, secret, bcrypt.MinCost)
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
		{secret, " ", password, ErrBadUserName}, {secret, "me", "", ErrBadPassword}, {secret, "me", strings.Repeat("x", 73), ErrBadPassword},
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

func TestSetupWithoutSecret(t *testing.T) {
	a, ctx := newService(t, ""), t.Context()
	if _, err := a.SetUp(ctx, here, "", "me", password); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SetUp(ctx, elsewhere, "", "thief", password); !errors.Is(err, ErrAlreadySetUp) {
		t.Errorf("set up twice: %v", err)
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

func TestReset(t *testing.T) {
	a, ctx := newService(t, ""), t.Context()
	session, err := a.SetUp(ctx, here, "", "me", password)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Reset(ctx, "new", ""); !errors.Is(err, ErrBadPassword) {
		t.Error(err)
	}
	if err := a.Reset(ctx, " ", password); !errors.Is(err, ErrBadUserName) {
		t.Error(err)
	}
	if ok, _ := a.Valid(ctx, session); !ok {
		t.Error("a refused reset signed out")
	}
	if err := a.Reset(ctx, "new", "another password"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Valid(ctx, session); ok {
		t.Error("an old session survived")
	}
	if _, err := a.Login(ctx, here, "me", password); !errors.Is(err, ErrWrongLogin) {
		t.Error("the old password still works")
	}
	if _, err := a.Login(ctx, here, "new", "another password"); err != nil {
		t.Error(err)
	}
}

func TestShortPasswordIsAllowed(t *testing.T) {
	a := newService(t, "")
	if _, err := a.SetUp(t.Context(), here, "", "me", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Login(t.Context(), here, "me", "1"); err != nil {
		t.Error(err)
	}
}

func TestSimultaneousGuessesAreLimited(t *testing.T) {
	a := newService(t, secret)
	if _, err := a.SetUp(t.Context(), here, secret, "me", password); err != nil {
		t.Fatal(err)
	}
	var checked atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if _, err := a.Login(t.Context(), elsewhere, "me", "wrong password"); errors.Is(err, ErrWrongLogin) {
				checked.Add(1)
			}
		})
	}
	wg.Wait()
	if n := checked.Load(); n != maxFailures {
		t.Errorf("%d passwords were checked, want %d", n, maxFailures)
	}
}
