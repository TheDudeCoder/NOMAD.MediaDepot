// Package web serves the user interface.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/auth"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/config"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/discovery"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/download"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

//go:embed static templates
var assets embed.FS

const (
	sessionCookie = "media-depot"
	maxBody       = 1 << 20
)

var errPasswordMismatch = errors.New("The two passwords are not the same.") //nolint:staticcheck // user-facing

// Server holds what the handlers need.
type Server struct {
	Config    config.Config
	Version   string
	Store     *store.Store
	Drive     *media.Drive
	Auth      *auth.Service
	Discovery *discovery.Service
	Downloads *download.Manager
	// AllProviders includes disabled ones, for the settings page.
	AllProviders []provider.Info
	Log          *slog.Logger

	pages  map[string]*template.Template
	assets string // changes with the content of the static files
}

// Handler builds the complete HTTP handler.
func (s *Server) Handler() (http.Handler, error) {
	if err := s.parseTemplates(); err != nil {
		return nil, err
	}
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}

	if s.assets, err = fingerprint(static); err != nil {
		return nil, err
	}

	private := http.NewServeMux()
	private.HandleFunc("GET /{$}", s.discover)
	private.HandleFunc("GET /search", s.search)
	private.HandleFunc("GET /search/{provider}", s.searchProvider)
	private.HandleFunc("POST /review", s.review)
	private.HandleFunc("GET /downloads", s.downloads)
	private.HandleFunc("GET /downloads/list", s.downloadList)
	private.HandleFunc("POST /downloads", s.enqueue)
	private.HandleFunc("POST /downloads/pause-all", s.pauseAll)
	private.HandleFunc("POST /downloads/resume-all", s.resumeAll)
	private.HandleFunc("POST /downloads/title/{action}", s.changeTitle)
	private.HandleFunc("POST /downloads/clear", s.clearFinished)
	private.HandleFunc("POST /downloads/{id}/{action}", s.changeJob)
	private.HandleFunc("GET /history", s.history)
	private.HandleFunc("GET /library", s.library)
	private.HandleFunc("GET /library/file", s.savedFile)
	private.HandleFunc("GET /library/zip", s.savedZip)
	private.HandleFunc("GET /settings", s.settings)
	private.HandleFunc("POST /settings", s.saveSettings)
	private.HandleFunc("POST /settings/folder", s.chooseFolder)

	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheFor(time.Hour, http.FileServerFS(static))))
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /health/ready", s.ready)
	if s.Config.NoLogin {
		private.HandleFunc("POST /settings/account", s.resetAccount)
		mux.Handle("GET /setup", http.RedirectHandler("/", http.StatusSeeOther))
		mux.Handle("GET /login", http.RedirectHandler("/", http.StatusSeeOther))
		mux.Handle("/", s.requireLocalName(private))
	} else {
		private.HandleFunc("POST /settings/password", s.changePassword)
		private.HandleFunc("POST /logout", s.logout)
		private.HandleFunc("POST /library/remove", s.removeSaved)
		mux.HandleFunc("GET /setup", s.setupForm)
		mux.HandleFunc("POST /setup", s.setup)
		mux.HandleFunc("GET /login", s.loginForm)
		mux.HandleFunc("POST /login", s.login)
		mux.Handle("/", s.requireLogin(private))
	}

	// Refuses state-changing requests that another website makes the browser send.
	csrf := http.NewCrossOriginProtection()
	return s.recoverPanics(s.secureHeaders(csrf.Handler(http.MaxBytesHandler(mux, maxBody)))), nil
}

// fingerprint identifies the content of all files. In the addresses of the
// static files it keeps browsers from combining a new page with old styles.
func fingerprint(files fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := fs.ReadFile(files, name)
		fmt.Fprintf(h, "%s %d\n%s", name, len(content), content)
		return err
	})
	return hex.EncodeToString(h.Sum(nil)[:6]), err
}

func (s *Server) parseTemplates() error {
	funcs := template.FuncMap{
		"bytes":    formatBytes,
		"duration": formatDuration,
		"date":     func(t time.Time) string { return t.Local().Format("2 Jan 2006, 15:04") },
		"count":    func(m map[store.State]int, state string) int { return m[store.State(state)] },
		"join":     strings.Join,
		"row":      func(f media.SavedFile, canRemove bool) libraryRow { return libraryRow{f, canRemove} },
		"toggle":   func(page string, t titleView) toggleView { return toggleView{t, page} },
		"mbps":     func(bytesPerSecond float64) float64 { return bytesPerSecond / 1e6 },
		"has":      func(list []string, v string) bool { return slices.Contains(list, v) },
	}
	s.pages = map[string]*template.Template{}
	for _, name := range []string{"discover", "downloads", "history", "library", "settings", "login", "setup", "error"} {
		t, err := template.New("").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/partials.html", "templates/"+name+".html")
		if err != nil {
			return err
		}
		s.pages[name] = t
	}
	return nil
}

type pageData struct {
	Title   string
	Page    string
	Version string
	Assets  string
	Data    any
}

