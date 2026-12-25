// Package providertest answers provider requests from fixtures.
package providertest

import (
	"io"
	"net/http"
	"strings"
	"sync"
)

// Transport answers by the longest matching URL prefix and records requests.
type Transport struct {
	Answers map[string]string
	mu      sync.Mutex
	Seen    []*http.Request
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Seen = append(t.Seen, r)
	best, body, status := "", "", http.StatusNotFound
	for prefix, answer := range t.Answers {
		if strings.HasPrefix(r.URL.String(), prefix) && len(prefix) > len(best) {
			best, body, status = prefix, answer, http.StatusOK
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}
