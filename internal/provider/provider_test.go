package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRecognizeLicense(t *testing.T) {
	good := map[string]string{
		"http://creativecommons.org/publicdomain/mark/1.0/":        "Public domain (claimed)",
		"https://creativecommons.org/publicdomain/zero/1.0/":       "CC0 (claimed)",
		"http://creativecommons.org/licenses/publicdomain/":        "Public domain (claimed)",
		"https://www.creativecommons.org/licenses/by/4.0/deed.en":  "CC BY 4.0",
		"http://creativecommons.org/licenses/by-sa/3.0/us/":        "CC BY-SA 3.0",
		"https://creativecommons.org/licenses/by-sa/4.0/legalcode": "CC BY-SA 4.0",
	}
	for u, want := range good {
		if got := RecognizeLicense(u); got != want {
			t.Errorf("RecognizeLicense(%q) = %q, want %q", u, got, want)
		}
	}
	for _, u := range []string{
		"", "public domain", "https://creativecommons.org/licenses/by-nc/4.0/", "https://creativecommons.org/licenses/by-nd/4.0/",
		"https://creativecommons.org/licenses/by-nc-sa/3.0/", "https://creativecommons.org.evil.example/publicdomain/mark/1.0/",
		"https://evil.example/creativecommons.org/publicdomain/mark/1.0/", "https://creativecommons.org@evil.example/publicdomain/mark/1.0/",
		"https://user@creativecommons.org/publicdomain/mark/1.0/", "https://creativecommons.org:444/publicdomain/mark/1.0/",
		"https://creativecommons.org/publicdomain/mark/1.0/?x=1", "https://creativecommons.org/publicdomain/mark/1.0/extra",
		"https://creativecommons.org/licenses/by/9.9/", "ftp://creativecommons.org/publicdomain/mark/1.0/", "javascript:alert(1)",
	} {
		if got := RecognizeLicense(u); got != "" {
			t.Errorf("RecognizeLicense(%q) = %q, want refusal", u, got)
		}
	}
}

func TestAssessLicense(t *testing.T) {
	const pd, by = "http://creativecommons.org/publicdomain/mark/1.0/", "http://creativecommons.org/licenses/by/3.0/"
	for name, tc := range map[string]struct {
		urls, statements []string
		year             int
		eligible         bool
		caution          bool
	}{
		"missing":              {nil, nil, 1940, false, false},
		"public domain":        {[]string{pd}, nil, 1940, true, false},
		"recent public domain": {[]string{pd}, nil, 1995, true, true},
		"recent attribution":   {[]string{by}, nil, 2015, true, false},
		"two licenses":         {[]string{pd, by}, nil, 1940, false, false},
		"one unknown":          {[]string{pd, "https://example.com/mine"}, nil, 1940, false, false},
		"contradiction":        {[]string{pd}, []string{"© Studio. All Rights Reserved."}, 1940, false, false},
	} {
		r := AssessLicense(tc.urls, tc.statements, tc.year)
		if r.Eligible != tc.eligible || (r.Caution != "") != tc.caution {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"207.241.224.2": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false, "192.168.1.1": false, "172.17.0.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false, "::1": false, "fe80::1": false, "fd00::1": false,
		"::ffff:127.0.0.1": false, "::ffff:192.168.0.1": false, "2002:7f00:1::": false, "64:ff9b::7f00:1": false,
	} {
		if got := IsPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("IsPublic(%s) = %v", addr, got)
		}
	}
}

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	resp := f(r)
	resp.Request = r
	return resp, nil
}

