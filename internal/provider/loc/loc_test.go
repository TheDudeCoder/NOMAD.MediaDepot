package loc

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/providertest"
)

func TestPublisherRule(t *testing.T) {
	for published, want := range map[string]bool{
		"United States : U.S. Department of Agriculture Motion Picture Service, 1939.":           true,
		"United States : U.S. Department of Agriculture, Agricultural Adjustment Agency, 1942.":  true,
		"Washington : Office of War Information, [1943]":                                         true,
		"United States : Farm Security Administration : Paramount Pictures, 1938.":               false,
		"United States : Metro-Goldwyn-Mayer, 1938.":                                             false,
		"United States : U.S. Steel Corporation, 1938.":                                          false,
		"United States : United States Pictures, 1938.":                                          false,
		"United States : U.S. Department of Agriculture in cooperation with Castle Films, 1941.": false,
		"July 15, 2013": false,
		"":              false,
	} {
		r := record{Item: catalog{Published: provider.Strings{published}}}.rights()
		if r.Eligible != want {
			t.Errorf("%q: %+v", published, r)
		}
	}
}

func TestRightsEvidence(t *testing.T) {
	agency := provider.Strings{"United States : U.S. Department of Agriculture, 1941."}
	for name, tc := range map[string]struct {
		r    record
		want bool
	}{
		"general statement only": {record{Item: catalog{Advisory: provider.Strings{"No known restrictions on use or reproduction."}}}, false},
		"access restricted":      {record{Restricted: provider.Strings{"true"}, Item: catalog{Published: agency}}, false},
		"download restricted":    {record{Resources: []resource{{Restricted: provider.Strings{"true"}}}, Item: catalog{Published: agency}}, false},
		"copyright note":         {record{Item: catalog{Published: agency, Notes: provider.Strings{"Copyright: Acme; 1941."}}}, false},
		"no registration note":   {record{Item: catalog{Published: agency, Notes: provider.Strings{"Copyright: no reg."}}}, true},
		"open license":           {record{Item: catalog{Rights: provider.Strings{`<a href="https://creativecommons.org/licenses/by/4.0/">CC</a>`}}}, true},
		"closed license":         {record{Item: catalog{Published: agency, Rights: provider.Strings{"https://creativecommons.org/licenses/by-nc/4.0/"}}}, false},
	} {
		if got := tc.r.rights(); got.Eligible != tc.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

const (
	result = `{"id":"http://www.loc.gov/item/2021604034/","title":"Cicada","date":"1939","original_format":["film, video"],"access_restricted":false,
		"image_url":["https://tile.loc.gov/a.gif#h=1"],"subject":["insects"],"item":{"created_published":["United States : U.S. Department of Agriculture, 1939."]},
		"resources":[{"files":1,"video":"x"}]}`
	studio = `{"id":"http://www.loc.gov/item/1/","title":"Studio","original_format":["film, video"],"item":{"created_published":["United States : MGM, 1938."]}}`
	detail = `{"item":{"id":"http://www.loc.gov/item/2021604034/","title":"Cicada","date":"1939","original_format":["film, video"],
		"created_published":["United States : U.S. Department of Agriculture, 1939."],"rights":["<p>The Library is not aware of any restrictions.</p>"]},
		"resources":[{"download_restricted":false,"files":[[
			{"canDownload":true,"mimetype":"application/x-video","shortName":"Cicada"},
			{"mimetype":"video/mp4","size":302763257,"url":"https://tile.loc.gov/storage-services/x/1.mp4"},
			{"mimetype":"video/quicktime","url":"https://tile.loc.gov/storage-services/x/1.mov"},
			{"mimetype":"video/mp4","url":"https://tile.loc.gov/streaming-services/x/1.mp4"},
			{"mimetype":"video/mp4","url":"https://evil.example/1.mp4"},
			{"mimetype":"image/gif","url":"https://tile.loc.gov/x/1.gif"}]]}]}`
)

func TestSearch(t *testing.T) {
	transport := &providertest.Transport{Answers: map[string]string{
		"https://www.loc.gov/film-and-videos/": `{"pagination":{"of":51,"next":"https://x"},"results":[` + result + `,` + studio + `]}`,
		"https://www.loc.gov/audio/":           `{"pagination":{"of":2,"next":null},"results":[]}`,
	}}
	c := provider.Criteria{Keywords: `farm "life"`, Genre: "short", YearFrom: 1930, PageSize: 25, PageNumber: 2, Sort: provider.ByOldest, DownloadableOnly: true}
	page, err := New(transport).Search(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Examined != 2 || page.Total != 53 || !page.HasMore || page.Items[0].ID != "2021604034" ||
		page.Items[0].ThumbnailURL != "https://tile.loc.gov/a.gif" {
		t.Errorf("%+v", page)
	}
	i := slices.IndexFunc(transport.Seen, func(r *http.Request) bool { return r.URL.Path == "/film-and-videos/" })
	q := transport.Seen[i].URL.Query()
	if q.Get("q") != "farm life short" || q.Get("dates") != "1930/2099" || q.Get("sp") != "2" || q.Get("c") != "25" || q.Get("sb") != "date" || q.Get("fa") != "online-format:video" {
		t.Errorf("query: %v", q)
	}
	c.DownloadableOnly = false
	if page, _ = New(transport).Search(t.Context(), c); len(page.Items) != 2 || page.Items[1].Rights.Eligible {
		t.Errorf("unfiltered: %+v", page.Items)
	}
}

func TestTitleHas(t *testing.T) {
	for words, want := range map[string]bool{"": true, "impact": true, "IMPACT 1949": true, "impact 1950": false} {
		if titleHas("Impact (1949)", words) != want {
			t.Errorf("%q: want %v", words, want)
		}
	}
	if q := buildQuery(provider.Criteria{Title: "impact"}); q.Get("q") != "impact" {
		t.Errorf("query: %v", q)
	}
}

func TestDetails(t *testing.T) {
	load := func(body string) (provider.Item, error) {
		return New(&providertest.Transport{Answers: map[string]string{"https://www.loc.gov/item/2021604034/": body}}).Details(t.Context(), "2021604034")
	}
	item, err := load(detail)
	if err != nil {
		t.Fatal(err)
	}
	if len(item.Files) != 1 || item.Files[0].Size != 302763257 || item.Files[0].Title != "Cicada" || item.Files[0].URL != "https://tile.loc.gov/storage-services/x/1.mp4" {
		t.Errorf("files: %+v", item.Files)
	}
	if !strings.Contains(item.Rights.Statement, "not aware of any restrictions") {
		t.Errorf("statement lost: %+v", item.Rights)
	}
	if item, _ = load(strings.Replace(detail, `"canDownload":true`, `"canDownload":false`, 1)); len(item.Files) != 0 {
		t.Error("a file marked as not downloadable was offered")
	}
	if item, _ = load(strings.Replace(detail, `"download_restricted":false`, `"download_restricted":true`, 1)); item.Rights.Eligible {
		t.Error("a restricted resource was eligible")
	}
	for _, body := range []string{"", "<html>", `{"item":[]}`, `{}`} {
		if _, err := load(body); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
	if _, err := New(&providertest.Transport{}).Details(t.Context(), "../x"); !errors.Is(err, provider.ErrNotFound) {
		t.Error(err)
	}
}

func TestPublishers(t *testing.T) {
	got := publishers([]string{"Washington, D.C. : U.S. War Department : distributed by Office of War Information, c1944."})
	if !slices.Equal(got, []string{"U.S. War Department", "distributed by Office of War Information"}) {
		t.Errorf("%q", got)
	}
}
