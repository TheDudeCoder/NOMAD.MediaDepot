// Package loc adapts the Library of Congress loc.gov JSON API.
package loc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

// ID is the stable provider identifier.
const ID = "library-of-congress"

const (
	maxFiles             = 500
	governmentWorksRules = "https://www.copyright.gov/title17/92chap1.html#105"
)

var (
	validID  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	itemPath = regexp.MustCompile(`^/item/([^/]+)/?$`)
	license  = regexp.MustCompile(`https?://(?:www\.)?creativecommons\.org/[^\s"'<>]+`)

	// "United States : U.S. Department of Agriculture, 1941."
	trailingYear = regexp.MustCompile(`[,\s\[(]*(?:c|ca\.? ?)?(?:1[89]|20)\d\d[\])?.\s]*$`)

	// Names are listed one by one because private companies also start with "U.S.".
	federalAgency = regexp.MustCompile(`(?i)^(?:the )?(?:(?:u\. ?s\.|united states)\.? (?:department of|dept\. of|war department|army|navy|air force|marine corps|coast guard|office of|bureau of|public health service|geological survey|forest service|soil conservation service|atomic energy commission|environmental protection agency)|office of war information|farm security administration|resettlement administration|agricultural adjustment a(?:gency|dministration)|works? pro(?:gress|jects) administration|tennessee valley authority|national aeronautics and space administration|war department)(?:$|[\s,.])`)
	privateParty  = regexp.MustCompile(`(?i)\b(inc|incorporated|corp|corporation|co|company|ltd|pictures|productions|studios?|films|in cooperation|sponsored|for the)\b`)

	copyrightNote  = regexp.MustCompile(`(?i)copyright|©`)
	noRegistration = regexp.MustCompile(`(?i)no (?:copyright )?reg|not registered|public domain|no known`)
)

// Provider is the Library of Congress.
type Provider struct {
	client *provider.Client
	base   string
}

// New returns the provider using the shared transport.
func New(transport http.RoundTripper) *Provider {
	return &Provider{
		// The Library blocks clients that ask too often, so stay well below that.
		client: provider.NewClient(transport, 3*time.Second, 10, "loc.gov"),
		base:   "https://www.loc.gov",
	}
}

// Info implements provider.Provider.
func (p *Provider) Info() provider.Info {
	return provider.Info{
		ID: ID, Name: "Library of Congress",
		About:      "Historical videos and recordings. Only works published by US federal agencies, or with an approved license, can be downloaded.",
		Kinds:      []provider.Kind{provider.Video, provider.Audio},
		ImageHosts: []string{"https://loc.gov", "https://*.loc.gov"},
		YearNote:   "From the Library's catalog. It can be approximate.",
	}
}

// Open implements provider.Provider.
func (p *Provider) Open(ctx context.Context, f provider.File, header http.Header) (*http.Response, error) {
	return p.client.Open(ctx, f.URL, header)
}

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, c provider.Criteria) (provider.Page, error) {
	formats := []string{"film-and-videos/?fa=online-format:video", "audio/?fa=online-format:audio"}
	switch c.Kind {
	case provider.Video:
		formats = formats[:1]
	case provider.Audio:
		formats = formats[1:]
	}

	// The Library can take 20 seconds per answer, so ask for both formats at once.
	type outcome struct {
		page provider.Page
		err  error
	}
	outcomes := make([]outcome, len(formats))
	var wg sync.WaitGroup
	for i, format := range formats {
		wg.Go(func() { outcomes[i].page, outcomes[i].err = p.searchFormat(ctx, format, c) })
	}
	wg.Wait()
	var page provider.Page
	for _, o := range outcomes {
		if o.err != nil {
			return provider.Page{}, o.err
		}
		page.Items = append(page.Items, o.page.Items...)
		page.Examined += o.page.Examined
		page.Total += o.page.Total
		page.HasMore = page.HasMore || o.page.HasMore
	}
	return page, nil
}

func (p *Provider) searchFormat(ctx context.Context, format string, c provider.Criteria) (provider.Page, error) {
	body, err := p.client.Metadata(ctx, p.base+"/"+format+"&"+buildQuery(c).Encode())
	if err != nil {
		return provider.Page{}, err
	}
	var result struct {
		Pagination struct {
			Of   int              `json:"of"`
			Next provider.Strings `json:"next"`
		} `json:"pagination"`
		Results *[]record `json:"results"`
	}
	if json.Unmarshal(body, &result) != nil || result.Results == nil {
		return provider.Page{}, provider.Refusedf("The Library of Congress sent an answer that could not be understood.")
	}
	page := provider.Page{Examined: len(*result.Results), Total: result.Pagination.Of, HasMore: result.Pagination.Next.First() != ""}
	for _, r := range *result.Results {
		if item, ok := r.item(); ok && (!c.DownloadableOnly || item.Rights.Eligible) && titleHas(item.Title+" "+strconv.Itoa(item.Year), c.Title) {
			page.Items = append(page.Items, item)
		}
	}
	return page, nil
}

