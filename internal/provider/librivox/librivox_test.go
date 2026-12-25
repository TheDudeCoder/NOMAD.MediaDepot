package librivox

import (
	"errors"
	"strings"
	"testing"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/archive"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/providertest"
)

const (
	record = `{"metadata":{"identifier":"sherlock_librivox","mediatype":"audio","year":"2012","title":"Sherlock","call_number":"4135","collection":["librivoxaudio"],
		"licenseurl":"http://creativecommons.org/licenses/publicdomain/"},"files":[
		{"name":"sh_01.mp3","source":"original","size":"20","track":"1/2"},{"name":"sh_01_64kb.mp3","source":"derivative","original":"sh_01.mp3","size":"10"},
		{"name":"sh_02.mp3","source":"original","size":"20"}]}`
	catalogURL = "https://librivox.org/api/feed/audiobooks/?format=json&extended=1&id=4135"
	catalog    = `{"books":[{"url_iarchive":"https://www.archive.org/details/sherlock_librivox","url_librivox":"https://librivox.org/sherlock/","sections":[
		{"title":"01 - Scandal","listen_url":"https://www.archive.org/download/sherlock_librivox/sh_01_64kb.mp3","readers":[{"display_name":"Ruth"}]},
		{"title":"League","listen_url":"https://www.archive.org/download/sherlock_librivox/sh_02_64kb.mp3","readers":[{"display_name":"Ruth"},{"display_name":"Sam"}]}]}]}`
)

func newProvider(answers map[string]string) (*Provider, *providertest.Transport) {
	t := &providertest.Transport{Answers: answers}
	return New(t, archive.New(t)), t
}

func TestDetailsUsesCatalog(t *testing.T) {
	p, _ := newProvider(map[string]string{"https://archive.org/metadata/sherlock_librivox": record, catalogURL: catalog})
	item, err := p.Details(t.Context(), "sherlock_librivox")
	if err != nil {
		t.Fatal(err)
	}
	if item.ProviderID != ID || !item.Rights.Eligible || item.Rights.Caution != "" || item.Narrator != "Ruth; Sam" || item.SourceURL != "https://librivox.org/sherlock/" || len(item.Files) != 3 {
		t.Errorf("item: %+v", item)
	}
	if f := item.Files[2]; f.Title != "League" || f.Track != 2 {
		t.Errorf("second chapter: %+v", f)
	}
	// Both providers name the file identically, so it is never downloaded twice.
	if item.Files[0].Canonical != "internet-archive:sherlock_librivox/sh_01.mp3" {
		t.Errorf("canonical: %s", item.Files[0].Canonical)
	}
}

func TestDetailsWithoutUsableCatalog(t *testing.T) {
	for name, body := range map[string]string{
		"broken": "<html>", "missing": `{"error":"x"}`, "other book": strings.Replace(catalog, "details/sherlock_librivox", "details/other", 1),
	} {
		p, _ := newProvider(map[string]string{"https://archive.org/metadata/sherlock_librivox": record, catalogURL: body})
		item, err := p.Details(t.Context(), "sherlock_librivox")
		if err != nil || len(item.Files) != 3 || item.Narrator != "" {
			t.Errorf("%s: %+v, %v", name, item, err)
		}
	}
}

func TestRejectsOtherItems(t *testing.T) {
	p, _ := newProvider(map[string]string{"https://archive.org/metadata/sherlock_librivox": strings.Replace(record, "librivoxaudio", "other", 1)})
	if _, err := p.Details(t.Context(), "sherlock_librivox"); !errors.Is(err, provider.ErrNotFound) {
		t.Error(err)
	}
}

func TestSearchStaysInCollection(t *testing.T) {
	p, transport := newProvider(map[string]string{"https://archive.org/advancedsearch.php": `{"response":{"numFound":1,"docs":[
		{"identifier":"b","mediatype":"audio","collection":["librivoxaudio"]}]}}`})
	page, err := p.Search(t.Context(), provider.Criteria{Keywords: "x", PageSize: 10, PageNumber: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ProviderID != ID || page.Items[0].BetterProvider != "" {
		t.Fatalf("%+v, %v", page, err)
	}
	if q := transport.Seen[0].URL.Query().Get("q"); !strings.HasPrefix(q, "mediatype:(audio) AND collection:librivoxaudio AND ") {
		t.Error(q)
	}
}
