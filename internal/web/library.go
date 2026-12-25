package web

import (
	"errors"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

const titlesPerPage = 50

// The container has no system table of these.
var mediaTypes = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac", ".wav": "audio/wav",
}

type librarySection struct {
	Name   string
	Titles []libraryTitle
}

// libraryTitle has only the files that match the search. All counts every file.
type libraryTitle struct {
	media.Title
	All int
}

type libraryRow struct {
	media.SavedFile
	CanRemove bool
}

type libraryData struct {
	Query, Problem, Notice string
	Sections               []librarySection
	Total, Files           int
	Size                   int64
	CanRemove              bool
	Previous, Next         int
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	data := libraryData{Query: strings.TrimSpace(r.URL.Query().Get("q")), CanRemove: !s.Config.NoLogin}
	if r.URL.Query().Get("removed") != "" {
		data.Notice = "Deleted. Jellyfin forgets it after its next library scan."
	}
	saved, err := s.Drive.Library()
	if err != nil {
		data.Problem = s.userMessage(err)
	}
	var titles []libraryTitle
	for _, t := range saved {
		all := len(t.Files)
		t.Files = matching(t, data.Query)
		if len(t.Files) == 0 {
			continue
		}
		titles = append(titles, libraryTitle{t, all})
		data.Files += len(t.Files)
		data.Size += t.Size()
	}
	data.Total = len(titles)
	slices.SortStableFunc(titles, func(a, b libraryTitle) int { return s.sourceOrder(a.Title) - s.sourceOrder(b.Title) })
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(1, min(page, (len(titles)+titlesPerPage-1)/titlesPerPage))
	data.Previous = page - 1
	if page*titlesPerPage < len(titles) {
		data.Next = page + 1
	}
	for _, t := range titles[min(len(titles), (page-1)*titlesPerPage):min(len(titles), page*titlesPerPage)] {
		name := "Other sources"
		if i := s.sourceOrder(t.Title); i < len(s.AllProviders) {
			name = s.AllProviders[i].Name
		}
		if n := len(data.Sections); n == 0 || data.Sections[n-1].Name != name {
			data.Sections = append(data.Sections, librarySection{Name: name})
		}
		section := &data.Sections[len(data.Sections)-1]
		section.Titles = append(section.Titles, t)
	}
	s.page(w, r, http.StatusOK, "library", "Library", data)
}

// sourceOrder is the position of a title's source in the display order. Sources
// that a later version no longer has come last.
func (s *Server) sourceOrder(t media.Title) int {
	i := slices.IndexFunc(s.AllProviders, func(p provider.Info) bool { return p.ID == t.Provider })
	if i < 0 {
		return len(s.AllProviders)
	}
	return i
}

// matching returns all files if the title or its creator matches, otherwise the files that do.
func matching(t media.Title, query string) []media.SavedFile {
	query = strings.ToLower(query)
	contains := func(text string) bool { return strings.Contains(strings.ToLower(text), query) }
	if contains(t.Name) || contains(t.Creator) {
		return t.Files
	}
	return slices.DeleteFunc(t.Files, func(f media.SavedFile) bool { return !contains(f.Name) })
}

// savedFile serves a file for playing, or as a download. Browsers ask for ranges to skip ahead.
func (s *Server) savedFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	f, changed, err := s.Drive.OpenSaved(rel)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, media.ErrNotSaved) {
			status = http.StatusNotFound
		}
		http.Error(w, s.userMessage(err), status)
		return
	}
	defer f.Close()
	// The server's usual time limit would cut off a film that is being watched.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", mediaTypes[strings.ToLower(path.Ext(rel))])
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
	}
	http.ServeContent(w, r, "", changed, f)
}

// removeSaved is available only with a login, since it cannot be undone.
func (s *Server) removeSaved(w http.ResponseWriter, r *http.Request) {
	removed, err := s.Drive.RemoveSaved(r.FormValue("path"))
	for _, rel := range removed {
		s.Log.Info("Deleted from the library", "path", rel)
		if err := s.Store.ForgetCompleted(r.Context(), rel); err != nil {
			s.Log.Warn("Could not remove a deleted file from the download list", "path", rel, "error", err)
		}
	}
	if err != nil && !errors.Is(err, media.ErrNotSaved) { // otherwise it is gone already
		s.fail(w, r, err)
		return
	}
	redirect(w, r, "/library?removed=1")
}
