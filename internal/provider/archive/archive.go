// Package archive adapts the Internet Archive: advancedsearch.php for
// discovery and /metadata/{id} for rights and files.
package archive

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

// ID is the stable provider identifier.
const ID = "internet-archive"

const (
	// The search service refuses to page past 10,000 results.
	resultWindow = 10_000
	maxFiles     = 2_000

	librivoxCollection = "librivoxaudio"
	librivoxID         = "librivox"
)

var (
	validID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	yearWord = regexp.MustCompile(`^(18|19|20)[0-9]{2}$`)

	restrictedCollections = []string{"stream_only", "inlibrary", "printdisabled", "loggedin", "nodownload"}
	musicCollections      = []string{
		"audio_music", "etree", "netlabels", "78rpm", "georgeblood", "opensource_music", "music_videos", "album_recordings", "cylindertransfer",
	}
	searchFields = []string{
		"identifier", "title", "description", "year", "date", "creator", "mediatype", "licenseurl", "rights",
		"possible-copyright-status", "avg_rating", "num_reviews", "subject", "collection", "access-restricted-item",
	}
)

// Provider is the Internet Archive.
type Provider struct {
	client *provider.Client
	base   string
}

// New returns the provider using the shared transport.
func New(transport http.RoundTripper) *Provider {
	return &Provider{
		client: provider.NewClient(transport, 500*time.Millisecond, 8, "archive.org"),
		base:   "https://archive.org",
	}
}

// Info implements provider.Provider.
func (p *Provider) Info() provider.Info {
	return provider.Info{
		ID: ID, Name: "Internet Archive",
		About:      "Movies, vintage television, old-time radio, documentaries and spoken audio.",
		Kinds:      []provider.Kind{provider.Video, provider.Audio},
		ImageHosts: []string{"https://archive.org", "https://*.archive.org"},
		HasRatings: true,
		RatingNote: "Average of archive.org visitor reviews, 0 to 5 stars. Most titles have none.",
		YearNote:   "Entered by the uploader. It can be the upload year, and is often missing.",
	}
}

// Open implements provider.Provider.
func (p *Provider) Open(ctx context.Context, f provider.File, header http.Header) (*http.Response, error) {
	return p.client.Open(ctx, f.URL, header)
}

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, c provider.Criteria) (provider.Page, error) {
	return p.SearchWith(ctx, c, "")
}

