package web

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/discovery"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/download"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/archive"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/librivox"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	maxText     = 200
	maxPicks    = 50
	jobsPerPage = 50
)

func (s *Server) discover(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	problem := ""
	if err := s.Drive.Check(); err != nil {
		problem = s.userMessage(err)
	}
	s.page(w, r, http.StatusOK, "discover", "Discover", struct {
		Providers []provider.Info
		Problem   string
	}{s.Discovery.Providers(settings), problem})
}

// parseCriteria validates a search. It returns a message for the user if something is wrong.
func parseCriteria(q url.Values) (provider.Criteria, string) {
	problem := ""
	number := func(name string, low, high float64) float64 {
		text := strings.TrimSpace(q.Get(name))
		if text == "" {
			return 0
		}
		n, err := strconv.ParseFloat(text, 64)
		if err != nil || !(n >= low && n <= high) {
			problem = "Check the filter values: one of them is not a valid number."
			return 0
		}
		return n
	}
	c := provider.Criteria{
		Keywords: strings.TrimSpace(q.Get("q")), Genre: strings.TrimSpace(q.Get("genre")), Title: strings.TrimSpace(q.Get("title")),
		YearFrom: int(number("from", 1000, 9999)), YearTo: int(number("to", 1000, 9999)),
		MinRating: number("rating", 0, 5), MinReviews: int(number("reviews", 0, 1_000_000)),
		IncludeUnrated: q.Has("unrated"), DownloadableOnly: q.Has("downloadable"),
		Sort: provider.Sort(q.Get("sort")), PageNumber: max(1, int(number("page", 1, 10_000))),
	}
	switch kind := provider.Kind(q.Get("kind")); kind {
	case "", provider.Video, provider.Audio:
		c.Kind = kind
	}
	if !slices.Contains([]provider.Sort{provider.ByRating, provider.ByNewest, provider.ByOldest, provider.ByPopularity}, c.Sort) {
		c.Sort = provider.ByRelevance
	}
	switch {
	case len(c.Keywords) > maxText || len(c.Genre) > maxText || len(c.Title) > maxText:
		problem = "The search text is too long."
	case len(provider.Terms(c.Keywords+" "+c.Title+" "+c.Genre)) == 0:
		problem = "Enter some keywords, a title or a genre."
	case c.YearTo != 0 && c.YearFrom > c.YearTo:
		problem = "The first year must not be after the last year."
	}
	return c, problem
}

// search answers at once with a placeholder per provider. Each placeholder
// loads its own results, so a slow or failing source never holds up the others.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	c, problem := parseCriteria(r.URL.Query())
	if problem != "" {
		s.partial(w, r, "alert", problem)
		return
	}
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type section struct{ Name, URL string }
	var sections []section
	for _, p := range s.Discovery.Providers(settings) {
		if slices.Contains(r.URL.Query()["provider"], p.ID) && p.Supports(c.Kind) {
			sections = append(sections, section{p.Name, "/search/" + p.ID + "?" + r.URL.RawQuery})
		}
	}
	if len(sections) == 0 {
		s.partial(w, r, "alert", "None of the chosen sources offers this type of media.")
		return
	}
	s.partial(w, r, "search-sections", sections)
}

// card is a search result. Saved counts its files in the library, where it is called SavedName.
type card struct {
	provider.Item
	Saved     int
	SavedName string
}

type searchResult struct {
	Provider provider.Info
	Page     provider.Page
	Cards    []card
	First    bool
	Hidden   int
	// HiddenSaved counts the titles left out because they are in the library.
	HiddenSaved int
	Note        string
	Error       string
	RetryURL    string
	MoreURL     string
}

// itemKey identifies an item. LibriVox items are Internet Archive items with the same ID.
func itemKey(providerID, itemID string) discovery.Ref {
	if providerID == librivox.ID {
		providerID = archive.ID
	}
	return discovery.Ref{ProviderID: providerID, ItemID: itemID}
}