func (s *Server) page(w http.ResponseWriter, r *http.Request, status int, name, title string, data any) {
	s.render(w, r, status, name, "layout", pageData{Title: title, Page: name, Version: s.Version, Assets: s.assets, Data: data})
}

func (s *Server) partial(w http.ResponseWriter, r *http.Request, block string, data any) {
	s.render(w, r, http.StatusOK, "discover", block, data)
}

// render writes only complete pages, so an error never leaves half a page.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page, block string, data any) {
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, block, data); err != nil {
		s.Log.ErrorContext(r.Context(), "Could not render a page", "event", event.Unexpected, "page", page, "block", block, "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// fail reports an unexpected internal error without revealing its details.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the browser went away
	}
	s.Log.Error("Request failed", "event", event.Unexpected, "method", r.Method, "path", r.URL.Path, "error", err)
	s.showFailure(w, r, event.Unexpected)
}

func (s *Server) showFailure(w http.ResponseWriter, r *http.Request, id string) {
	if isHTMX(r) {
		s.partial(w, r, "alert", event.Show(unexpectedMessage, id))
		return
	}
	s.page(w, r, http.StatusInternalServerError, "error", "Something went wrong", id)
}

func isHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// redirect works for normal and HTMX requests.
func redirect(w http.ResponseWriter, r *http.Request, to string) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", to)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setUp, err := s.Auth.IsSetUp(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !setUp {
			redirect(w, r, "/setup")
			return
		}
		ok := false
		if cookie, cookieErr := r.Cookie(sessionCookie); cookieErr == nil {
			if ok, err = s.Auth.Valid(r.Context(), cookie.Value); err != nil {
				s.fail(w, r, err)
				return
			}
		}
		if !ok {
			redirect(w, r, "/login")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireLocalName stands in for the login when that is off. A website could
// point its own domain at this server to make a visitor's browser use it (DNS
// rebinding), so only names that no public website can have are accepted.
func (s *Server) requireLocalName(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, _ := netip.ParseAddrPort(r.RemoteAddr)
		if !isLocalName(r.Host) && !s.trustedProxy(remote.Addr().Unmap()) {
			http.Error(w, "While the login is off, open Media Depot by its IP address or a local name such as nomad.local.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isLocalName accepts IP addresses, names without a dot, and private-network domains.
func isLocalName(host string) bool {
	name := strings.ToLower((&url.URL{Host: host}).Hostname())
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	if name == "" || !strings.Contains(name, ".") {
		return name != ""
	}
	return slices.ContainsFunc([]string{".local", ".lan", ".home", ".home.arpa", ".internal", ".localdomain"}, func(suffix string) bool {
		return strings.HasSuffix(name, suffix)
	})
}

func (s *Server) secureHeaders(next http.Handler) http.Handler {
	var images []string
	for _, p := range s.AllProviders {
		for _, host := range p.ImageHosts {
			if !slices.Contains(images, host) {
				images = append(images, host)
			}
		}
	}
	policy := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; media-src 'self'; img-src 'self' " + strings.Join(images, " ") +
		"; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler { // breaks off an answer that has started
					panic(v)
				}
				s.Log.Error("The program hit an error it did not expect", "event", event.Crash, "method", r.Method, "path", r.URL.Path, "error", fmt.Sprint(v), "stack", string(debug.Stack()))
				s.showFailure(w, r, event.Crash)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func cacheFor(d time.Duration, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(d.Seconds())))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := s.Store.Ping(ctx)
	if err != nil {
		s.Log.Error("The database does not answer", "event", event.Unexpected, "error", err)
	}
	if err != nil || s.Drive.Check() != nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ready")
}

func (s *Server) trustedProxy(a netip.Addr) bool {
	return slices.ContainsFunc(s.Config.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a) })
}

