package archive

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/providertest"
)

const pd = `"licenseurl":"http://creativecommons.org/publicdomain/mark/1.0/"`

func TestBuildQuery(t *testing.T) {
	q := buildQuery(provider.Criteria{
		Keywords: `film noir") OR mediatype:(texts`, Genre: "crime", Kind: provider.Video, YearFrom: 1940, YearTo: 1959,
		MinRating: 3.5, MinReviews: 2, DownloadableOnly: true, Sort: provider.ByRating, PageSize: 24, PageNumber: 3,
	}, "")
	want := `mediatype:(movies) AND ("film" AND "noir" AND "OR" AND "mediatype" AND "texts") AND subject:("crime") AND year:[1940 TO 1959]` +
		` AND avg_rating:[3.5 TO *] AND num_reviews:[2 TO *] AND NOT access-restricted-item:true` +
		` AND licenseurl:(*publicdomain* OR *licenses\/by\/* OR *licenses\/by-sa\/*)`
	if got := q.Get("q"); got != want {
		t.Errorf("query:\n got %s\nwant %s", got, want)
	}
	if q.Get("rows") != "24" || q.Get("page") != "3" || !slices.Equal(q["sort[]"], []string{"avg_rating desc", "num_reviews desc", "identifier asc"}) {
		t.Errorf("paging or sorting: %v", q)
	}
	q = buildQuery(provider.Criteria{Keywords: "x", MinRating: 4, IncludeUnrated: true, YearFrom: 1950}, "")
	if got := q.Get("q"); !strings.Contains(got, "(avg_rating:[4 TO *] OR (*:* AND NOT avg_rating:[* TO *]))") || !strings.Contains(got, "year:[1950 TO 9999]") {
		t.Errorf("unrated or open year range: %s", got)
	}
}

func search(t *testing.T, docs string, found string, c provider.Criteria) (provider.Page, error) {
	t.Helper()
	p := New(&providertest.Transport{Answers: map[string]string{
		"https://archive.org/advancedsearch.php": `{"response":{"numFound":` + found + `,"docs":[` + docs + `]}}`,
	}})
	return p.Search(t.Context(), c)
}