func (s *Server) searchProvider(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, problem := parseCriteria(q)
	if problem != "" {
		s.partial(w, r, "alert", problem)
		return
	}
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	c.PageSize = settings.ResultsPerPage
	enabled := s.Discovery.Providers(settings)
	i := slices.IndexFunc(enabled, func(p provider.Info) bool { return p.ID == r.PathValue("provider") })
	if i < 0 {
		s.partial(w, r, "alert", "This source is not available.")
		return
	}
	result := searchResult{Provider: enabled[i], First: c.PageNumber == 1, RetryURL: r.URL.RequestURI()}

	if !result.Provider.HasRatings && (c.MinRating > 0 || c.MinReviews > 0) {
		if !c.IncludeUnrated {
			result.Note = "Not searched: this source has no ratings or reviews to compare with your filter. Turn on “Include unrated titles” to search it."
			s.partial(w, r, "search-result", result)
			return
		}
		result.Note = "This source has no ratings, so the rating and review filters do not apply to these results."
	}

	page, err := s.Discovery.Search(r.Context(), result.Provider.ID, c)
	if err != nil {
		if r.Context().Err() == nil {
			result.Error = s.report(r, "Search failed", err, "provider", result.Provider.ID)
			s.partial(w, r, "search-result", result)
		}
		return
	}
	saved, err := s.Drive.Library()
	if err != nil {
		saved = nil // searching works without the media drive, and the page shows the problem
	}
	inLibrary := map[discovery.Ref]card{}
	for _, t := range saved {
		key := itemKey(t.Provider, t.ItemID)
		inLibrary[key] = card{Saved: inLibrary[key].Saved + len(t.Files), SavedName: t.Name}
	}
	for _, item := range page.Items {
		// The same recording can be offered by a more specialized source that is searched too.
		duplicate := slices.Contains(q["provider"], item.BetterProvider) &&
			slices.ContainsFunc(enabled, func(p provider.Info) bool { return p.ID == item.BetterProvider })
		c := inLibrary[itemKey(item.ProviderID, item.ID)]
		c.Item = item
		switch {
		case duplicate:
			result.Hidden++
		case c.Saved > 0 && q.Has("hidesaved"):
			result.HiddenSaved++
		default:
			result.Cards = append(result.Cards, c)
		}
	}
	result.Page = page
	if page.HasMore {
		q.Set("page", strconv.Itoa(c.PageNumber+1))
		result.MoreURL = r.URL.Path + "?" + q.Encode()
	}
	s.partial(w, r, "search-result", result)
}

type reviewFile struct {
	provider.File
	Value   string
	Checked bool
	Saved   bool
}

type reviewItem struct {
	provider.Item
	Error string
	Files []reviewFile
}

// review shows the current rights and files of the picked titles.
func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.partial(w, r, "alert", "The selection could not be read.")
		return
	}
	var refs []discovery.Ref
	for _, pick := range r.PostForm["pick"] {
		if providerID, itemID, ok := strings.Cut(pick, "|"); ok {
			refs = append(refs, discovery.Ref{ProviderID: providerID, ItemID: itemID})
		}
	}
	if len(refs) == 0 || len(refs) > maxPicks {
		s.partial(w, r, "alert", "Choose between 1 and "+strconv.Itoa(maxPicks)+" titles.")
		return
	}
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := struct {
		Items    []reviewItem
		Settings store.Settings
		Problem  string
		Free     int64
	}{Settings: settings}
	if err := s.Drive.Check(); err != nil {
		data.Problem = s.userMessage(err)
	} else if data.Free, err = s.Drive.Free(); err != nil {
		data.Problem = s.userMessage(err)
	}
	saved, err := s.Drive.SavedURLs()
	if err != nil {
		data.Problem = s.userMessage(err)
	}
	for _, result := range s.Discovery.Details(r.Context(), refs) {
		item := reviewItem{Item: result.Item}
		switch {
		case result.Err != nil:
			item.Title, item.Error = result.Ref.ItemID, s.report(r, "Could not read a title at its source", result.Err, "provider", result.Ref.ProviderID, "item", result.Ref.ItemID)
		case !item.Rights.Eligible:
			item.Error = item.Rights.Label + ": " + item.Rights.Reason
		case len(result.Item.Files) == 0:
			item.Error = "This title has no files in a supported format."
		default:
			recommended := discovery.Recommend(result.Item, settings)
			savedGroups := map[string]bool{} // recordings that are saved in any format
			for _, f := range result.Item.Files {
				if saved[f.URL] {
					savedGroups[f.Group] = true
				}
			}
			for _, f := range result.Item.Files {
				item.Files = append(item.Files, reviewFile{
					File: f, Value: result.Ref.ProviderID + "|" + result.Ref.ItemID + "|" + f.ID,
					Checked: recommended[f.ID] && !savedGroups[f.Group], Saved: saved[f.URL],
				})
			}
		}
		data.Items = append(data.Items, item)
	}
	s.partial(w, r, "review", data)
}

