package web

import (
	"archive/zip"
	"cmp"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

const titlesPerPage = 50

// The container has no system table of these.
var mediaTypes = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac", ".wav": "audio/wav",
}

// genres are looked for in a title's subjects, which also hold names, places and
// odd tags. The first match counts, so the telling ones come before the broad ones.
var genres = []struct {
	name  string
	words *regexp.Regexp
}{
	{"Western", regexp.MustCompile(`(?i)\bwesterns?\b`)},
	{"Horror", regexp.MustCompile(`(?i)\bhorror\b`)},
	{"Science fiction", regexp.MustCompile(`(?i)\b(science[ -]fiction|sci-?fi)\b`)},
	{"Film noir", regexp.MustCompile(`(?i)\bnoir\b`)},
	{"Mystery", regexp.MustCompile(`(?i)\b(myster(y|ies)|detectives?)\b`)},
	{"Crime", regexp.MustCompile(`(?i)\bcrimes?\b`)},
	{"Animation", regexp.MustCompile(`(?i)\b(animat(ion|ed)|cartoons?)\b`)},
	{"Documentary", regexp.MustCompile(`(?i)\bdocumentar(y|ies)\b`)},
	{"Music", regexp.MustCompile(`(?i)\b(music|musicals?|songs?)\b`)},
	{"Fantasy", regexp.MustCompile(`(?i)\b(fantasy|fairy tales?)\b`)},
	{"Children", regexp.MustCompile(`(?i)\b(child(ren)?|juvenile)\b`)},
	{"War", regexp.MustCompile(`(?i)\bwar\b`)},
	{"Thriller", regexp.MustCompile(`(?i)\b(thrillers?|suspense)\b`)},
	{"Adventure", regexp.MustCompile(`(?i)\badventures?\b`)},
	{"Romance", regexp.MustCompile(`(?i)\b(romances?|romantic)\b`)},
	{"Comedy", regexp.MustCompile(`(?i)\b(comed(y|ies)|humou?r)\b`)},
	{"Poetry", regexp.MustCompile(`(?i)\b(poetry|poems?)\b`)},
	{"History", regexp.MustCompile(`(?i)\bhistory\b`)},
	{"Drama", regexp.MustCompile(`(?i)\bdramas?\b`)},
	{"Literature", regexp.MustCompile(`(?i)\bliterature\b`)},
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

// heading is what a title is listed under. Order comes first when sorting, then Name.
type heading struct {
	Order int64
	Name  string
}

type libraryRow struct {
	media.SavedFile
	CanRemove bool
}

type libraryData struct {
	Head              mediaHead
	Query, Kind, Sort string
	Problem, Notice   string
	Sections          []librarySection
	Total, Files      int
	Size              int64
	CanRemove         bool
	Previous, Next    int
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	data := libraryData{Query: strings.TrimSpace(q.Get("q")), Kind: q.Get("kind"), Sort: q.Get("sort"), CanRemove: !s.Config.NoLogin}
	if data.Kind != string(provider.Video) && data.Kind != string(provider.Audio) {
		data.Kind = ""
	}
	if !slices.Contains([]string{"source", "name", "genre", "creator", "year"}, data.Sort) {
		data.Sort = "added"
	}
	if q.Get("removed") != "" {
		data.Notice = "Deleted. Jellyfin forgets it after its next library scan."
	}
	saved, err := s.Drive.Library()
	if err != nil {
		data.Problem = s.userMessage(err)
	}
	if data.Head, err = s.mediaHead(r, "library", saved, err == nil); err != nil {
		s.fail(w, r, err)
		return
	}
	if data.Sort == "added" {
		slices.SortStableFunc(saved, func(a, b media.Title) int { return b.Added.Compare(a.Added) })
	}
	var titles []libraryTitle
	for _, t := range saved {
		if data.Kind != "" && data.Kind != string(t.Kind) {
			continue
		}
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
	slices.SortStableFunc(titles, func(a, b libraryTitle) int { // they are in order of name or date already
		x, y := s.heading(data.Sort, a.Title), s.heading(data.Sort, b.Title)
		return cmp.Or(cmp.Compare(x.Order, y.Order), strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)))
	})
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(1, min(page, (len(titles)+titlesPerPage-1)/titlesPerPage))
	data.Previous = page - 1
	if page*titlesPerPage < len(titles) {
		data.Next = page + 1
	}
	for _, t := range titles[min(len(titles), (page-1)*titlesPerPage):min(len(titles), page*titlesPerPage)] {
		name := s.heading(data.Sort, t.Title).Name
		if n := len(data.Sections); n == 0 || !strings.EqualFold(data.Sections[n-1].Name, name) {
			data.Sections = append(data.Sections, librarySection{Name: name})
		}
		section := &data.Sections[len(data.Sections)-1]
		section.Titles = append(section.Titles, t)
	}
	s.page(w, r, http.StatusOK, "library", "My Media", data)
}