func TestSearchMapsRights(t *testing.T) {
	page, err := search(t, strings.Join([]string{
		`{"identifier":"good","mediatype":"movies","title":"Good","year":1948,"avg_rating":4.5,"num_reviews":3,"subject":"noir; crime",` + pd + `}`,
		`{"identifier":"unknown","mediatype":"movies","title":["Listed"]}`,
		`{"identifier":"nc","mediatype":"movies","licenseurl":"http://creativecommons.org/licenses/by-nc/3.0/"}`,
		`{"identifier":"locked","mediatype":"movies","access-restricted-item":"true",` + pd + `}`,
		`{"identifier":"stream","mediatype":"audio","collection":["stream_only"],` + pd + `}`,
		`{"identifier":"band","mediatype":"audio","collection":["etree"],` + pd + `}`,
		`{"identifier":"song","mediatype":"audio","subject":["Folk songs"],` + pd + `}`,
		`{"identifier":"book","mediatype":"audio","collection":["librivoxaudio"],` + pd + `}`,
		`{"identifier":"../evil","mediatype":"movies",` + pd + `}`,
		`{"identifier":"text","mediatype":"texts",` + pd + `}`,
	}, ","), "100", provider.Criteria{PageSize: 10, PageNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, item := range page.Items {
		labels[item.ID] = item.Rights.Label
		if item.Rights.Eligible != (item.ID == "good" || item.ID == "book") {
			t.Errorf("%s: %+v", item.ID, item.Rights)
		}
	}
	if len(page.Items) != 8 || page.Examined != 10 || page.Total != 100 || !page.HasMore {
		t.Errorf("page: %d items, %+v, labels %v", len(page.Items), page.HasMore, labels)
	}
	good := page.Items[0]
	if good.Year != 1948 || good.Rating != 4.5 || good.Reviews != 3 || !slices.Equal(good.Subjects, []string{"noir", "crime"}) {
		t.Errorf("fields: %+v", good)
	}
	if page.Items[1].Title != "Listed" || page.Items[1].Reviews != 0 {
		t.Errorf("list title or missing rating: %+v", page.Items[1])
	}
	if page.Items[7].BetterProvider != "librivox" {
		t.Error("LibriVox recording not recognized")
	}
}

func TestSearchPaging(t *testing.T) {
	for _, tc := range []struct {
		found      string
		size, page int
		more       bool
	}{{"25", 25, 1, false}, {"26", 25, 1, true}, {"99999", 100, 99, true}, {"99999", 100, 100, false}} {
		page, err := search(t, "", tc.found, provider.Criteria{PageSize: tc.size, PageNumber: tc.page})
		if err != nil || page.HasMore != tc.more {
			t.Errorf("%+v: more=%v err=%v", tc, page.HasMore, err)
		}
	}
	p := New(&providertest.Transport{})
	if page, err := p.Search(t.Context(), provider.Criteria{PageSize: 100, PageNumber: 101}); err != nil || page.HasMore {
		t.Errorf("beyond the result window: %+v, %v", page, err)
	}
}

func TestMalformedAnswers(t *testing.T) {
	for _, body := range []string{"", "<html>", "[]", "{}", `{"response":{"docs":"x"}}`} {
		p := New(&providertest.Transport{Answers: map[string]string{"https://archive.org/": body}})
		if _, err := p.Search(t.Context(), provider.Criteria{PageSize: 10, PageNumber: 1}); err == nil {
			t.Errorf("search accepted %q", body)
		}
		if _, err := p.Details(t.Context(), "x"); err == nil {
			t.Errorf("details accepted %q", body)
		}
	}
}

func details(t *testing.T, id, body string) (provider.Item, error) {
	t.Helper()
	return New(&providertest.Transport{Answers: map[string]string{"https://archive.org/metadata/" + id: body}}).Details(t.Context(), id)
}

func TestDetailsFiles(t *testing.T) {
	sha := strings.Repeat("Ab", 20)
	item, err := details(t, "film", `{"metadata":{"identifier":"film","mediatype":"movies","title":"Film",`+pd+`},"files":[
		{"name":"film.mpg","source":"original","format":"MPEG2","size":"900"},
		{"name":"film.mp4","source":"derivative","original":"film.mpg","format":"h.264","size":"500","sha1":"`+sha+`","length":"1837.39","height":"480"},
		{"name":"film_512kb.mp4","source":"derivative","original":"film.mpg","format":"512Kb MPEG4","size":"300","length":"30:37"},
		{"name":"part 2/é#.mp4","source":"original","title":"Second"},
		{"name":"private.mp4","private":"true"},
		{"name":"nc.mp4","licenseurl":"http://creativecommons.org/licenses/by-nc/3.0/"},
		{"name":"reserved.mp4","rights":"All rights reserved"},
		{"name":"../escape.mp4"},
		{"name":"sound.mp3"},{"name":"film_meta.xml","source":"metadata"},{"name":"x.exe"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range item.Files {
		ids = append(ids, f.ID)
	}
	if !slices.Equal(ids, []string{"film.mp4", "film_512kb.mp4", "part 2/é#.mp4"}) {
		t.Fatalf("files: %q", ids)
	}
	f := item.Files[0]
	if f.Group != "film.mpg" || item.Files[1].Group != "film.mpg" || f.Size != 500 || f.SHA1 != strings.ToLower(sha) || f.Seconds != 1837.39 || f.Height != 480 {
		t.Errorf("first file: %+v", f)
	}
	if item.Files[1].Seconds != 1837 || item.Files[2].Size != 0 {
		t.Errorf("clock duration or unknown size: %+v", item.Files[1:])
	}
	if got := item.Files[2].URL; got != "https://archive.org/download/film/part%202/%C3%A9%23.mp4" {
		t.Errorf("URL: %s", got)
	}
}

func TestDetailsRefusals(t *testing.T) {
	for name, body := range map[string]string{
		"dark":        `{"is_dark":true,"metadata":{"identifier":"x","mediatype":"movies",` + pd + `},"files":[{"name":"a.mp4"}]}`,
		"no download": `{"nodownload":true,"metadata":{"identifier":"x","mediatype":"movies",` + pd + `},"files":[{"name":"a.mp4"}]}`,
		"no license":  `{"metadata":{"identifier":"x","mediatype":"movies"},"files":[{"name":"a.mp4"}]}`,
	} {
		item, err := details(t, "x", body)
		if err != nil || item.Rights.Eligible || len(item.Files) > 0 {
			t.Errorf("%s: %+v, %v", name, item, err)
		}
	}
	for _, id := range []string{"", "../x", "a/b", "a?b", "x y"} {
		if _, err := details(t, id, `{}`); !errors.Is(err, provider.ErrNotFound) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	// The Archive answers {} for unknown items.
	if _, err := details(t, "x", `{}`); !errors.Is(err, provider.ErrNotFound) {
		t.Error(err)
	}
}