// titleHas reports whether a title, given with its year, contains all the words. The Library cannot search titles only.
func titleHas(title, words string) bool {
	title = strings.ToLower(title)
	return !slices.ContainsFunc(provider.Terms(words), func(w string) bool { return !strings.Contains(title, strings.ToLower(w)) })
}

func buildQuery(c provider.Criteria) url.Values {
	q := url.Values{
		"fo": {"json"}, "at": {"results,pagination"},
		"q": {strings.Join(provider.Terms(c.Keywords+" "+c.Title+" "+c.Genre), " ")},
		"c": {strconv.Itoa(c.PageSize)}, "sp": {strconv.Itoa(c.PageNumber)},
	}
	if c.YearFrom != 0 || c.YearTo != 0 {
		from, to := max(c.YearFrom, 1000), c.YearTo
		if to == 0 {
			to = 2099
		}
		q.Set("dates", strconv.Itoa(from)+"/"+strconv.Itoa(to))
	}
	switch c.Sort {
	case provider.ByNewest:
		q.Set("sb", "date_desc")
	case provider.ByOldest:
		q.Set("sb", "date")
	}
	return q
}

// Details implements provider.Provider.
func (p *Provider) Details(ctx context.Context, itemID string) (provider.Item, error) {
	if !validID.MatchString(itemID) {
		return provider.Item{}, provider.ErrNotFound
	}
	body, err := p.client.Metadata(ctx, p.base+"/item/"+itemID+"/?fo=json&at=item,resources")
	if err != nil {
		return provider.Item{}, err
	}
	var answer struct {
		Item      *record    `json:"item"`
		Resources []resource `json:"resources"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return provider.Item{}, provider.Refusedf("The Library of Congress sent an answer that could not be understood.")
	}
	if answer.Item == nil {
		return provider.Item{}, provider.ErrNotFound
	}
	// Item pages carry the catalog fields at the top level; search results nest them.
	r := *answer.Item
	if err := json.Unmarshal(body, &struct {
		Item *catalog `json:"item"`
	}{&r.Item}); err != nil {
		return provider.Item{}, provider.Refusedf("The Library of Congress sent an answer that could not be understood.")
	}
	r.Resources = answer.Resources
	item, ok := r.item()
	if !ok || item.ID != itemID {
		return provider.Item{}, provider.ErrNotFound
	}
	if item.Rights.Eligible {
		item.Files = files(answer.Resources, item)
	}
	return item, nil
}

type record struct {
	ID          provider.Strings `json:"id"`
	Title       provider.Strings `json:"title"`
	Date        provider.Strings `json:"date"`
	Description provider.Strings `json:"description"`
	Contributor provider.Strings `json:"contributor"`
	Subject     provider.Strings `json:"subject"`
	Format      provider.Strings `json:"original_format"`
	Image       provider.Strings `json:"image_url"`
	Restricted  provider.Strings `json:"access_restricted"`
	Item        catalog          `json:"item"`
	Resources   []resource       `json:"resources"`
}

type catalog struct {
	Published     provider.Strings `json:"created_published"`
	Notes         provider.Strings `json:"notes"`
	Genre         provider.Strings `json:"genre"`
	Rights        provider.Strings `json:"rights"`
	Advisory      provider.Strings `json:"rights_advisory"`
	RightsInfo    provider.Strings `json:"rights_information"`
	AccessNote    provider.Strings `json:"access_advisory"`
	ItemSummaries provider.Strings `json:"summary"`
}

type resource struct {
	Restricted provider.Strings `json:"download_restricted"`
	Files      json.RawMessage  `json:"files"`
}

func (r record) item() (provider.Item, bool) {
	u, err := url.Parse(r.ID.First())
	if err != nil {
		return provider.Item{}, false
	}
	m := itemPath.FindStringSubmatch(u.Path)
	if m == nil || !validID.MatchString(m[1]) {
		return provider.Item{}, false
	}
	var kind provider.Kind
	for _, f := range r.Format {
		switch {
		case strings.Contains(f, "film") || strings.Contains(f, "video"):
			kind = provider.Video
		case strings.Contains(f, "sound") && kind == "":
			kind = provider.Audio
		}
	}
	if kind == "" {
		return provider.Item{}, false
	}

	var subjects []string
	for _, s := range slices.Concat(r.Item.Genre, r.Subject) {
		if s = provider.PlainText(s, 80); len(subjects) < 20 && !slices.Contains(subjects, s) {
			subjects = append(subjects, s)
		}
	}
	item := provider.Item{
		ProviderID: ID, ID: m[1], Kind: kind,
		Title:       provider.PlainText(r.Title.First(), 300),
		Description: provider.PlainText(strings.Join(r.Description, "\n"), 5000),
		Year:        provider.ParseYear(r.Date.First()),
		Creator:     provider.PlainText(strings.Join(r.Contributor, "; "), 300),
		Subjects:    subjects,
		SourceURL:   "https://www.loc.gov/item/" + m[1] + "/",
		Rights:      r.rights(),
	}
	if item.Title == "" {
		item.Title = item.ID
	}
	if item.Rights.Eligible && kind == provider.Audio && provider.IsMusic(subjects) {
		item.Rights = provider.MusicBlocked(item.Rights)
	}
	for _, image := range r.Image {
		if u, err := url.Parse(image); err == nil && u.Scheme == "https" && (u.Host == "tile.loc.gov" || u.Host == "www.loc.gov") {
			u.Fragment = ""
			item.ThumbnailURL = u.String()
			break
		}
	}
	return item, true
}

// rights accepts an approved license, or an item whose own catalog record names
// only US federal agencies as publisher. The Library's collection-wide "not
// aware of restrictions" text is kept as a statement but is never enough.
func (r record) rights() provider.Rights {
	texts := slices.Concat(r.Item.Advisory, r.Item.Rights, r.Item.RightsInfo)
	var statements []string
	for _, t := range texts {
		statements = append(statements, provider.PlainText(t, 3000))
	}
	evidence := provider.Rights{Statement: strings.Join(statements, "\n")}
	restricted := r.Restricted.True()
	for _, res := range r.Resources {
		restricted = restricted || res.Restricted.True()
	}
	if restricted {
		return evidence.Blocked("Access restricted", "The Library of Congress does not allow downloading this item.")
	}
	if licenses := license.FindAllString(strings.Join(texts, " "), -1); len(licenses) > 0 {
		return provider.AssessLicense(licenses, statements, provider.ParseYear(r.Date.First()))
	}

	publishers := publishers(r.Item.Published)
	if len(publishers) == 0 || slices.ContainsFunc(publishers, func(p string) bool {
		return !federalAgency.MatchString(p) || privateParty.MatchString(p)
	}) {
		return evidence.Blocked("Rights not confirmed", "The item's own record does not show that it may be copied. The Library's general statement is not enough.")
	}
	for _, note := range slices.Concat(r.Item.Notes, r.Item.Advisory, r.Item.AccessNote) {
		if (copyrightNote.MatchString(note) && !noRegistration.MatchString(note)) || provider.Contradiction(note) != "" {
			return evidence.Blocked("Conflicting rights", "The item's record mentions copyright, although a federal agency published it.")
		}
	}

	evidence.Eligible = true
	evidence.Label = "US government work (claimed)"
	evidence.LicenseURL = governmentWorksRules
	evidence.Reason = "The catalog names a US federal agency as publisher: " + strings.Join(publishers, "; ") + ". Such works are normally free of copyright in the United States."
	evidence.Caution = "Videos by federal agencies can contain privately owned footage or music, and other countries can have different rules."
	return evidence
}

// publishers extracts the names from "Place : Name : Name, 1938."
func publishers(published []string) []string {
	var names []string
	for _, p := range published {
		parts := strings.Split(p, ":")
		for _, name := range parts[1:] {
			if name = strings.TrimSpace(trailingYear.ReplaceAllString(name, "")); name != "" {
				names = append(names, provider.PlainText(name, 200))
			}
		}
	}
	return names
}

func files(resources []resource, item provider.Item) []provider.File {
	allowed := provider.VideoExts
	if item.Kind == provider.Audio {
		allowed = provider.AudioExts
	}
	var result []provider.File
	for i, res := range resources {
		// Usually a list of segments, each a list of variants. Search results have a number here.
		var segments [][]struct {
			URL         string           `json:"url"`
			MimeType    string           `json:"mimetype"`
			Size        provider.Strings `json:"size"`
			Height      provider.Strings `json:"height"`
			Duration    provider.Strings `json:"duration"`
			CanDownload *bool            `json:"canDownload"`
			ShortName   string           `json:"shortName"`
		}
		if res.Restricted.True() || json.Unmarshal(res.Files, &segments) != nil {
			continue
		}
		for j, variants := range segments {
			title, blocked := item.Title, false
			for _, v := range variants {
				blocked = blocked || (v.CanDownload != nil && !*v.CanDownload)
				if v.ShortName != "" && len(resources)*len(segments) > 1 {
					title = provider.PlainText(v.ShortName, 200)
				}
			}
			if blocked {
				continue
			}
			group := strconv.Itoa(i) + "/" + strconv.Itoa(j)
			for _, v := range variants {
				u, err := url.Parse(v.URL)
				if err != nil || u.Scheme != "https" || u.Host != "tile.loc.gov" || u.RawQuery != "" || strings.Contains(u.Path, "/streaming-services/") {
					continue
				}
				ext := strings.ToLower(path.Ext(u.Path))
				isMedia := strings.HasPrefix(v.MimeType, "video/") || strings.HasPrefix(v.MimeType, "audio/")
				if !isMedia || !slices.Contains(allowed, ext) || len(result) == maxFiles {
					continue
				}
				track := 0
				if item.Kind == provider.Audio && len(resources)*len(segments) > 1 {
					track = len(result) + 1
				}
				seconds, _ := strconv.ParseFloat(v.Duration.First(), 64)
				result = append(result, provider.File{
					ID: strings.TrimPrefix(u.Path, "/"), Canonical: ID + ":" + u.Path, Group: group, Title: title, Ext: ext,
					Format: v.MimeType, Size: v.Size.Int(), Height: int(v.Height.Int()), Seconds: seconds, Track: track, URL: u.String(),
				})
			}
		}
	}
	return result
}
