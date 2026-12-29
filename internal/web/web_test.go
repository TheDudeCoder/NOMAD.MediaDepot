package web

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/auth"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/config"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/discovery"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/download"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	secret   = "a-long-enough-secret"
	password = "correct horse"
	content  = "synthetic media bytes"
)

type fake struct {
	info  provider.Info
	items []provider.Item
	err   error
	// last is the most recent search.
	last provider.Criteria
}

func (f *fake) Info() provider.Info { return f.info }
func (f *fake) Search(_ context.Context, c provider.Criteria) (provider.Page, error) {
	f.last = c
	return provider.Page{Items: f.items, Examined: len(f.items), Total: 60, HasMore: c.PageNumber == 1}, f.err
}
func (f *fake) Details(_ context.Context, id string) (provider.Item, error) {
	for _, item := range f.items {
		if item.ID == id {
			return item, f.err
		}
	}
	return provider.Item{}, provider.ErrNotFound
}
func (f *fake) Open(context.Context, provider.File, http.Header) (*http.Response, error) {
	return &http.Response{StatusCode: 200, ContentLength: int64(len(content)), Header: http.Header{"Content-Type": {"video/mp4"}}, Body: io.NopCloser(strings.NewReader(content))}, nil
}

func film(providerID, id string) provider.Item {
	return provider.Item{
		ProviderID: providerID, ID: id, Title: "Film <script>alert(1)</script> " + id, Kind: provider.Video, Year: 1950, SourceURL: "https://archive.org/details/" + id,
		Rights: provider.Rights{Eligible: true, Label: "CC BY 3.0", Reason: "ok", LicenseURL: "http://creativecommons.org/licenses/by/3.0/"},
		Files:  []provider.File{{ID: "a|b.mp4", Canonical: providerID + ":" + id, Group: "a", Title: "a", Ext: ".mp4", Size: int64(len(content))}},
	}
}

type site struct {
	t       *testing.T
	server  *httptest.Server
	browser *http.Client
	web     *Server
	one     *fake
	two     *fake
	dir     string
}

func newSite(t *testing.T) *site { return newSiteWith(t, secret, false) }

func newSiteWith(t *testing.T, secret string, noLogin bool) *site {
	t.Helper()
	t.Parallel()
	both := []provider.Kind{provider.Video, provider.Audio}
	blocked := film("one", "blocked")
	blocked.Rights = provider.Rights{Label: "Rights unknown", Reason: "no license"}
	duplicate := film("one", "twin")
	duplicate.BetterProvider = "two"
	s := &site{t: t, dir: t.TempDir(),
		one: &fake{info: provider.Info{ID: "one", Name: "One", Kinds: both, HasRatings: true, ImageHosts: []string{"https://img.example"}}, items: []provider.Item{film("one", "good"), blocked, duplicate}},
		two: &fake{info: provider.Info{ID: "two", Name: "Two", Kinds: both[1:]}, items: []provider.Item{film("two", "twin")}},
	}
	if err := os.WriteFile(filepath.Join(s.dir, media.MarkerFile), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := auth.New(db, secret, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	drive := media.NewDrive(s.dir, "d")
	drive.FreeSpace = func(string) (int64, error) { return 1 << 40, nil }
	providers := []provider.Provider{s.one, s.two}
	s.web = &Server{
		Config: config.Config{MediaDir: s.dir, NoLogin: noLogin, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}, Version: "test", Store: db, Drive: drive, Auth: accounts,
		Discovery: discovery.New(providers), Downloads: download.NewManager(db, drive, providers, log), AllProviders: []provider.Info{s.one.info, s.two.info}, Log: log,
	}
	handler, err := s.web.Handler()
	if err != nil {
		t.Fatal(err)
	}
	s.server = httptest.NewServer(handler)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.web.Downloads.Run(ctx); close(done) }()
	t.Cleanup(func() { s.server.Close(); cancel(); <-done; db.Close() })
	jar, _ := cookiejar.New(nil)
	s.browser = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return s
}

// do sends a request as the browser would, with form as the body of a POST.
func (s *site) do(method, target string, form url.Values, header ...string) (*http.Response, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.server.URL+target, strings.NewReader(form.Encode()))
	if err != nil {
		s.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := s.browser.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp, string(body)
}

func (s *site) get(target string) string {
	s.t.Helper()
	resp, body := s.do("GET", target, nil)
	if resp.StatusCode != 200 {
		s.t.Fatalf("GET %s: %d %s", target, resp.StatusCode, body)
	}
	return body
}

func (s *site) signIn() {
	s.t.Helper()
	resp, body := s.do("POST", "/setup", url.Values{"secret": {secret}, "username": {"me"}, "password": {password}, "confirm": {password}})
	if resp.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("setup: %d %s", resp.StatusCode, body)
	}
}

func contains(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}

func lacks(t *testing.T, body string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(body, u) {
			t.Errorf("unexpected %q in:\n%s", u, body)
		}
	}
}