func (s *Server) enqueue(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.partial(w, r, "alert", "The selection could not be read.")
		return
	}
	if !r.PostForm.Has("confirm") {
		s.partial(w, r, "alert", "Confirm that you have checked the rights first.")
		return
	}
	files := map[discovery.Ref][]string{}
	var refs []discovery.Ref
	for _, value := range r.PostForm["file"] {
		parts := strings.SplitN(value, "|", 3)
		if len(parts) != 3 {
			continue
		}
		ref := discovery.Ref{ProviderID: parts[0], ItemID: parts[1]}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
		files[ref] = append(files[ref], parts[2])
	}
	if len(refs) > maxPicks {
		s.partial(w, r, "alert", "Choose fewer titles at once.")
		return
	}
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}

	var batch []download.Selection
	for _, result := range s.Discovery.Details(r.Context(), refs) {
		problem := ""
		if result.Err != nil {
			problem = s.report(r, "Could not read a title at its source", result.Err, "provider", result.Ref.ProviderID, "item", result.Ref.ItemID)
		} else if slices.Contains(settings.DisabledProviders, result.Ref.ProviderID) {
			problem = "This source is turned off in Settings."
		}
		if problem != "" {
			s.partial(w, r, "alert", "Nothing was queued. "+result.Ref.ItemID+": "+problem)
			return
		}
		for _, id := range files[result.Ref] {
			i := slices.IndexFunc(result.Item.Files, func(f provider.File) bool { return f.ID == id })
			if i < 0 {
				s.partial(w, r, "alert", "Nothing was queued. A chosen file of “"+result.Item.Title+"” is no longer available.")
				return
			}
			batch = append(batch, download.Selection{Item: result.Item, File: result.Item.Files[i]})
		}
	}
	added, err := s.Downloads.Enqueue(r.Context(), batch)
	if err != nil {
		s.partial(w, r, "alert", s.report(r, "Nothing was queued", err))
		return
	}
	s.Log.Info("Added to the queue", "event", event.Queued, "added", added, "skipped", len(batch)-added)
	redirect(w, r, "/downloads?added="+strconv.Itoa(added)+"&skipped="+strconv.Itoa(len(batch)-added))
}

type jobView struct {
	store.Job
	Speed float64
}

// Unfinished reports whether the job can still be canceled.
func (j jobView) Unfinished() bool { return j.State != store.Completed && j.State != store.Canceled }

// MegabytesPerSecond is the current speed.
func (j jobView) MegabytesPerSecond() float64 { return j.Speed / 1e6 }

// FileName finds the finished file in the library.
func (j jobView) FileName() string {
	return strings.TrimSuffix(path.Base(j.RelPath), path.Ext(j.RelPath))
}

type downloadsData struct {
	Jobs           []jobView
	Counts         map[store.State]int
	Problem        string
	Free           int64
	Interval       string
	PageNumber     int
	Previous, Next int
	Notice         string
}

