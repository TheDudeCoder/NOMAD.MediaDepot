package web

import (
	"html/template"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	rowsPerPage = 50
	// filesShown limits the files listed below one title, since the list renews itself all the time.
	filesShown = 100
)

// mediaHead is the top of the My Media page: the totals and the tabs.
type mediaHead struct {
	Tab           string
	Movies, Audio int
	Used, Free    int64
	Known, Spaced bool // whether the library and the free space could be read
	Downloads     int
}

func (s *Server) mediaHead(r *http.Request, tab string, saved []media.Title, known bool) (mediaHead, error) {
	head := mediaHead{Tab: tab, Known: known}
	for _, t := range saved {
		if t.Kind == provider.Video {
			head.Movies++
		} else {
			head.Audio++
		}
		head.Used += t.Size()
	}
	free, err := s.Drive.Free()
	head.Free, head.Spaced = free, known && err == nil
	head.Downloads, err = s.Store.CountUnfinishedTitles(r.Context())
	return head, err
}

type jobView struct {
	store.Job
	Speed float64
	List  string // the query that shows the same list again
}

// Unfinished reports whether the job can still be canceled.
func (j jobView) Unfinished() bool { return j.State != store.Completed && j.State != store.Canceled }

// Status names the state for users.
func (j jobView) Status() string { return statusNames[j.State] }

var statusNames = map[store.State]string{
	store.Active: "Downloading", store.Queued: "Waiting", store.Paused: "Paused", store.Failed: "Failed", store.Completed: "Completed", store.Canceled: "Canceled",
}

// titleView is one row under Downloads or History.
type titleView struct {
	store.Title
	Speed  float64
	Jobs   []jobView    // if the row is open
	Query  string       // identifies the title and the list it is in
	Toggle template.URL // the query that opens or closes the row, escaped already
	Open   bool
}

// Status names the state that says most about the whole title.
func (t titleView) Status() string {
	switch {
	case t.Active > 0:
		return statusNames[store.Active]
	case t.Queued > 0:
		return statusNames[store.Queued]
	case t.Paused > 0:
		return statusNames[store.Paused]
	case t.Failed > 0:
		return statusNames[store.Failed]
	case t.Completed > 0:
		return statusNames[store.Completed]
	}
	return statusNames[store.Canceled]
}

// Wanted counts the files that were not canceled.
func (t titleView) Wanted() int { return t.Files - t.Canceled }

// Unfinished counts the files that can still be canceled.
func (t titleView) Unfinished() int { return t.Wanted() - t.Completed }

// Percent is how much of the title is here. It counts files if a size is not known.
func (t titleView) Percent() int64 {
	if t.UnknownSizes > 0 || t.Size == 0 {
		return int64(t.Completed) * 100 / int64(max(t.Wanted(), 1))
	}
	return min(t.Done*100/t.Size, 100)
}

// MoreFiles counts the files that are not listed in the open row.
func (t titleView) MoreFiles() int { return t.Files - len(t.Jobs) }

// Find is what finds the title in the library.
func (t titleView) Find() string {
	if t.Files == 1 {
		return strings.TrimSuffix(path.Base(t.RelPath), path.Ext(t.RelPath))
	}
	return t.Job.Title
}

// toggleView opens or closes a row on one of the pages.
type toggleView struct {
	titleView
	Page string
}

type listData struct {
	Head           mediaHead
	Titles         []titleView
	Counts         map[store.State]int
	Problem        string
	Interval       string
	Query          string // shows the same list again
	Previous, Next int
	Notice         string
	Changed        bool // files were finished since the totals were shown
}

// loadTitles reads one page of rows. The query says which page, and which row is open.
func (s *Server) loadTitles(r *http.Request, finished bool) (data listData, err error) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	page = min(max(page, 1), 10_000)
	data.Previous = page - 1
	if data.Counts, err = s.Store.CountJobs(r.Context()); err != nil {
		return data, err
	}
	titles, err := s.Store.Titles(r.Context(), finished, rowsPerPage+1, (page-1)*rowsPerPage)
	if err != nil {
		return data, err
	}
	if len(titles) > rowsPerPage {
		titles, data.Next = titles[:rowsPerPage], page+1
	}
	completed := strconv.Itoa(data.Counts[store.Completed])
	data.Changed = q.Has("done") && q.Get("done") != completed
	open := q.Get("open")
	list := url.Values{"page": {strconv.Itoa(page)}, "done": {completed}}
	if open != "" {
		list.Set("open", open)
	}
	data.Query = list.Encode()
	for _, t := range titles {
		scope := store.Scope{ProviderID: t.ProviderID, ItemID: t.ItemID}
		key := t.ProviderID + "|" + t.ItemID
		view := titleView{Title: t, Open: key == open, Query: data.Query + "&" + url.Values{"provider": {t.ProviderID}, "item": {t.ItemID}}.Encode()}
		toggle := url.Values{"page": list["page"], "done": list["done"]}
		if !view.Open {
			toggle.Set("open", key)
		}
		view.Toggle = template.URL(toggle.Encode()) //nolint:gosec // made by url.Values
		if t.Active > 0 {
			live := s.Downloads.TitleProgress(scope)
			view.Speed = live.BytesPerSecond
			if t.Files == 1 && t.Size == 0 && live.Total > 0 { // only the download itself told the size
				view.Size, view.UnknownSizes = live.Total, 0
			}
		}
		if view.Open {
			jobs, err := s.Store.Jobs(r.Context(), scope, filesShown)
			if err != nil {
				return data, err
			}
			for _, j := range jobs {
				v := jobView{Job: j, List: data.Query}
				if p, ok := s.Downloads.Progress(j.ID); ok && j.State == store.Active {
					v.Received, v.Expected, v.Speed = p.Received, max(j.Expected, p.Total), p.BytesPerSecond
				}
				view.Jobs = append(view.Jobs, v)
			}
		}
		data.Titles = append(data.Titles, view)
	}
	data.Interval = "15s"
	if data.Counts[store.Active]+data.Counts[store.Queued] > 0 {
		data.Interval = "2s"
	}
	if err := s.Drive.Check(); err != nil {
		data.Problem = s.userMessage(err)
	}
	return data, nil
}

