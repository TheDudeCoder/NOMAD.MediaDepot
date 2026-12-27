// Package auth manages the single administrator, sessions and login throttling.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	// MaxPassword is bcrypt's limit in bytes. How strong a password is, is up to the user.
	MaxPassword = 72
	// DefaultCost is bcrypt's work factor. Only tests should use less.
	DefaultCost = 12
	// SessionLength is how long a sign-in lasts.
	SessionLength = 7 * 24 * time.Hour

	maxFailures   = 5
	failureWindow = 5 * time.Minute
	maxTracked    = 10_000
)

// Errors shown to users.
var (
	ErrWrongSecret  = errors.New("The setup secret is not correct.")                             //nolint:staticcheck // user-facing
	ErrWrongLogin   = errors.New("The user name or password is not correct.")                    //nolint:staticcheck // user-facing
	ErrThrottled    = errors.New("Too many failed attempts. Wait five minutes, then try again.") //nolint:staticcheck // user-facing
	ErrBadPassword  = errors.New("Enter a password of up to 72 characters.")                     //nolint:staticcheck // user-facing
	ErrBadUserName  = errors.New("Enter a user name of up to 50 characters.")                    //nolint:staticcheck // user-facing
	ErrAlreadySetUp = errors.New("Media Depot is already set up. Sign in instead.")              //nolint:staticcheck // user-facing
)

// Service is safe for concurrent use.
type Service struct {
	store  *store.Store
	secret string
	cost   int
	dummy  []byte

	mu       sync.Mutex
	isSetUp  bool
	failures map[netip.Addr]failure
}

type failure struct {
	count int
	until time.Time
}

// New returns the service. Without a secret, the first visitor creates the administrator.
func New(s *store.Store, secret string, cost int) (*Service, error) {
	a := &Service{store: s, secret: secret, cost: cost, failures: map[netip.Addr]failure{}}
	// Checked when the user name is wrong, so timing does not reveal which names exist.
	var err error
	a.dummy, err = bcrypt.GenerateFromPassword([]byte(rand.Text()), a.cost)
	return a, err
}

// NeedsSecret reports whether creating the administrator takes the setup secret.
func (a *Service) NeedsSecret() bool { return a.secret != "" }

// IsSetUp reports whether the administrator exists.
func (a *Service) IsSetUp(ctx context.Context) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.isSetUp {
		_, _, err := a.store.Admin(ctx)
		if errors.Is(err, store.ErrNoRecord) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		a.isSetUp = true
	}
	return true, nil
}

// SetUp creates the administrator and signs in, returning the session token.
func (a *Service) SetUp(ctx context.Context, ip netip.Addr, secret, username, password string) (string, error) {
	if a.throttled(ip) {
		return "", ErrThrottled
	}
	given, want := sha256.Sum256([]byte(strings.TrimSpace(secret))), sha256.Sum256([]byte(a.secret))
	if a.NeedsSecret() && subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
		a.recordFailure(ip)
		return "", ErrWrongSecret
	}
	username, hash, err := a.credentials(username, password)
	if err != nil {
		return "", err
	}
	created, err := a.store.CreateAdmin(ctx, username, hash)
	if err != nil {
		return "", err
	}
	if !created {
		return "", ErrAlreadySetUp
	}
	return a.newSession(ctx)
}

// Reset replaces the administrator's user name and password without asking for
// the old ones. Offer it only while the login is off.
func (a *Service) Reset(ctx context.Context, username, password string) error {
	username, hash, err := a.credentials(username, password)
	if err != nil {
		return err
	}
	return a.store.ReplaceAdmin(ctx, username, hash)
}

// credentials validates a new user name and password and returns what to store.
func (a *Service) credentials(username, password string) (name, hash string, err error) {
	name = strings.TrimSpace(username)
	if name == "" || len(name) > 50 {
		return "", "", ErrBadUserName
	}
	hash, err = a.hash(password)
	return name, hash, err
}

// Login checks the credentials and returns a new session token.
func (a *Service) Login(ctx context.Context, ip netip.Addr, username, password string) (string, error) {
	// Counted before the slow check, so that guesses sent all at once are limited too.
	if !a.recordFailure(ip) {
		return "", ErrThrottled
	}
	name, hash, err := a.store.Admin(ctx)
	if err != nil && !errors.Is(err, store.ErrNoRecord) {
		return "", err
	}
	known := err == nil && strings.EqualFold(name, strings.TrimSpace(username))
	stored := a.dummy
	if known {
		stored = []byte(hash)
	}
	if bcrypt.CompareHashAndPassword(stored, []byte(password)) != nil || !known {
		return "", ErrWrongLogin
	}
	a.mu.Lock()
	delete(a.failures, ip)
	a.mu.Unlock()
	return a.newSession(ctx)
}

// ChangePassword replaces the password, ends every session and starts a new one.
func (a *Service) ChangePassword(ctx context.Context, ip netip.Addr, current, replacement string) (string, error) {
	name, _, err := a.store.Admin(ctx)
	if err != nil {
		return "", err
	}
	hash, err := a.hash(replacement)
	if err != nil {
		return "", err
	}
	if _, err := a.Login(ctx, ip, name, current); err != nil {
		return "", err
	}
	if err := a.store.SetPassword(ctx, hash); err != nil {
		return "", err
	}
	return a.newSession(ctx)
}

// Valid reports whether token belongs to a current session.
func (a *Service) Valid(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}
	return a.store.HasSession(ctx, tokenHash(token))
}

// Logout ends a session.
func (a *Service) Logout(ctx context.Context, token string) error {
	return a.store.DeleteSession(ctx, tokenHash(token))
}

func (a *Service) newSession(ctx context.Context) (string, error) {
	token := rand.Text() + rand.Text()
	return token, a.store.AddSession(ctx, tokenHash(token), time.Now().Add(SessionLength))
}

// Only a hash is stored, so a leaked database does not leak sessions.
func tokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func (a *Service) hash(password string) (string, error) {
	if password == "" || len(password) > MaxPassword {
		return "", ErrBadPassword
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), a.cost)
	return string(hash), err
}

func (a *Service) throttled(ip netip.Addr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.failures[ip]
	return f.count >= maxFailures && time.Now().Before(f.until)
}

// recordFailure counts a failed attempt. It reports false if the address had too many already.
func (a *Service) recordFailure(ip netip.Addr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if len(a.failures) >= maxTracked {
		for k, f := range a.failures {
			if now.After(f.until) {
				delete(a.failures, k)
			}
		}
	}
	f := a.failures[ip]
	if now.After(f.until) {
		f.count = 0
	}
	if f.count >= maxFailures {
		return false
	}
	a.failures[ip] = failure{count: f.count + 1, until: now.Add(failureWindow)}
	return true
}