func (s *Server) loadDownloads(r *http.Request) (downloadsData, error) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), 10_000)
	data := downloadsData{Interval: "15s", PageNumber: page, Previous: page - 1}
	var err error
	if data.Counts, err = s.Store.CountJobs(r.Context()); err != nil {
		return data, err
	}
	jobs, err := s.Store.Jobs(r.Context(), jobsPerPage+1, (page-1)*jobsPerPage)
	if err != nil {
		return data, err
	}
	if len(jobs) > jobsPerPage {
		jobs, data.Next = jobs[:jobsPerPage], page+1
	}
	for _, j := range jobs {
		view := jobView{Job: j}
		if p, ok := s.Downloads.Progress(j.ID); ok && j.State == store.Active {
			view.Received, view.Speed = p.Received, p.BytesPerSecond
			view.Expected = max(view.Expected, p.Total)
		}
		data.Jobs = append(data.Jobs, view)
	}
	if data.Counts[store.Active]+data.Counts[store.Queued] > 0 {
		data.Interval = "2s"
	}
	if err := s.Drive.Check(); err != nil {
		data.Problem = s.userMessage(err)
	} else if data.Free, err = s.Drive.Free(); err != nil {
		data.Problem = s.userMessage(err)
	}
	return data, nil
}

func (s *Server) downloads(w http.ResponseWriter, r *http.Request) {
	data, err := s.loadDownloads(r)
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
	s.page(w, r, http.StatusOK, "downloads", "Downloads", data)
}