func TestEverythingNeedsLogin(t *testing.T) {
	s := newSite(t)
	paths := []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/search?q=x"}, {"GET", "/search/one?q=x"}, {"POST", "/review"}, {"GET", "/downloads"}, {"GET", "/downloads/list"}, {"POST", "/downloads"},
		{"POST", "/downloads/pause-all"}, {"POST", "/downloads/title/cancel"}, {"GET", "/history"}, {"POST", "/downloads/resume-all"}, {"POST", "/downloads/clear"}, {"POST", "/downloads/x/cancel"}, {"GET", "/library"}, {"GET", "/library/file?path=x"}, {"GET", "/library/zip?path=x"}, {"POST", "/library/remove"}, {"GET", "/settings"}, {"POST", "/settings"}, {"POST", "/settings/folder"},
		{"POST", "/settings/password"}, {"POST", "/logout"}, {"GET", "/unknown"},
	}
	for _, want := range []string{"/setup", "/login"} {
		for _, p := range paths {
			resp, _ := s.do(p.method, p.path, nil)
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
				t.Errorf("%s %s: %d to %q, want %s", p.method, p.path, resp.StatusCode, resp.Header.Get("Location"), want)
			}
		}
		s.signIn2nd(want)
	}
	if resp, _ := s.do("GET", "/downloads/list", nil, "HX-Request", "true"); resp.Header.Get("HX-Redirect") != "/login" {
		t.Error("an expired page does not lead to the login")
	}
}

// signIn2nd completes setup with another browser, so this one stays anonymous.
func (s *site) signIn2nd(stage string) {
	if stage != "/setup" {
		return
	}
	mine := s.browser.Jar
	s.browser.Jar, _ = cookiejar.New(nil)
	s.signIn()
	s.browser.Jar = mine
}

func TestSetupAndLogin(t *testing.T) {
	s := newSite(t)
	form := url.Values{"secret": {"wrong"}, "username": {"thief"}, "password": {password}, "confirm": {password}}
	if resp, body := s.do("POST", "/setup", form); resp.StatusCode != 422 || !strings.Contains(body, "secret is not correct") {
		t.Errorf("setup with a wrong secret: %d", resp.StatusCode)
	}
	form = url.Values{"secret": {secret}, "username": {"me"}, "password": {password}, "confirm": {"other"}}
	if resp, body := s.do("POST", "/setup", form); resp.StatusCode != 422 || !strings.Contains(body, "not the same") {
		t.Errorf("mismatched passwords: %d", resp.StatusCode)
	}
	s.signIn()
	contains(t, s.get("/"), "Discover", "One", "Two")
	if resp, _ := s.do("POST", "/logout", nil); resp.Header.Get("Location") != "/login" {
		t.Error("logout")
	}
	if resp, _ := s.do("GET", "/", nil); resp.StatusCode != http.StatusSeeOther {
		t.Error("still signed in")
	}
	if resp, _ := s.do("POST", "/login", url.Values{"username": {"me"}, "password": {"nope"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Error("wrong password accepted")
	}
	resp, _ := s.do("POST", "/login", url.Values{"username": {"me"}, "password": {password}})
	cookie := resp.Header.Get("Set-Cookie")
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Strict") || strings.Contains(cookie, "Secure") {
		t.Errorf("login: %d, cookie %s", resp.StatusCode, cookie)
	}
}

func TestSetupAsksForASecretOnlyIfThereIsOne(t *testing.T) {
	contains(t, newSiteWith(t, secret, false).get("/setup"), `name="secret"`)
}

func TestSetupWithoutSecret(t *testing.T) {
	s := newSiteWith(t, "", false)
	lacks(t, s.get("/setup"), "ecret")
	resp, _ := s.do("POST", "/setup", url.Values{"username": {"me"}, "password": {password}, "confirm": {password}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatal(resp.StatusCode)
	}
	contains(t, s.get("/settings"), "Sign out", "Current password")
	account := url.Values{"username": {"thief"}, "password": {"another password"}, "confirm": {"another password"}}
	if resp, _ := s.do("POST", "/settings/account", account); resp.StatusCode < 400 {
		t.Error("reset the account while the login is on")
	}
	if _, err := s.web.Auth.Login(t.Context(), netip.MustParseAddr("192.168.1.9"), "me", password); err != nil {
		t.Error(err)
	}
}

func TestNoLogin(t *testing.T) {
	s := newSiteWith(t, "", true)
	contains(t, s.get("/"), "Discover")
	page := s.get("/settings")
	contains(t, page, "Everyone on your network")
	lacks(t, page, "Sign out", "Current password")
	for _, path := range []string{"/setup", "/login"} {
		if resp, _ := s.do("GET", path, nil); resp.Header.Get("Location") != "/" {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	if resp, _ := s.do("POST", "/setup", url.Values{"username": {"me"}, "password": {password}, "confirm": {password}}); resp.StatusCode < 400 {
		t.Error("an account was created")
	}
	if resp, _ := s.do("POST", "/downloads/clear", url.Values{}, "Origin", "http://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Error("a cross-site request was accepted")
	}

	account := url.Values{"username": {"me"}, "password": {password}, "confirm": {"different one"}}
	if resp, body := s.do("POST", "/settings/account", account); resp.StatusCode != 422 || !strings.Contains(body, "not the same") {
		t.Errorf("mismatched passwords: %d", resp.StatusCode)
	}
	account.Set("confirm", password)
	if resp, _ := s.do("POST", "/settings/account", account); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("reset: %d", resp.StatusCode)
	}
	if _, err := s.web.Auth.Login(t.Context(), netip.MustParseAddr("192.168.1.9"), "me", password); err != nil {
		t.Errorf("the new password does not work: %v", err)
	}

	handler, err := s.web.Handler()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, remote string
		status       int
	}{
		{"192.168.1.5:8600", "192.168.1.9:1", 200}, {"[fd00::1]:8600", "192.168.1.9:1", 200}, {"localhost:8600", "192.168.1.9:1", 200},
		{"nomad", "192.168.1.9:1", 200}, {"NOMAD.local:8600", "192.168.1.9:1", 200},
		{"evil.example:8600", "192.168.1.9:1", 403}, {"local.evil.example", "192.168.1.9:1", 403}, {"evil.example.", "192.168.1.9:1", 403}, {"", "192.168.1.9:1", 403},
		{"media.example", "10.0.0.2:1", 200}, // through the trusted proxy
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host, r.RemoteAddr = tc.host, tc.remote
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("host %q from %s: %d, want %d", tc.host, tc.remote, w.Code, tc.status)
		}
	}
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	s := newSite(t)
	s.signIn()
	for _, header := range [][]string{{"Origin", "http://evil.example"}, {"Sec-Fetch-Site", "cross-site"}, {"Origin", "null"}} {
		if resp, _ := s.do("POST", "/downloads/clear", url.Values{}, header...); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%v: %d", header, resp.StatusCode)
		}
	}
	if resp, _ := s.do("POST", "/downloads/clear", url.Values{}, "Origin", s.server.URL); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("own origin: %d", resp.StatusCode)
	}
}

