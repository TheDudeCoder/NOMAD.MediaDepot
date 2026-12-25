package discovery

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

func TestRecommend(t *testing.T) {
	files := []provider.File{
		{ID: "big.webm", Group: "a", Ext: ".webm", Size: 900, Seconds: 100}, {ID: "small.mp4", Group: "a", Ext: ".mp4", Size: 100, Height: 240, Seconds: 100},
		{ID: "good.mp4", Group: "a", Ext: ".mp4", Size: 90, Height: 480, Seconds: 100}, {ID: "trailer.mp4", Group: "b", Ext: ".mp4", Size: 9999, Seconds: 5},
	}
	got := Recommend(provider.Item{Kind: provider.Video, Files: files}, store.DefaultSettings())
	if len(got) != 1 || !got["good.mp4"] {
		t.Errorf("video: %v", got)
	}
	got = Recommend(provider.Item{Kind: provider.Audio, Files: []provider.File{
		{ID: "1.mp3", Group: "1", Ext: ".mp3", Size: 2}, {ID: "1_64.mp3", Group: "1", Ext: ".mp3", Size: 1}, {ID: "1.flac", Group: "1", Ext: ".flac", Size: 9}, {ID: "2.ogg", Group: "2", Ext: ".ogg"},
	}}, store.DefaultSettings())
	if len(got) != 2 || !got["1.mp3"] || !got["2.ogg"] {
		t.Errorf("audio: %v", got)
	}
	if got := Recommend(provider.Item{}, store.DefaultSettings()); len(got) != 0 {
		t.Errorf("nothing: %v", got)
	}
}

type counter struct {
	calls int
	err   error
}

func (*counter) Info() provider.Info { return provider.Info{ID: "p"} }
func (c *counter) Search(context.Context, provider.Criteria) (provider.Page, error) {
	c.calls++
	return provider.Page{}, c.err
}
func (*counter) Details(context.Context, string) (provider.Item, error) {
	return provider.Item{}, nil
}
func (*counter) Open(context.Context, provider.File, http.Header) (*http.Response, error) {
	return nil, errors.New("unused")
}

func TestSearchCache(t *testing.T) {
	c := &counter{err: errors.New("down")}
	s := New([]provider.Provider{c})
	for range 2 {
		if _, err := s.Search(t.Context(), "p", provider.Criteria{}); err == nil {
			t.Error("lost an error")
		}
	}
	c.err = nil
	for i := range 200 {
		for range 2 {
			if _, err := s.Search(t.Context(), "p", provider.Criteria{PageNumber: i}); err != nil {
				t.Error(err)
			}
		}
	}
	if c.calls != 202 {
		t.Errorf("%d calls: failures must not be cached, successes must", c.calls)
	}
	if len(s.pages.entries) > cacheSize {
		t.Errorf("cache grew to %d", len(s.pages.entries))
	}
}