// heading finds where a title belongs. Titles that lack the information come last.
func (s *Server) heading(sort string, t media.Title) heading {
	switch sort {
	case "name", "added":
		if t.Kind == provider.Video {
			return heading{0, "Movies"}
		}
		return heading{1, "Audio"}
	case "genre":
		for _, g := range genres {
			if slices.ContainsFunc(t.Subjects, g.words.MatchString) {
				return heading{0, g.name}
			}
		}
		return heading{1, "Genre not known"}
	case "creator":
		if t.Creator == "" {
			return heading{1, "Creator not known"}
		}
		return heading{0, t.Creator}
	case "year":
		if t.Year == 0 {
			return heading{math.MaxInt64, "Year not known"}
		}
		return heading{int64(t.Year), strconv.Itoa(t.Year/10*10) + "s"}
	}
	i := s.sourceOrder(t)
	if i < len(s.AllProviders) {
		return heading{int64(i), s.AllProviders[i].Name}
	}
	return heading{int64(i), "Other sources"}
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
		s.refuseSaved(w, err)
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

func (s *Server) refuseSaved(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if errors.Is(err, media.ErrNotSaved) {
		status = http.StatusNotFound
	}
	http.Error(w, s.userMessage(err), status)
}

// savedZip sends all files of a title as one ZIP file, made while sending.
func (s *Server) savedZip(w http.ResponseWriter, r *http.Request) {
	t, err := s.Drive.Saved(r.URL.Query().Get("path"))
	if err != nil {
		s.refuseSaved(w, err)
		return
	}
	// The server's usual time limit would cut off a large title.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.fail(w, r, err)
		return
	}
	name := path.Base(t.Path)
	if i := strings.LastIndex(name, " ["); i > 0 {
		name = name[:i]
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	if r.Method == http.MethodHead {
		return
	}
	z := zip.NewWriter(w)
	for _, f := range t.Files {
		if err = s.addToZip(z, f.Path); err != nil {
			break
		}
	}
	if err = cmp.Or(err, z.Close()); err != nil {
		s.Log.Warn("Could not send a title as a ZIP file", "event", event.ZIPFailed, "path", t.Path, "error", err)
		panic(http.ErrAbortHandler) // so that the browser reports a failed download, not a finished one
	}
}

func (s *Server) addToZip(z *zip.Writer, rel string) error {
	f, changed, err := s.Drive.OpenSaved(rel)
	if err != nil {
		return err
	}
	defer f.Close()
	// Media is compressed already, so it is only stored.
	entry, err := z.CreateHeader(&zip.FileHeader{Name: path.Base(rel), Method: zip.Store, Modified: changed})
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, f)
	return err
}

// removeSaved is available only with a login, since it cannot be undone.
func (s *Server) removeSaved(w http.ResponseWriter, r *http.Request) {
	removed, err := s.Drive.RemoveSaved(r.FormValue("path"))
	for _, rel := range removed {
		s.Log.Info("Deleted from the library", "event", event.Deleted, "path", rel)
		if err := s.Store.ForgetCompleted(r.Context(), rel); err != nil {
			s.Log.Warn("Could not remove a deleted file from the download list", "event", event.QueueError, "path", rel, "error", err)
		}
	}
	if err != nil && !errors.Is(err, media.ErrNotSaved) { // otherwise it is gone already
		s.fail(w, r, err)
		return
	}
	redirect(w, r, "/library?removed=1")
}