func TestSecurityHeaders(t *testing.T) {
	s := newSite(t)
	resp, _ := s.do("GET", "/setup", nil)
	policy := resp.Header.Get("Content-Security-Policy")
	contains(t, policy, "default-src 'none'", "script-src 'self'", "img-src 'self' https://img.example", "frame-ancestors 'none'")
	lacks(t, policy, "unsafe")
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("nosniff missing")
	}
}

func TestPagesAreSelfContained(t *testing.T) {
	s := newSite(t)
	s.signIn()
	for _, page := range []string{"/", "/downloads", "/history", "/library", "/settings"} {
		lacks(t, s.get(page), `src="http`, `rel="stylesheet" href="http`, "<script>", " style=", " onclick=")
	}
	for _, asset := range []string{"/static/app.css", "/static/app.js", "/static/theme.js", "/static/htmx.min.js", "/static/icon.svg"} {
		s.get(asset)
	}
	// Without this, results land in the target of the form around them.
	contains(t, s.get("/"), `"disableInheritance":true`)
}

func TestFingerprint(t *testing.T) {
	of := func(css string) string {
		sum, err := fingerprint(fstest.MapFS{"a.css": {Data: []byte(css)}, "b.js": {Data: []byte("x")}})
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	if of("one") == of("two") || of("one") != of("one") {
		t.Error("does not follow the content")
	}
	s := newSite(t)
	page := s.get("/setup")
	for _, name := range []string{"app.css", "app.js", "theme.js", "htmx.min.js"} {
		contains(t, page, "/static/"+name+"?v="+s.web.assets)
	}
}

func TestFooter(t *testing.T) {
	contains(t, newSite(t).get("/setup"), "version test", "Night Ops", "Day Ops")
}

func TestSearch(t *testing.T) {
	s := newSite(t)
	s.signIn()
	const query = "provider=one&provider=two&q=noir&kind="
	contains(t, s.get("/search?"+query), "/search/one?", "/search/two?")
	video := s.get("/search?" + query + "video")
	contains(t, video, "/search/one?")
	lacks(t, video, "/search/two?") // audio only

	body := s.get("/search/one?" + query)
	contains(t, body, `value="one|good"`, "&lt;script&gt;alert(1)", "Rights unknown", "Show more from One", "1 shown under LibriVox instead", "page=2")
	lacks(t, body, "<script>", `value="one|blocked"`, `value="one|twin"`)
	contains(t, s.get("/search/one?provider=one&q=noir"), `value="one|twin"`) // the better provider was not searched

	last := s.get("/search/one?page=2&" + query)
	lacks(t, last, "Show more", "<section")

	for _, bad := range []string{"q=", "q=x&from=abc", "q=x&from=1990&to=1950", "q=x&rating=9", "q=x&rating=NaN", "q=" + strings.Repeat("x", 300), "q=%22%28%29"} {
		contains(t, s.get("/search?provider=one&"+bad), `role="alert"`)
	}
	contains(t, s.get("/search/nope?q=x"), "not available")

	contains(t, s.get("/search/one?provider=one&title=+Impact+"), `value="one|good"`, "provider=one&amp;title=")
	if s.one.last.Title != "Impact" || s.one.last.Keywords != "" {
		t.Errorf("title search: %+v", s.one.last)
	}
}

func TestRatingFilterIsHonest(t *testing.T) {
	s := newSite(t)
	s.signIn()
	s.two.last = provider.Criteria{}
	contains(t, s.get("/search/two?q=x&provider=two&rating=4"), "Not searched")
	if s.two.last.Keywords != "" {
		t.Error("searched a source that cannot satisfy the filter")
	}
	contains(t, s.get("/search/two?q=x&provider=two&rating=4&unrated=on"), "do not apply", "two|twin")
	contains(t, s.get("/search/one?q=x&rating=4"), "one|good")
	if s.one.last.MinRating != 4 {
		t.Errorf("%+v", s.one.last)
	}
}

func TestOneFailingSourceDoesNotHideOthers(t *testing.T) {
	s := newSite(t)
	s.signIn()
	s.one.err = &url.Error{Op: "Get", URL: "https://secret.example/token", Err: errors.New("dial tcp: no such host")}
	body := s.get("/search/one?q=x&provider=one")
	contains(t, body, "could not be reached", "Try again")
	lacks(t, body, "secret.example")
	contains(t, s.get("/search/two?q=x&provider=two"), "two|twin")
}

func TestSearchSelectDownload(t *testing.T) {
	s := newSite(t)
	s.signIn()
	_, body := s.do("POST", "/review", url.Values{"pick": {"one|good", "one|blocked", "one|missing"}})
	contains(t, body, `value="one|good|a|b.mp4"`, "checked", "Rights unknown: no license", "Not found at the source", "not a legal guarantee")
	lacks(t, body, `value="one|blocked|`)

	choice := url.Values{"file": {"one|good|a|b.mp4"}}
	_, body = s.do("POST", "/downloads", choice, "HX-Request", "true")
	contains(t, body, "Confirm")
	choice.Set("confirm", "on")
	resp, _ := s.do("POST", "/downloads", choice, "HX-Request", "true")
	if got := resp.Header.Get("HX-Redirect"); got != "/downloads?added=1&skipped=0" {
		t.Fatalf("redirect %q", got)
	}
	contains(t, s.get("/downloads?added=1&skipped=0"), "1 added to the queue")

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(s.get("/history"), "Completed") {
		if time.Now().After(deadline) {
			t.Fatal(s.get("/downloads/list"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	folder := filepath.Join(s.dir, "Movies", "Film script alert(1) script good (1950) [good]")
	got, err := os.ReadFile(filepath.Join(folder, "Film script alert(1) script good (1950).mp4"))
	if err != nil || string(got) != content {
		t.Fatalf("%q, %v", got, err)
	}
	for _, name := range []string{"movie.nfo", "source.json", "attribution.txt"} {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			t.Error(err)
		}
	}

	// The history needs no internet, and clearing it keeps the media.
	s.one.err, s.two.err = errors.New("offline"), errors.New("offline")
	contains(t, s.get("/history"), "Film &lt;script&gt;", "Completed")
	contains(t, s.get("/downloads"), "Nothing is downloading")
	if resp, _ := s.do("POST", "/downloads/clear", url.Values{}, "HX-Request", "true"); resp.Header.Get("HX-Redirect") != "/history" {
		t.Error(resp.Header)
	}
	contains(t, s.get("/history"), "Nothing here yet")
	if _, err := os.Stat(folder); err != nil {
		t.Error("clearing the list deleted media")
	}
}

func TestEnqueueRefusals(t *testing.T) {
	s := newSite(t)
	s.signIn()
	for _, file := range []string{"one|blocked|a|b.mp4", "one|good|other.mp4", "nope|good|x", "one|missing|x", "garbage"} {
		resp, body := s.do("POST", "/downloads", url.Values{"confirm": {"on"}, "file": {file}}, "HX-Request", "true")
		if resp.Header.Get("HX-Redirect") != "" || !strings.Contains(body, `role="alert"`) {
			t.Errorf("%s was queued: %s", file, body)
		}
	}
	if err := s.web.Store.SaveSettings(t.Context(), func() store.Settings { d := store.DefaultSettings(); d.DisabledProviders = []string{"one"}; return d }()); err != nil {
		t.Fatal(err)
	}
	_, body := s.do("POST", "/downloads", url.Values{"confirm": {"on"}, "file": {"one|good|a|b.mp4"}}, "HX-Request", "true")
	contains(t, body, "turned off in Settings")
	lacks(t, s.get("/"), `value="one"`)
}

func TestSettings(t *testing.T) {
	s := newSite(t)
	s.signIn()
	form := url.Values{"maxFiles": {"5"}, "maxBatch": {"6"}, "maxFile": {"7"}, "minFree": {"8"}, "concurrent": {"4"}, "results": {"30"}, "video": {".webm"}, "audio": {".exe"}, "provider": {"two"}}
	if resp, _ := s.do("POST", "/settings", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatal(resp.StatusCode)
	}
	got, _ := s.web.Store.Settings(t.Context())
	if got.MaxFilesPerBatch != 5 || got.ConcurrentDownloads != 4 || got.VideoFormat != ".webm" || got.AudioFormat != ".mp3" || len(got.DisabledProviders) != 1 {
		t.Errorf("%+v", got)
	}
	form.Set("concurrent", "50")
	if resp, body := s.do("POST", "/settings", form); resp.StatusCode != 422 || !strings.Contains(body, "between 1 and 4") {
		t.Error("the hard cap was not enforced")
	}
	resp, _ := s.do("POST", "/settings/password", url.Values{"current": {password}, "password": {"another password"}, "confirm": {"another password"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Error(resp.StatusCode)
	}
	contains(t, s.get("/settings?saved=password"), "Password changed")
}

func TestChooseFolder(t *testing.T) {
	s := newSite(t)
	marker := filepath.Join(s.dir, media.MarkerFile)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	s.web.Drive.SetID("")
	form := url.Values{"secret": {secret}, "username": {"me"}, "password": {password}, "confirm": {password}}
	if resp, _ := s.do("POST", "/setup", form); resp.Header.Get("Location") != "/settings" {
		t.Error("setup does not lead to choosing the folder")
	}
	contains(t, s.get("/"), "not been chosen", "Open Settings")
	contains(t, s.get("/settings"), "Use this folder", "free</strong>")
	if resp, body := s.do("POST", "/settings/folder", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	s.get("/health/ready")
	page := s.get("/settings?saved=folder")
	contains(t, page, "now uses this folder", "Ready")
	lacks(t, page, "Use this folder")
	lacks(t, s.get("/"), "Open Settings")
	settings, _ := s.web.Store.Settings(t.Context())
	if content, _ := os.ReadFile(marker); settings.DestinationID == "" || strings.TrimSpace(string(content)) != settings.DestinationID {
		t.Errorf("marker %q, saved %q", content, settings.DestinationID)
	}

	// Another drive, or none: switching takes a confirmation.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	contains(t, s.get("/settings"), "not the folder you chose before", "disconnected")
	if resp, _ := s.do("POST", "/settings/folder", nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Error("switched without a confirmation")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("marked a folder without a confirmation")
	}
	if resp, _ := s.do("POST", "/settings/folder", url.Values{"confirm": {"on"}}); resp.StatusCode != http.StatusSeeOther {
		t.Error("could not switch")
	}

	s.web.Config.DestinationID = "fixed"
	s.web.Drive.SetID("fixed")
	lacks(t, s.get("/settings"), "Use this folder")
	if resp, _ := s.do("POST", "/settings/folder", url.Values{"confirm": {"on"}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Error("overrode MEDIA_DEPOT_DESTINATION_ID")
	}
}

func TestHealth(t *testing.T) {
	s := newSite(t)
	s.get("/health/live")
	s.get("/health/ready")
	if err := os.Remove(filepath.Join(s.dir, media.MarkerFile)); err != nil {
		t.Fatal(err)
	}
	s.get("/health/live") // a missing drive must not restart the container
	resp, body := s.do("GET", "/health/ready", nil)
	if resp.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, s.dir) {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
	s.signIn()
	contains(t, s.get("/settings"), "Not ready", "disconnected")
	contains(t, s.get("/downloads"), "disconnected")
}

func TestClientAddress(t *testing.T) {
	s := newSite(t)
	for _, tc := range []struct {
		remote, forwarded, proto, ip string
		secure                       bool
	}{
		{"192.168.1.9:1", "1.1.1.1", "https", "192.168.1.9", false}, // not a trusted proxy
		{"10.0.0.2:1", "6.6.6.6, 192.168.1.7", "https", "192.168.1.7", true},
		{"10.0.0.2:1", "192.168.1.7, 10.0.0.3", "http", "192.168.1.7", false},
		{"10.0.0.2:1", "junk", "", "10.0.0.2", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		if ip, secure := s.web.client(r); ip.String() != tc.ip || secure != tc.secure {
			t.Errorf("%+v: got %s, %v", tc, ip, secure)
		}
	}
}

func TestLargeBodiesAreRefused(t *testing.T) {
	s := newSite(t)
	resp, err := http.Post(s.server.URL+"/login", "application/x-www-form-urlencoded", bytes.NewReader(make([]byte, 2*maxBody)))
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Error(resp.StatusCode)
		}
	}
}

// save puts a finished download with the given contents on the drive.
func (s *site) save(rel, content string) {
	s.t.Helper()
	file := filepath.Join(s.dir, filepath.FromSlash(rel))
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(content), 0o644)); err != nil {
		s.t.Fatal(err)
	}
	item := provider.Item{ProviderID: "one", ID: "x", Kind: provider.Audio, Title: "<b>Tales</b>", Creator: "Ann", Narrator: "Ben", Year: 1951, Description: "Scary <i>stories</i>", Subjects: []string{"Radio", "Drama"}}
	if strings.HasPrefix(rel, "Movies/") {
		item.Kind, item.Director = provider.Video, "Ida"
	}
	if err := s.web.Drive.WriteSidecars(item, provider.File{ID: rel, Title: rel}, rel); err != nil {
		s.t.Fatal(err)
	}
}

func TestLibrary(t *testing.T) {
	s := newSite(t)
	s.signIn()
	contains(t, s.get("/library"), "Nothing here yet")
	const first, second = "Audio/Tales [x]/01 - A & B #1.mp3", "Audio/Tales [x]/02 - Next.mp3"
	s.save(first, "0123456789")
	s.save(second, "abc")
	if ok, err := s.web.Store.AddJob(t.Context(), store.Job{ID: "j", Canonical: "c", RelPath: first, State: store.Completed}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.web.Store.Move(t.Context(), "j", store.Completed, store.Queued); !ok || err != nil {
		t.Fatal(ok, err)
	}
	page := s.get("/library")
	contains(t, page, "&lt;b&gt;Tales", "2 files", "Delete all 2 files", "/library/zip?path=Audio%2fTales%20%5bx%5d\"", "path=Audio%2fTales%20%5bx%5d%2f01%20-%20A%20%26%20B%20%231.mp3")
	contains(t, page, "<h2>Audio</h2>", "How to watch and listen", "Save a copy to this device", `aria-label="Delete 02 - Next"`)
	contains(t, page, "Scary &lt;i&gt;stories", "<dd>1951</dd>", "<dd>Ben</dd>", "<dd>Radio, Drama</dd>", "Audio</span>")
	lacks(t, page, "<h2>Movies</h2>", "Other sources", "Movie</span>", "Director")
	s.save("Movies/Film (1951) [y]/Film (1951).mp4", "abc")
	contains(t, s.get("/library?q=film"), "Movie</span>", "<dd>Ida</dd>")
	contains(t, s.get("/library?q=NEXT"), "Tales")
	contains(t, s.get("/library?q=nothing"), "0 files match")
	contains(t, s.get("/library?page=99"), "Tales")
	contains(t, s.get("/history"), `href="/library?q=01%20-%20A%20%26%20B%20%231"`)

	target := "/library/file?path=" + url.QueryEscape(first)
	resp, body := s.do("GET", target, nil, "Range", "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get("Content-Type") != "audio/mpeg" || resp.Header.Get("Content-Disposition") != "" {
		t.Errorf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	contains(t, resp.Header.Get("Content-Security-Policy"), "media-src 'self'")
	if resp, _ := s.do("GET", target+"&download=1", nil); !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Error(resp.Header)
	}
	resp, body = s.do("GET", "/library/zip?path="+url.QueryEscape("Audio/Tales [x]"), nil)
	z, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil || len(z.File) != 2 || z.File[0].Name != "01 - A & B #1.mp3" || resp.Header.Get("Content-Disposition") != "attachment; filename=Tales.zip" {
		t.Fatal(err, resp.Header)
	}
	if content, err := fs.ReadFile(z, "02 - Next.mp3"); err != nil || string(content) != "abc" {
		t.Error(string(content), err)
	}
	for _, bad := range []string{"", media.MarkerFile, "Audio", "Audio/Nope", first, "../x"} {
		if resp, _ := s.do("GET", "/library/zip?path="+url.QueryEscape(bad), nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("zip of %q: %d", bad, resp.StatusCode)
		}
	}
	for _, bad := range []string{"", media.MarkerFile, "Audio/Tales [x]/source.json", "../x"} {
		if resp, _ := s.do("GET", "/library/file?path="+url.QueryEscape(bad), nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%q: %d", bad, resp.StatusCode)
		}
	}

	if resp, _ := s.do("POST", "/library/remove", url.Values{"path": {first}}, "Origin", "http://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Error("another website can delete files")
	}
	if resp, _ := s.do("POST", "/library/remove", url.Values{"path": {first}}, "HX-Request", "true"); resp.Header.Get("HX-Redirect") != "/library?removed=1" {
		t.Error(resp.StatusCode, resp.Header)
	}
	page = s.get("/library?removed=1")
	contains(t, page, "Deleted.", "02 - Next")
	lacks(t, page, "A &amp; B", "Delete all")
	lacks(t, s.get("/history"), "/library?q=")
	if resp, _ := s.do("GET", target, nil); resp.StatusCode != http.StatusNotFound {
		t.Error("a deleted file still plays")
	}
}

func TestLibrarySearch(t *testing.T) {
	title := func() media.Title {
		return media.Title{Name: "Radio", Creator: "CBS", Files: []media.SavedFile{{Name: "Death in the Stars"}, {Name: "The Follower"}, {Name: "Flowers of Death"}}}
	}
	for query, want := range map[string]int{"": 3, "radio": 3, "cbs": 3, "DEATH": 2, "follower": 1, "nothing": 0} {
		if got := matching(title(), query); len(got) != want {
			t.Errorf("%q found %v, want %d files", query, got, want)
		}
	}
	s := newSite(t)
	found := title()
	found.Files = matching(found, "death")
	page := func(files []media.SavedFile, query string) string {
		found.Files = files
		var out strings.Builder
		data := libraryData{Query: query, Total: 1, Files: len(files), CanRemove: true, Sections: []librarySection{{"Source", []libraryTitle{{found, 3}}}}}
		if err := s.web.pages["library"].ExecuteTemplate(&out, "content", data); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	filtered := page(found.Files, "death")
	contains(t, filtered, "2 files match", "2 of 3 files", "<details open>", "Flowers of Death", "Show all")
	lacks(t, filtered, "Follower", "Delete all", "Save all") // they would include files that are not shown
	contains(t, page(title().Files, ""), "<details>", "Delete all 3 files")
}

func TestBrokenZipIsNotFinished(t *testing.T) {
	s := newSite(t)
	h := s.web.recoverPanics(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "start")
		panic(http.ErrAbortHandler)
	}))
	server := httptest.NewServer(h)
	defer server.Close()
	resp, err := http.Get(server.URL)
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil {
		t.Error("a broken download looks complete")
	}
}

func TestLibraryFilterAndSort(t *testing.T) {
	s := newSite(t)
	s.signIn()
	s.save("Audio/Tales [x]/01.mp3", "abc")
	contains(t, s.get("/library?kind=video"), "0 titles", `<option value="video" selected>`, "Show all")
	s.save("Movies/Film (1951) [y]/Film (1951).mp4", "abc")
	films := s.get("/library?kind=video&sort=genre")
	contains(t, films, "1 title,", "Movie</span>", "<h2>Drama</h2>", `<option value="genre" selected>`, "/library?sort=genre")
	lacks(t, films, "Audio</span>")
	contains(t, s.get("/library?sort=creator"), "2 titles", "<h2>Ann</h2>")
	contains(t, s.get("/library?sort=year"), "<h2>1950s</h2>")
	for _, sort := range []string{"added", "name", "nonsense&kind=nonsense"} {
		contains(t, s.get("/library?sort="+sort), "<h2>Movies</h2>", "<h2>Audio</h2>", "2 titles")
	}
	contains(t, s.get("/library?sort=source"), "<h2>One</h2>")

	old := media.Title{Year: 1931, Creator: "bea", Subjects: []string{"Bela Lugosi", "Drama", "classic horror"}, Added: time.Unix(1000, 0)}
	recent := media.Title{Year: 1948, Creator: "Cy", Subjects: []string{"warsaw", "Sci-Fi"}, Added: time.Unix(2000, 0)}
	for sort, want := range map[string][3]string{
		"genre": {"Horror", "Science fiction", "Genre not known"}, "creator": {"bea", "Cy", "Creator not known"}, "year": {"1930s", "1940s", "Year not known"},
	} {
		if got := [3]string{s.web.heading(sort, old).Name, s.web.heading(sort, recent).Name, s.web.heading(sort, media.Title{}).Name}; got != want {
			t.Errorf("%s: %q, want %q", sort, got, want)
		}
	}
}

func TestLibraryWithoutLogin(t *testing.T) {
	s := newSiteWith(t, "", true)
	const rel = "Audio/Tales [x]/01.mp3"
	s.save(rel, "abc")
	page := s.get("/library")
	contains(t, page, "Play")
	lacks(t, page, "Delete")
	s.web.AllProviders = nil
	contains(t, s.get("/library?sort=source"), "Other sources", "Tales")
	if resp, _ := s.do("POST", "/library/remove", url.Values{"path": {rel}}); resp.StatusCode < 400 {
		t.Error(resp.StatusCode)
	}
	if got := s.get("/library/file?path=" + url.QueryEscape(rel)); got != "abc" {
		t.Error(got)
	}
}

func TestSavedTitlesAreMarked(t *testing.T) {
	s := newSite(t)
	s.signIn()
	good := &s.one.items[0]
	good.Files = []provider.File{
		{ID: "a.mp4", Canonical: "one:a.mp4", Group: "a", Title: "a", Ext: ".mp4", Size: 9, URL: "https://x.example/a.mp4"},
		{ID: "a.webm", Canonical: "one:a.webm", Group: "a", Title: "a", Ext: ".webm", Size: 9, URL: "https://x.example/a.webm"},
	}
	const search = "/search/one?provider=one&q=noir"
	lacks(t, s.get(search), "In your library")

	folder := filepath.Join(s.dir, "Movies", "Good (1950) [good]")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	info := `{"generator":"Media Depot","provider":"one","itemId":"good","title":"Good","files":[{"fileId":"a.webm","savedAs":"Good (1950).webm","downloadUrl":"https://x.example/a.webm"}]}`
	for name, text := range map[string]string{"source.json": info, "Good (1950).webm": "x"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	body := s.get(search)
	contains(t, body, `class="card have"`, `href="/library?q=Good%20%281950%29"`, `value="one|good"`)
	if n := strings.Count(body, "In your library"); n != 1 {
		t.Errorf("%d titles are marked, want 1", n)
	}
	body = s.get(search + "&hidesaved=on")
	contains(t, body, "1 hidden because you already have files from it", `value="one|twin"`, "hidesaved=on&amp;page=2")
	lacks(t, body, `value="one|good"`)

	// The saved file cannot be chosen. Another format can, but is not suggested.
	_, body = s.do("POST", "/review", url.Values{"pick": {"one|good"}})
	contains(t, body, `value="one|good|a.webm" data-size="9" disabled>`, `value="one|good|a.mp4" data-size="9">`)
	if n := strings.Count(body, "Already saved"); n != 1 {
		t.Errorf("%d files are marked, want 1", n)
	}
	resp, _ := s.do("POST", "/downloads", url.Values{"confirm": {"on"}, "file": {"one|good|a.webm"}})
	if got := resp.Header.Get("Location"); got != "/downloads?added=0&skipped=1" {
		t.Errorf("queued a saved file: %q", got)
	}
}

func TestLibriVoxItemsAreArchiveItems(t *testing.T) {
	if itemKey("librivox", "x") != itemKey("internet-archive", "x") || itemKey("library-of-congress", "x") == itemKey("internet-archive", "x") {
		t.Error("items are not matched across the right sources")
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (s *site) logged() *safeBuffer {
	log := &safeBuffer{}
	s.web.Log = slog.New(slog.NewJSONHandler(log, nil))
	return log
}

func TestScreenAndLogHaveTheSameCode(t *testing.T) {
	s := newSite(t)
	log := s.logged()
	s.signIn()
	for _, c := range []struct {
		err error
		id  string
	}{
		{&url.Error{Op: "Get", URL: "https://x.example", Err: errors.New("dial tcp: no such host")}, event.SourceUnreachable},
		{&url.Error{Op: "Get", URL: "https://x.example", Err: context.DeadlineExceeded}, event.SourceTimeout},
		{&provider.StatusError{Code: 503}, event.SourceTrouble},
		{provider.Refusedf("The source answered with error 403."), event.SourceRefused},
		{errors.New("surprise"), event.Unexpected},
	} {
		s.one.err = c.err
		contains(t, s.get("/search/one?q=x&provider=one"), "("+c.id+")")
		_, review := s.do("POST", "/review", url.Values{"pick": {"one|good"}}, "HX-Request", "true")
		_, queued := s.do("POST", "/downloads", url.Values{"confirm": {"on"}, "file": {"one|good|a|b.mp4"}}, "HX-Request", "true")
		contains(t, review, "("+c.id+")")
		contains(t, queued, "("+c.id+")")
		if n := strings.Count(log.String(), `"event":"`+c.id+`"`); n != 3 {
			t.Errorf("%s logged %d times:\n%s", c.id, n, log)
		}
	}
	contains(t, log.String(), "no such host", "surprise", `"item":"good"`)
}

func TestSignInsAreLoggedWithoutSecrets(t *testing.T) {
	s := newSite(t)
	log := s.logged()
	s.do("POST", "/setup", url.Values{"secret": {"wrong-secret-1"}, "username": {"me"}, "password": {password}, "confirm": {password}})
	s.signIn()
	s.do("POST", "/login", url.Values{"username": {"me"}, "password": {password}})
	for range 7 {
		s.do("POST", "/login", url.Values{"username": {"me"}, "password": {"wrong-password-1"}})
	}
	contains(t, log.String(), event.AccountCreated, event.SignedIn, event.SignInFailed, event.SignInBlocked)
	lacks(t, log.String(), secret, password, "wrong-secret-1", "wrong-password-1")
}

func TestCrashIsLoggedWithItsPlace(t *testing.T) {
	s := newSite(t)
	log := s.logged()
	w := httptest.NewRecorder()
	s.web.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("oops") })).ServeHTTP(w, httptest.NewRequest("GET", "/x", nil))
	contains(t, w.Body.String(), event.Crash)
	lacks(t, w.Body.String(), "oops")
	contains(t, log.String(), event.Crash, "oops", "web_test.go")
}

func TestTitlesWithManyFiles(t *testing.T) {
	s := newSite(t)
	s.signIn()
	if err := os.Remove(filepath.Join(s.dir, media.MarkerFile)); err != nil { // so that nothing starts by itself
		t.Fatal(err)
	}
	for i := range 120 {
		id := fmt.Sprintf("f%03d", i)
		if _, err := s.web.Store.AddJob(t.Context(), store.Job{ID: id, ProviderID: "one", ItemID: "a & b", FileID: id, Canonical: id, Title: "Radio", FileTitle: "Part " + id, Kind: provider.Audio, RelPath: id + ".mp3", Expected: 10}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.web.Store.AddJob(t.Context(), store.Job{ID: "other", ProviderID: "one", ItemID: "other", FileID: "x", Canonical: "x", Title: "Other", RelPath: "x.mp4"}); err != nil {
		t.Fatal(err)
	}
	page := s.get("/downloads")
	contains(t, page, "0 of 120 files", " (2)</span>", "121 waiting", "provider=one", "item=a&#43;%26&#43;b", "Cancel the 120 unfinished files")
	lacks(t, page, "Part f000")
	link := regexp.MustCompile(`href="(/downloads\?[^"]*open=[^"]*)"`).FindStringSubmatch(page)
	if link == nil {
		t.Fatal("no link opens the title")
	}
	contains(t, s.get(html.UnescapeString(link[1])), "Part f000")
	contains(t, s.get("/downloads/list?open="+url.QueryEscape("one|a & b")), "Part f000", "And 20 more files", ">Hide</a>")

	const item = "provider=one&item=a+%26+b"
	change := func(action, query, want string) {
		t.Helper()
		if resp, body := s.do("POST", "/downloads/title/"+action+"?"+query, url.Values{}, "HX-Request", "true"); resp.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s", action, resp.StatusCode, body)
		}
	}
	change("pause", item, "1 waiting, 120 paused")
	change("resume", item, "121 waiting")
	change("cancel", item, "1 waiting")
	contains(t, s.get("/history"), "Radio", "Canceled", "/downloads/title/restart?")
	if resp, _ := s.do("POST", "/downloads/title/restart?"+item, url.Values{}, "HX-Request", "true"); resp.Header.Get("HX-Redirect") != "/downloads" {
		t.Error(resp.Header)
	}
	if resp, _ := s.do("POST", "/downloads/title/cancel", url.Values{}, "HX-Request", "true"); resp.StatusCode != http.StatusNotFound {
		t.Error("canceling without a title is not refused")
	}
	if counts, err := s.web.Store.CountJobs(t.Context()); err != nil || counts[store.Queued] != 121 {
		t.Error(counts, err)
	}
	_, body := s.do("POST", "/downloads/pause-all", url.Values{}, "HX-Request", "true")
	contains(t, body, "121 paused", "Resume all")
	lacks(t, body, "Pause all")
	lacks(t, body, `id="totals"`) // they did not change
	contains(t, s.get("/downloads/list?done=7"), `id="totals"`)
}