// SearchWith searches with an additional trusted query clause.
func (p *Provider) SearchWith(ctx context.Context, c provider.Criteria, clause string) (provider.Page, error) {
	if c.PageNumber*c.PageSize > resultWindow {
		return provider.Page{}, nil
	}
	body, err := p.client.Metadata(ctx, p.base+"/advancedsearch.php?"+buildQuery(c, clause).Encode())
	if err != nil {
		return provider.Page{}, err
	}
	var result struct {
		Response *struct {
			NumFound int        `json:"numFound"`
			Docs     []metadata `json:"docs"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &result) != nil || result.Response == nil {
		return provider.Page{}, provider.Refusedf("The Internet Archive sent an answer that could not be understood.")
	}
	page := provider.Page{
		Examined: len(result.Response.Docs),
		Total:    result.Response.NumFound,
		HasMore:  c.PageNumber*c.PageSize < min(result.Response.NumFound, resultWindow-c.PageSize+1),
	}
	for _, doc := range result.Response.Docs {
		if item, ok := doc.item(); ok {
			page.Items = append(page.Items, item)
		}
	}
	if c.Title != "" && c.Sort == provider.ByRelevance {
		slices.SortStableFunc(page.Items, func(a, b provider.Item) int {
			return cmp.Compare(titleDistance(a, c.Title), titleDistance(b, c.Title))
		})
	}
	return page, nil
}

// titleDistance is 0 for exactly the wanted title, 1 if the wanted text adds the
// item's year, as in "Impact (1949)", and otherwise 2.
func titleDistance(item provider.Item, wanted string) int {
	same := func(title string) bool {
		return slices.EqualFunc(provider.Terms(title), provider.Terms(wanted), strings.EqualFold)
	}
	switch {
	case same(item.Title):
		return 0
	case same(item.Title + " " + strconv.Itoa(item.Year)):
		return 1
	}
	return 2
}

func buildQuery(c provider.Criteria, clause string) url.Values {
	mediaTypes := map[provider.Kind]string{provider.Video: "movies", provider.Audio: "audio"}
	clauses := []string{"mediatype:(movies OR audio)"}
	if t, ok := mediaTypes[c.Kind]; ok {
		clauses[0] = "mediatype:(" + t + ")"
	}
	if clause != "" {
		clauses = append(clauses, clause)
	}
	// Terms are plain words in quotes, so input can never act as query syntax.
	add := func(field, text string) {
		if terms := provider.Terms(text); len(terms) > 0 {
			clauses = append(clauses, field+`("`+strings.Join(terms, `" AND "`)+`")`)
		}
	}
	add("", c.Keywords)
	words := provider.Terms(c.Title)
	for _, w := range words {
		clause := `title:("` + w + `")`
		if len(words) > 1 && yearWord.MatchString(w) {
			// Uploaders put the year in the title or only in its own field.
			clause = "(" + clause + " OR year:" + w + ")"
		}
		clauses = append(clauses, clause)
	}
	add("subject:", c.Genre)
	if c.YearFrom != 0 || c.YearTo != 0 {
		to := c.YearTo
		if to == 0 {
			to = 9999
		}
		clauses = append(clauses, fmt.Sprintf("year:[%04d TO %04d]", c.YearFrom, to))
	}
	minimum := func(field, value string) {
		clause := fmt.Sprintf("%s:[%s TO *]", field, value)
		if c.IncludeUnrated {
			clause = fmt.Sprintf("(%s OR (*:* AND NOT %s:[* TO *]))", clause, field)
		}
		clauses = append(clauses, clause)
	}
	if c.MinRating > 0 {
		minimum("avg_rating", strconv.FormatFloat(c.MinRating, 'f', -1, 64))
	}
	if c.MinReviews > 0 {
		minimum("num_reviews", strconv.Itoa(c.MinReviews))
	}
	clauses = append(clauses, "NOT access-restricted-item:true")
	if c.DownloadableOnly {
		// A coarse prefilter. Every item is still checked against the approved list.
		clauses = append(clauses, `licenseurl:(*publicdomain* OR *licenses\/by\/* OR *licenses\/by-sa\/*)`)
	}

	q := url.Values{
		"q": {strings.Join(clauses, " AND ")}, "fl[]": searchFields, "output": {"json"},
		"rows": {strconv.Itoa(c.PageSize)}, "page": {strconv.Itoa(c.PageNumber)},
	}
	order := c.Sort
	if order == provider.ByRelevance && c.Title != "" {
		// The Archive's relevance puts well-known films behind obscure uploads with the same word.
		order = provider.ByPopularity
	}
	switch order {
	case provider.ByRating:
		q["sort[]"] = []string{"avg_rating desc", "num_reviews desc", "identifier asc"}
	case provider.ByNewest:
		q["sort[]"] = []string{"year desc", "identifier asc"}
	case provider.ByOldest:
		q["sort[]"] = []string{"year asc", "identifier asc"}
	case provider.ByPopularity:
		q["sort[]"] = []string{"downloads desc", "identifier asc"}
	}
	return q
}

// Details implements provider.Provider.
func (p *Provider) Details(ctx context.Context, itemID string) (provider.Item, error) {
	item, _, err := p.DetailsWithCallNumber(ctx, itemID)
	return item, err
}

// DetailsWithCallNumber also returns the item's call number. For LibriVox
// recordings that is the LibriVox book ID.
func (p *Provider) DetailsWithCallNumber(ctx context.Context, itemID string) (provider.Item, string, error) {
	if !validID.MatchString(itemID) {
		return provider.Item{}, "", provider.ErrNotFound
	}
	body, err := p.client.Metadata(ctx, p.base+"/metadata/"+itemID)
	if err != nil {
		return provider.Item{}, "", err
	}
	var record struct {
		Metadata   *metadata        `json:"metadata"`
		Files      []file           `json:"files"`
		IsDark     provider.Strings `json:"is_dark"`
		NoDownload provider.Strings `json:"nodownload"`
	}
	if err := json.Unmarshal(body, &record); err != nil {
		return provider.Item{}, "", provider.Refusedf("The Internet Archive sent an answer that could not be understood.")
	}
	if record.Metadata == nil {
		return provider.Item{}, "", provider.ErrNotFound
	}
	item, ok := record.Metadata.item()
	if !ok || item.ID != itemID {
		return provider.Item{}, "", provider.ErrNotFound
	}
	if record.IsDark.True() || record.NoDownload.True() {
		item.Rights = item.Rights.Blocked("Access restricted", "The Internet Archive does not offer this item for download.")
	}
	if item.Rights.Eligible {
		item.Files = p.files(record.Files, item)
	}
	return item, record.Metadata.CallNumber.First(), nil
}

type metadata struct {
	Identifier  provider.Strings `json:"identifier"`
	Title       provider.Strings `json:"title"`
	Description provider.Strings `json:"description"`
	Year        provider.Strings `json:"year"`
	Date        provider.Strings `json:"date"`
	Creator     provider.Strings `json:"creator"`
	Director    provider.Strings `json:"director"`
	MediaType   provider.Strings `json:"mediatype"`
	LicenseURL  provider.Strings `json:"licenseurl"`
	Rights      provider.Strings `json:"rights"`
	Status      provider.Strings `json:"possible-copyright-status"`
	Rating      provider.Strings `json:"avg_rating"`
	Reviews     provider.Strings `json:"num_reviews"`
	Subject     provider.Strings `json:"subject"`
	Collection  provider.Strings `json:"collection"`
	Restricted  provider.Strings `json:"access-restricted-item"`
	CallNumber  provider.Strings `json:"call_number"`
}

func (m metadata) item() (provider.Item, bool) {
	id := m.Identifier.First()
	kind, ok := map[string]provider.Kind{"movies": provider.Video, "audio": provider.Audio}[m.MediaType.First()]
	if !ok || !validID.MatchString(id) {
		return provider.Item{}, false
	}

	var subjects []string
	for _, s := range m.Subject {
		for part := range strings.SplitSeq(s, ";") {
			if part = provider.PlainText(part, 80); part != "" && len(subjects) < 20 && !slices.Contains(subjects, part) {
				subjects = append(subjects, part)
			}
		}
	}
	year := provider.ParseYear(m.Year.First())
	if year == 0 {
		year = provider.ParseYear(m.Date.First())
	}
	var statements []string
	for _, s := range slices.Concat(m.Rights, m.Status) {
		statements = append(statements, provider.PlainText(s, 2000))
	}

	rights := provider.AssessLicense(m.LicenseURL, statements, year)
	in := func(collections []string) bool {
		return slices.ContainsFunc(m.Collection, func(c string) bool { return slices.Contains(collections, strings.ToLower(c)) })
	}
	switch {
	case m.Restricted.True() || in(restrictedCollections):
		rights = rights.Blocked("Access restricted", "The Internet Archive restricts access to this item.")
	case rights.Eligible && (in(musicCollections) || (kind == provider.Audio && provider.IsMusic(subjects))):
		rights = provider.MusicBlocked(rights)
	}

	title := provider.PlainText(m.Title.First(), 300)
	if title == "" {
		title = id
	}
	rating, _ := strconv.ParseFloat(m.Rating.First(), 64)
	item := provider.Item{
		ProviderID: ID, ID: id, Title: title, Kind: kind,
		Description:  provider.PlainText(strings.Join(m.Description, "\n"), 5000),
		Year:         year,
		Creator:      provider.PlainText(strings.Join(m.Creator, "; "), 300),
		Director:     provider.PlainText(strings.Join(m.Director, "; "), 300),
		Subjects:     subjects,
		SourceURL:    "https://archive.org/details/" + id,
		ThumbnailURL: "https://archive.org/services/img/" + id,
		Rating:       rating,
		Reviews:      int(m.Reviews.Int()),
		Rights:       rights,
	}
	if in([]string{librivoxCollection}) {
		item.BetterProvider = librivoxID
	}
	return item, true
}

type file struct {
	Name       string           `json:"name"`
	Source     string           `json:"source"`
	Original   provider.Strings `json:"original"`
	Format     provider.Strings `json:"format"`
	Title      provider.Strings `json:"title"`
	Size       provider.Strings `json:"size"`
	SHA1       provider.Strings `json:"sha1"`
	Length     provider.Strings `json:"length"`
	Height     provider.Strings `json:"height"`
	Track      provider.Strings `json:"track"`
	Private    provider.Strings `json:"private"`
	LicenseURL provider.Strings `json:"licenseurl"`
	Rights     provider.Strings `json:"rights"`
}

func (p *Provider) files(raw []file, item provider.Item) []provider.File {
	originals := make(map[string]string, len(raw))
	for _, f := range raw {
		if o := f.Original.First(); o != "" {
			originals[f.Name] = o
		}
	}
	allowed := provider.VideoExts
	if item.Kind == provider.Audio {
		allowed = provider.AudioExts
	}

	var files []provider.File
	for _, f := range raw {
		ext := strings.ToLower(path.Ext(f.Name))
		if !slices.Contains(allowed, ext) || f.Private.True() || f.Source == "metadata" || !cleanPath(f.Name) || len(files) == maxFiles {
			continue
		}
		// A file can carry its own rights, which must then pass by themselves.
		if len(f.LicenseURL)+len(f.Rights) > 0 {
			licenses := []string(f.LicenseURL)
			if len(licenses) == 0 {
				licenses = []string{item.Rights.LicenseURL}
			}
			if !provider.AssessLicense(licenses, f.Rights, item.Year).Eligible {
				continue
			}
		}

		group := f.Name
		for range 5 {
			parent, ok := originals[group]
			if !ok || parent == group {
				break
			}
			group = parent
		}
		title := provider.PlainText(f.Title.First(), 200)
		if title == "" {
			title = strings.TrimSuffix(path.Base(group), path.Ext(group))
		}
		sha1 := strings.ToLower(f.SHA1.First())
		if len(sha1) != 40 {
			sha1 = ""
		}
		segments := strings.Split(f.Name, "/")
		for i := range segments {
			segments[i] = url.PathEscape(segments[i])
		}
		files = append(files, provider.File{
			ID: f.Name, Canonical: ID + ":" + item.ID + "/" + f.Name, Group: group, Title: title, Ext: ext,
			Format: f.Format.First(), Size: f.Size.Int(), SHA1: sha1, Seconds: duration(f.Length.First()),
			Height: int(f.Height.Int()), Track: int(f.Track.Int()),
			URL: p.base + "/download/" + item.ID + "/" + strings.Join(segments, "/"),
		})
	}
	return files
}

func cleanPath(name string) bool {
	return !slices.ContainsFunc(strings.Split(name, "/"), func(s string) bool { return s == "" || s == "." || s == ".." })
}

// duration reads seconds ("1837.39") or a clock value ("1:02:03").
func duration(text string) float64 {
	total := 0.0
	for part := range strings.SplitSeq(text, ":") {
		v, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0
		}
		total = total*60 + v
	}
	return total
}