// showTitles answers with the whole page.
func (s *Server) showTitles(w http.ResponseWriter, r *http.Request, tab string) {
	data, err := s.loadTitles(r, tab == "history")
	if err == nil {
		saved, libraryErr := s.Drive.Library()
		data.Head, err = s.mediaHead(r, tab, saved, libraryErr == nil)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if added, err := strconv.Atoi(r.URL.Query().Get("added")); err == nil {
		data.Notice = strconv.Itoa(added) + " added to the queue."
		if skipped, _ := strconv.Atoi(r.URL.Query().Get("skipped")); skipped > 0 {
			data.Notice += " " + strconv.Itoa(skipped) + " skipped because already listed or downloaded."
		}
	}
	s.page(w, r, http.StatusOK, tab, "My Media", data)
}

func (s *Server) downloads(w http.ResponseWriter, r *http.Request) { s.showTitles(w, r, "downloads") }

func (s *Server) history(w http.ResponseWriter, r *http.Request) { s.showTitles(w, r, "history") }

// downloadList answers with the rows only, and with new totals if there are any.
func (s *Server) downloadList(w http.ResponseWriter, r *http.Request) {
	data, err := s.loadTitles(r, false)
	if err == nil {
		var saved []media.Title
		known := false
		if data.Changed { // reading the whole library every two seconds would be a waste
			var libraryErr error
			saved, libraryErr = s.Drive.Library()
			known = libraryErr == nil
		}
		data.Head, err = s.mediaHead(r, "downloads", saved, known)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.partial(w, r, "download-update", data)
}

func (s *Server) logAction(r *http.Request, action string, args ...any) {
	s.Log.Info("Download changed by the user", append([]any{"event", event.UserAction, "action", action}, args...)...)
}

// changeJob changes one file.
func (s *Server) changeJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actions := map[string]func() error{
		"pause":  func() error { return s.Downloads.Pause(r.Context(), id) },
		"resume": func() error { return s.Downloads.Resume(r.Context(), id) },
		"cancel": func() error { return s.Downloads.Cancel(r.Context(), id) },
	}
	action, ok := actions[r.PathValue("action")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.logAction(r, r.PathValue("action"), "job", id)
	s.afterChange(w, r, action())
}

// changeTitle changes all files of a title that the action applies to.
func (s *Server) changeTitle(w http.ResponseWriter, r *http.Request) {
	scope := store.Scope{ProviderID: r.FormValue("provider"), ItemID: r.FormValue("item")}
	actions := map[string]func() error{
		"pause":   func() error { return s.Downloads.PauseAll(r.Context(), scope) },
		"resume":  func() error { return s.Downloads.ResumeAll(r.Context(), scope, store.Paused) },
		"retry":   func() error { return s.Downloads.ResumeAll(r.Context(), scope, store.Failed) },
		"cancel":  func() error { return s.Downloads.CancelAll(r.Context(), scope) },
		"restart": func() error { return s.Downloads.ResumeAll(r.Context(), scope, store.Canceled) },
	}
	action, ok := actions[r.PathValue("action")]
	if !ok || scope.ProviderID == "" || scope.ItemID == "" { // without an item it would change everything
		http.NotFound(w, r)
		return
	}
	s.logAction(r, r.PathValue("action"), "provider", scope.ProviderID, "item", scope.ItemID)
	err := action()
	if err == nil && r.PathValue("action") == "restart" { // it left the history
		redirect(w, r, "/downloads")
		return
	}
	s.afterChange(w, r, err)
}

func (s *Server) pauseAll(w http.ResponseWriter, r *http.Request) {
	s.logAction(r, "pause-all")
	s.afterChange(w, r, s.Downloads.PauseAll(r.Context(), store.Scope{}))
}

func (s *Server) resumeAll(w http.ResponseWriter, r *http.Request) {
	s.logAction(r, "resume-all")
	s.afterChange(w, r, s.Downloads.ResumeAll(r.Context(), store.Scope{}, store.Paused))
}

func (s *Server) clearFinished(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.ClearFinished(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	redirect(w, r, "/history")
}

func (s *Server) afterChange(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if isHTMX(r) {
		s.downloadList(w, r)
		return
	}
	redirect(w, r, "/downloads")
}