func (s *Server) downloadList(w http.ResponseWriter, r *http.Request) {
	data, err := s.loadDownloads(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.partial(w, r, "download-list", data)
}

func (s *Server) changeJob(w http.ResponseWriter, r *http.Request) {
	actions := map[string]func() error{
		"pause":  func() error { return s.Downloads.Pause(r.Context(), r.PathValue("id")) },
		"resume": func() error { return s.Downloads.Resume(r.Context(), r.PathValue("id")) },
		"cancel": func() error { return s.Downloads.Cancel(r.Context(), r.PathValue("id")) },
	}
	action, ok := actions[r.PathValue("action")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.Log.Info("Download changed by the user", "event", event.UserAction, "action", r.PathValue("action"), "job", r.PathValue("id"))
	s.afterChange(w, r, action())
}

func (s *Server) resumeAll(w http.ResponseWriter, r *http.Request) {
	s.Log.Info("Download changed by the user", "event", event.UserAction, "action", "resume-all")
	s.afterChange(w, r, s.Downloads.ResumeAll(r.Context()))
}

func (s *Server) clearFinished(w http.ResponseWriter, r *http.Request) {
	s.afterChange(w, r, s.Store.ClearFinished(r.Context()))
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

type settingsData struct {
	Settings     store.Settings
	Providers    []provider.Info
	VideoFormats []string
	AudioFormats []string
	Error        string
	Notice       string
	StorageError string
	ChooseFolder bool // the folder can be chosen, because it is not the chosen one
	Free         int64
	MediaDir     string
	NoLogin      bool
	Jobs         map[store.State]int
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	notice := map[string]string{"settings": "Settings saved.", "password": "Password changed. Other devices were signed out.", "folder": "Media Depot now uses this folder.",
		"account": "New user name and password saved. Remove MEDIA_DEPOT_AUTH=none to turn the login back on."}[r.URL.Query().Get("saved")]
	s.showSettings(w, r, http.StatusOK, settings, "", notice)
}

func (s *Server) showSettings(w http.ResponseWriter, r *http.Request, status int, settings store.Settings, problem, notice string) {
	data := settingsData{
		Settings: settings, Providers: s.AllProviders, VideoFormats: provider.VideoExts, AudioFormats: provider.AudioExts,
		Error: problem, Notice: notice, MediaDir: s.Config.MediaDir, NoLogin: s.Config.NoLogin,
	}
	var err error
	if data.Jobs, err = s.Store.CountJobs(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	if data.Free, err = s.Drive.Free(); err != nil {
		data.StorageError = s.userMessage(err)
	}
	if err := s.Drive.Check(); err != nil {
		data.StorageError = s.userMessage(err)
		unavailable, ok := errors.AsType[*media.UnavailableError](err)
		data.ChooseFolder = ok && unavailable.Unrecognized && s.Config.DestinationID == ""
	}
	s.page(w, r, status, "settings", "Settings", data)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	problem := ""
	number := func(name, label string, target *int, low, high int) {
		n, err := strconv.Atoi(strings.TrimSpace(r.FormValue(name)))
		if err != nil || n < low || n > high {
			problem = label + " must be between " + strconv.Itoa(low) + " and " + strconv.Itoa(high) + "."
			return
		}
		*target = n
	}
	number("maxFiles", "Files per batch", &settings.MaxFilesPerBatch, 1, 500)
	number("maxBatch", "Batch size", &settings.MaxBatchGB, 1, 10_000)
	number("maxFile", "File size", &settings.MaxFileGB, 1, 1_000)
	number("minFree", "Free space to keep", &settings.MinFreeGB, 1, 10_000)
	number("concurrent", "Simultaneous downloads", &settings.ConcurrentDownloads, 1, download.MaxConcurrent)
	number("results", "Results per page", &settings.ResultsPerPage, 6, 100)
	if v := r.FormValue("video"); slices.Contains(provider.VideoExts, v) {
		settings.VideoFormat = v
	}
	if v := r.FormValue("audio"); slices.Contains(provider.AudioExts, v) {
		settings.AudioFormat = v
	}
	settings.DisabledProviders = nil
	for _, p := range s.AllProviders {
		if !slices.Contains(r.Form["provider"], p.ID) {
			settings.DisabledProviders = append(settings.DisabledProviders, p.ID)
		}
	}
	if problem != "" {
		s.showSettings(w, r, http.StatusUnprocessableEntity, settings, problem, "")
		return
	}
	if err := s.Store.SaveSettings(r.Context(), settings); err != nil {
		s.fail(w, r, err)
		return
	}
	s.Log.Info("Settings saved", "event", event.SettingsSaved)
	redirect(w, r, "/settings?saved=settings")
}

// chooseFolder makes the mounted media folder the one to use from now on.
func (s *Server) chooseFolder(w http.ResponseWriter, r *http.Request) {
	settings, err := s.Store.Settings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	problem := ""
	switch {
	case s.Config.DestinationID != "":
		problem = "The media folder is set by MEDIA_DEPOT_DESTINATION_ID."
	case settings.DestinationID != "" && r.FormValue("confirm") == "":
		problem = "Confirm that you want to use a different folder."
	default:
		id, err := s.Drive.Claim()
		if err != nil {
			problem = s.userMessage(err)
			break
		}
		settings.DestinationID = id
		if err := s.Store.SaveSettings(r.Context(), settings); err != nil {
			s.fail(w, r, err)
			return
		}
		s.Drive.SetID(id)
		s.Log.Info("Media folder chosen", "event", event.FolderChosen)
	}
	if problem != "" {
		s.showSettings(w, r, http.StatusUnprocessableEntity, settings, problem, "")
		return
	}
	redirect(w, r, "/settings?saved=folder")
}

// resetAccount exists only while the login is off, which takes control of the container.
func (s *Server) resetAccount(w http.ResponseWriter, r *http.Request) {
	err := errPasswordMismatch
	if r.FormValue("password") == r.FormValue("confirm") {
		err = s.Auth.Reset(r.Context(), r.FormValue("username"), r.FormValue("password"))
	}
	if err != nil {
		settings, loadErr := s.Store.Settings(r.Context())
		if loadErr != nil {
			s.fail(w, r, loadErr)
			return
		}
		s.showSettings(w, r, http.StatusUnprocessableEntity, settings, s.userMessage(err), "")
		return
	}
	s.Log.Warn("The user name and password were reset while the login was off", "event", event.AccountReset)
	redirect(w, r, "/settings?saved=account")
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	ip, _ := s.client(r)
	var token string
	err := errPasswordMismatch
	if r.FormValue("password") == r.FormValue("confirm") {
		token, err = s.Auth.ChangePassword(r.Context(), ip, r.FormValue("current"), r.FormValue("password"))
	}
	if err != nil {
		s.logRefusal(ip, err)
		settings, loadErr := s.Store.Settings(r.Context())
		if loadErr != nil {
			s.fail(w, r, loadErr)
			return
		}
		s.showSettings(w, r, http.StatusUnprocessableEntity, settings, s.userMessage(err), "")
		return
	}
	s.Log.Info("Password changed", "event", event.PasswordChanged, "ip", ip)
	s.startSession(w, r, token)
	redirect(w, r, "/settings?saved=password")
}