func answer(status int, body string, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func testClient(f roundTrip) *Client {
	c := NewClient(f, time.Microsecond, 100, "archive.org")
	c.RetryBase = time.Millisecond
	return c
}

func TestClientBlocksUnapprovedAddresses(t *testing.T) {
	for _, target := range []string{
		"http://archive.org/x", "https://evil.example/x", "https://notarchive.org/", "https://archive.org.evil.example/",
		"https://archive.org:8443/", "https://user@archive.org/", "https://127.0.0.1/", "file:///etc/passwd",
	} {
		contacted := false
		// Tried directly, and as the target of a redirect.
		direct := testClient(func(*http.Request) *http.Response { contacted = true; return answer(200, "") })
		if _, err := direct.Open(t.Context(), target, nil); err == nil || contacted {
			t.Errorf("direct request to %s was not blocked", target)
		}
		via := testClient(func(r *http.Request) *http.Response {
			if r.URL.String() == "https://archive.org/start" {
				return answer(302, "", "Location", target)
			}
			t.Errorf("followed a redirect to %s", target)
			return answer(200, "")
		})
		if _, err := via.Open(t.Context(), "https://archive.org/start", nil); err == nil {
			t.Errorf("redirect to %s was not blocked", target)
		} else if _, ok := errors.AsType[*RefusedError](err); !ok {
			t.Errorf("redirect to %s: unexpected error %v", target, err)
		}
	}
}

func TestClientFollowsApprovedRedirect(t *testing.T) {
	c := testClient(func(r *http.Request) *http.Response {
		if r.URL.Host == "archive.org" {
			return answer(302, "", "Location", "https://ia800.us.archive.org/file")
		}
		if r.Header.Get("Range") != "bytes=5-" {
			t.Error("the Range header was lost in the redirect")
		}
		return answer(200, "ok")
	})
	resp, err := c.Open(t.Context(), "https://archive.org/x", http.Header{"Range": {"bytes=5-"}})
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
}

func TestClientStopsRedirectLoops(t *testing.T) {
	n := 0
	c := testClient(func(*http.Request) *http.Response {
		n++
		return answer(302, "", "Location", "https://archive.org/again")
	})
	if _, err := c.Open(t.Context(), "https://archive.org/x", nil); err == nil || n > maxRedirects+1 {
		t.Fatalf("err=%v after %d requests", err, n)
	}
}

func TestMetadataRetries(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []int
		calls    int
		ok       bool
	}{
		"recovers":           {[]int{503, 429, 200}, 3, true},
		"gives up":           {[]int{500, 500, 500, 200}, 3, false},
		"does not insist":    {[]int{403, 200}, 1, false},
		"not found is final": {[]int{404, 200}, 1, false},
	} {
		calls := 0
		c := testClient(func(*http.Request) *http.Response { calls++; return answer(tc.statuses[calls-1], "{}") })
		_, err := c.Metadata(t.Context(), "https://archive.org/x")
		if (err == nil) != tc.ok || calls != tc.calls {
			t.Errorf("%s: err=%v calls=%d", name, err, calls)
		}
	}
}

func TestMetadataIsBounded(t *testing.T) {
	c := testClient(func(*http.Request) *http.Response { return answer(200, strings.Repeat("x", maxMetadataBytes+1)) })
	if _, err := c.Metadata(t.Context(), "https://archive.org/x"); err == nil {
		t.Fatal("an oversized answer was accepted")
	}
}

func TestMetadataStopsWhenCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := testClient(func(*http.Request) *http.Response { cancel(); return answer(503, "", "Retry-After", "30") })
	start := time.Now()
	if _, err := c.Metadata(ctx, "https://archive.org/x"); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestBackoff(t *testing.T) {
	if d := Backoff(time.Second, 1, "7"); d != 7*time.Second {
		t.Errorf("Retry-After ignored: %v", d)
	}
	if d := Backoff(time.Second, 1, "99999"); d != maxRetryWait {
		t.Errorf("unbounded wait: %v", d)
	}
	if d := Backoff(time.Second, 3, ""); d < 4*time.Second || d > 6*time.Second+1 {
		t.Errorf("wrong exponential delay: %v", d)
	}
}

func TestStrings(t *testing.T) {
	for in, want := range map[string][]string{
		`"a"`: {"a"}, `["a", 2, null, true, {"x":1}, " "]`: {"a", "2", "true"}, `null`: nil, `3.5`: {"3.5"}, `{"a":1}`: nil,
	} {
		var s Strings
		if err := json.Unmarshal([]byte(in), &s); err != nil || !slices.Equal(s, want) {
			t.Errorf("%s: got %q, %v", in, s, err)
		}
	}
}

func TestTextHelpers(t *testing.T) {
	if got := PlainText("<b>Hi</b><br>there &amp; <script>x</script>", 100); got != "Hi\nthere & x" {
		t.Errorf("PlainText: %q", got)
	}
	if got := PlainText(strings.Repeat("é", 50), 10); len([]rune(got)) != 10 {
		t.Errorf("PlainText limit: %q", got)
	}
	if got := Terms(`film") OR (x:y* -noir don't`); !slices.Equal(got, []string{"film", "OR", "x", "y", "noir", "don't"}) {
		t.Errorf("Terms: %q", got)
	}
	if ParseYear("c1948.") != 0 || ParseYear("[1948]") != 1948 || ParseYear("none") != 0 {
		t.Error("ParseYear")
	}
	if !IsMusic([]string{"Jazz"}) || IsMusic([]string{"mystery", "musical chairs"}) {
		t.Error("IsMusic")
	}
}
