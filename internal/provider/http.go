package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/time/rate"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
)

const (
	maxRedirects     = 5
	maxMetadataBytes = 16 << 20
	metadataAttempts = 3
	maxRetryWait     = 30 * time.Second
	userAgent        = "MediaDepot/0.1 (self-hosted; +https://github.com/TheDudeCoder/NOMAD.MediaDepot)"
)

// RefusedError is a permanent refusal or invalid answer. Retrying will not help.
// Its message is suitable for users.
type RefusedError struct{ Message string }

func (e *RefusedError) Error() string { return e.Message }

// Refusedf builds a RefusedError.
func Refusedf(format string, args ...any) error {
	return &RefusedError{Message: fmt.Sprintf(format, args...)}
}

// StatusError is an answer that says the source has trouble. Trying again later can help.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("source answered %d", e.Code) }

// Client is a provider's only access to the internet. It enforces HTTPS, the
// provider's domains on every redirect hop, public destination addresses,
// bounded responses and the source's rate limit.
type Client struct {
	http      *http.Client
	domains   []string
	limiter   *rate.Limiter
	RetryBase time.Duration
}

// NewClient returns a client for the given domains and their subdomains.
// Metadata requests are limited to one per interval, after an initial burst.
func NewClient(transport http.RoundTripper, interval time.Duration, burst int, domains ...string) *Client {
	c := &Client{domains: domains, limiter: rate.NewLimiter(rate.Every(interval), burst), RetryBase: time.Second}
	c.http = &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return Refusedf("The source redirected too many times.")
			}
			return c.check(req.URL)
		},
	}
	return c
}

// NewTransport returns the shared connection pool. It connects to public
// addresses only, checked after name resolution so DNS tricks cannot bypass it.
func NewTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout: 15 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !IsPublic(ap.Addr()) {
				return Refusedf("Blocked a connection to a non-public address.")
			}
			return nil
		},
	}
	return &http.Transport{
		DialContext:            dialer.DialContext,
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    15 * time.Second,
		ResponseHeaderTimeout:  60 * time.Second,
		IdleConnTimeout:        90 * time.Second,
		MaxIdleConnsPerHost:    4,
		MaxConnsPerHost:        12,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

var nonPublic = func() []netip.Prefix {
	var list []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001::/23", "2001:db8::/32", "2002::/16", "64:ff9b::/96",
	} {
		list = append(list, netip.MustParsePrefix(s))
	}
	return list
}()

// IsPublic reports whether addr is an ordinary internet address.
func IsPublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

func (c *Client) check(u *url.URL) error {
	if u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") {
		host := strings.ToLower(u.Hostname())
		for _, d := range c.domains {
			if host == d || strings.HasSuffix(host, "."+d) {
				return nil
			}
		}
	}
	return Refusedf("Blocked a request to an unapproved address (%s).", u.Hostname())
}

// Open sends a GET request and returns the final response, whatever its status.
func (c *Client) Open(ctx context.Context, rawURL string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, Refusedf("The source gave an invalid address.")
	}
	if err := c.check(req.URL); err != nil {
		return nil, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if refused, ok := errors.AsType[*RefusedError](err); ok {
			return nil, refused
		}
		return nil, err
	}
	return resp, nil
}

// Metadata fetches a bounded document, retrying transient failures.
func (c *Client) Metadata(ctx context.Context, rawURL string) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		body, retryAfter, err := c.metadataOnce(ctx, rawURL)
		if err == nil {
			return body, nil
		}
		if _, refused := errors.AsType[*RefusedError](err); refused || errors.Is(err, ErrNotFound) || attempt == metadataAttempts || ctx.Err() != nil {
			return nil, err
		}
		slog.WarnContext(ctx, "A source did not answer, trying again", "event", event.SourceRetry, "attempt", attempt, "error", err)
		if err := Sleep(ctx, Backoff(c.RetryBase, attempt, retryAfter)); err != nil {
			return nil, err
		}
	}
}

func (c *Client) metadataOnce(ctx context.Context, rawURL string) (body []byte, retryAfter string, err error) {
	if err := c.limiter.Wait(ctx); err != nil {
		return nil, "", err
	}
	resp, err := c.Open(ctx, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", ErrNotFound
	case IsTransient(resp.StatusCode):
		return nil, resp.Header.Get("Retry-After"), &StatusError{resp.StatusCode}
	default:
		return nil, "", Refusedf("The source answered with error %d.", resp.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > maxMetadataBytes {
		return nil, "", Refusedf("The source sent an unexpectedly large answer.")
	}
	return body, "", nil
}

// IsTransient reports whether a status code is worth retrying.
func IsTransient(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

// Backoff returns the wait before the next attempt: what the source asked for,
// or an exponentially growing delay with jitter. It is always bounded.
func Backoff(base time.Duration, attempt int, retryAfter string) time.Duration {
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		return min(time.Duration(seconds)*time.Second, maxRetryWait)
	}
	if at, err := http.ParseTime(retryAfter); err == nil && time.Until(at) > 0 {
		return min(time.Until(at), maxRetryWait)
	}
	delay := base << (attempt - 1)
	return min(delay+rand.N(delay/2+1), maxRetryWait)
}

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