// client returns the browser's address and whether it used HTTPS. Forwarding
// headers count only when a trusted proxy sent them.
func (s *Server) client(r *http.Request) (netip.Addr, bool) {
	remote, _ := netip.ParseAddrPort(r.RemoteAddr)
	ip := remote.Addr().Unmap()
	if !s.trustedProxy(ip) {
		return ip, r.TLS != nil
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, hop := range slices.Backward(hops) {
		addr, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil {
			break
		}
		if ip = addr.Unmap(); !s.trustedProxy(ip) {
			break
		}
	}
	return ip, r.Header.Get("X-Forwarded-Proto") == "https"
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, token string) {
	_, secure := s.client(r)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", MaxAge: int(auth.SessionLength.Seconds()),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	})
}

type loginData struct {
	Error, UserName string
	NeedsSecret     bool // setup only
}

func (s *Server) setupForm(w http.ResponseWriter, r *http.Request) {
	if done, err := s.Auth.IsSetUp(r.Context()); err != nil {
		s.fail(w, r, err)
	} else if done {
		redirect(w, r, "/login")
	} else {
		s.page(w, r, http.StatusOK, "setup", "Set up", loginData{NeedsSecret: s.Auth.NeedsSecret()})
	}
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	ip, _ := s.client(r)
	name := r.FormValue("username")
	var token string
	err := errPasswordMismatch
	if r.FormValue("password") == r.FormValue("confirm") {
		token, err = s.Auth.SetUp(r.Context(), ip, r.FormValue("secret"), name, r.FormValue("password"))
	}
	if err != nil {
		s.logRefusal(ip, err)
		s.page(w, r, http.StatusUnprocessableEntity, "setup", "Set up", loginData{s.userMessage(err), name, s.Auth.NeedsSecret()})
		return
	}
	s.Log.Info("Administrator account created", "event", event.AccountCreated, "ip", ip)
	s.startSession(w, r, token)
	if s.Drive.Check() != nil {
		redirect(w, r, "/settings")
		return
	}
	redirect(w, r, "/")
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	if done, err := s.Auth.IsSetUp(r.Context()); err != nil {
		s.fail(w, r, err)
	} else if !done {
		redirect(w, r, "/setup")
	} else {
		s.page(w, r, http.StatusOK, "login", "Sign in", loginData{})
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ip, _ := s.client(r)
	name := r.FormValue("username")
	token, err := s.Auth.Login(r.Context(), ip, name, r.FormValue("password"))
	if err != nil {
		s.logRefusal(ip, err)
		s.page(w, r, http.StatusUnauthorized, "login", "Sign in", loginData{Error: s.userMessage(err), UserName: name})
		return
	}
	s.Log.Info("Signed in", "event", event.SignedIn, "ip", ip)
	s.startSession(w, r, token)
	redirect(w, r, "/")
}

// logRefusal records a wrong password or setup secret, never what was entered.
func (s *Server) logRefusal(ip netip.Addr, err error) {
	switch {
	case errors.Is(err, auth.ErrThrottled):
		s.Log.Warn("Sign-in blocked after too many failed attempts", "event", event.SignInBlocked, "ip", ip)
	case errors.Is(err, auth.ErrWrongLogin), errors.Is(err, auth.ErrWrongSecret):
		s.Log.Warn("Sign-in failed", "event", event.SignInFailed, "ip", ip, "reason", err)
	}
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := s.Auth.Logout(r.Context(), cookie.Value); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	redirect(w, r, "/login")
}

const unexpectedMessage = "Something went wrong. The application log has details."

// explain returns text that is safe and useful to show, and the event it
// belongs to. The event is empty if the user only has to enter something else.
func explain(err error) (message, id string) {
	for _, known := range []error{auth.ErrWrongSecret, auth.ErrWrongLogin, auth.ErrThrottled, auth.ErrBadPassword, auth.ErrBadUserName, auth.ErrAlreadySetUp, errPasswordMismatch} {
		if errors.Is(err, known) {
			return known.Error(), ""
		}
	}
	var refused *provider.RefusedError
	var unavailable *media.UnavailableError
	var rejected *download.RejectedError
	var status *provider.StatusError
	var network *url.Error
	switch {
	case errors.As(err, &refused):
		return refused.Message, event.SourceRefused
	case errors.As(err, &unavailable):
		return unavailable.Message, unavailable.Event
	case errors.As(err, &rejected):
		return rejected.Message, event.NotQueued
	case errors.Is(err, provider.ErrNotFound):
		return "Not found at the source.", event.SourceNotFound
	case errors.Is(err, media.ErrNotSaved):
		return "This file is no longer in the library.", ""
	case errors.Is(err, context.DeadlineExceeded):
		return "The source took too long to answer. Try again.", event.SourceTimeout
	case errors.As(err, &status):
		return fmt.Sprintf("The source has a problem of its own (error %d). Try again later.", status.Code), event.SourceTrouble
	case errors.As(err, &network):
		return "The source could not be reached. Check the internet connection, then try again.", event.SourceUnreachable
	}
	return unexpectedMessage, event.Unexpected
}

// userMessage returns the text to show, logging anything unexpected. The drive logs its own problems.
func (s *Server) userMessage(err error) string {
	message, id := explain(err)
	if id == event.Unexpected {
		s.Log.Error("Unexpected error", "event", id, "error", err)
	}
	return event.Show(message, id)
}

// report logs that something failed and why, and returns the text to show.
func (s *Server) report(r *http.Request, what string, err error, args ...any) string {
	message, id := explain(err)
	if r.Context().Err() == nil { // otherwise the browser went away
		s.Log.Warn(what, append([]any{"event", id, "error", err}, args...)...)
	}
	return event.Show(message, id)
}

func formatBytes(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", max(n, 0))
	}
	value, unit := float64(n), 0
	for value >= 1000 && unit < 4 {
		value /= 1000
		unit++
	}
	format := "%.1f %s"
	if value >= 100 {
		format = "%.0f %s"
	}
	return fmt.Sprintf(format, value, []string{"B", "KB", "MB", "GB", "TB"}[unit])
}

func formatDuration(seconds float64) string {
	d := time.Duration(seconds) * time.Second
	if d >= time.Hour {
		return fmt.Sprintf("%d h %02d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d:%02d min", int(d.Minutes()), int(d.Seconds())%60)
}
