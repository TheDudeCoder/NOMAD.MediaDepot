// Package librivox adapts LibriVox audiobooks.
//
// LibriVox stores its recordings at the Internet Archive. Its own catalog can
// only match the beginning of a title, so discovery uses the Archive's index of
// the official LibriVox collection. The LibriVox catalog then supplies the
// book's page, readers and chapter names, matched by LibriVox's own book ID.
package librivox

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider/archive"
)

// ID is the stable provider identifier.
const ID = "librivox"

var bookID = regexp.MustCompile(`^[0-9]{1,8}$`)

// Provider is LibriVox.
type Provider struct {
	archive *archive.Provider
	catalog *provider.Client
	base    string
}

// New returns the provider. Files and rights come through store.
func New(transport http.RoundTripper, store *archive.Provider) *Provider {
	return &Provider{
		archive: store,
		catalog: provider.NewClient(transport, 500*time.Millisecond, 8, "librivox.org"),
		base:    "https://librivox.org",
	}
}

// Info implements provider.Provider.
func (p *Provider) Info() provider.Info {
	info := p.archive.Info()
	info.ID, info.Name = ID, "LibriVox"
	info.About = "Public-domain audiobooks read by volunteers."
	info.Kinds = []provider.Kind{provider.Audio}
	info.YearNote = "The year of the recording, not of the book."
	return info
}

// Open implements provider.Provider.
func (p *Provider) Open(ctx context.Context, f provider.File, header http.Header) (*http.Response, error) {
	return p.archive.Open(ctx, f, header)
}

// Search implements provider.Provider.
func (p *Provider) Search(ctx context.Context, c provider.Criteria) (provider.Page, error) {
	if c.Kind == provider.Video {
		return provider.Page{}, nil
	}
	c.Kind = provider.Audio
	page, err := p.archive.SearchWith(ctx, c, "collection:librivoxaudio")
	for i := range page.Items {
		claim(&page.Items[i])
	}
	return page, err
}

func claim(item *provider.Item) {
	item.ProviderID, item.BetterProvider = ID, ""
	if item.Rights.Eligible {
		// A recent date is normal here: it is the recording's, and volunteers give those up.
		item.Rights.Caution = ""
		item.Rights.Reason = "LibriVox records books that are in the public domain in the United States, and its volunteers release the recordings too. The book can still be protected in other countries."
	}
}

type book struct {
	ArchiveURL string `json:"url_iarchive"`
	PageURL    string `json:"url_librivox"`
	Sections   []struct {
		Title     string `json:"title"`
		ListenURL string `json:"listen_url"`
		Readers   []struct {
			Name string `json:"display_name"`
		} `json:"readers"`
	} `json:"sections"`
}

// Details implements provider.Provider.
func (p *Provider) Details(ctx context.Context, itemID string) (provider.Item, error) {
	item, callNumber, err := p.archive.DetailsWithCallNumber(ctx, itemID)
	if err != nil {
		return provider.Item{}, err
	}
	if item.BetterProvider != ID {
		return provider.Item{}, provider.ErrNotFound
	}
	claim(&item)
	// The catalog adds names only. Rights and files stand without it, so an
	// outage there does not block a download.
	if err := p.enrich(ctx, &item, callNumber); err != nil {
		slog.WarnContext(ctx, "LibriVox catalog unavailable, using Internet Archive names", "event", event.NamesUnavailable, "item", itemID, "error", err)
	}
	return item, nil
}

func (p *Provider) enrich(ctx context.Context, item *provider.Item, callNumber string) error {
	if !bookID.MatchString(callNumber) {
		return nil
	}
	body, err := p.catalog.Metadata(ctx, p.base+"/api/feed/audiobooks/?format=json&extended=1&id="+callNumber)
	if err != nil {
		return err
	}
	var answer struct {
		Books []book `json:"books"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return err
	}
	// Trust the record only if it points back to this very recording.
	if len(answer.Books) != 1 || path.Base(strings.TrimRight(answer.Books[0].ArchiveURL, "/")) != item.ID {
		return nil
	}
	b := answer.Books[0]
	if strings.HasPrefix(b.PageURL, "https://librivox.org/") {
		item.SourceURL = b.PageURL
	}

	var readers []string
	for n, s := range b.Sections {
		for _, r := range s.Readers {
			if name := provider.PlainText(r.Name, 100); name != "" && !slices.Contains(readers, name) {
				readers = append(readers, name)
			}
		}
		stem := strings.TrimSuffix(path.Base(s.ListenURL), "_64kb.mp3")
		title := provider.PlainText(s.Title, 200)
		for i := range item.Files {
			f := &item.Files[i]
			if title != "" && strings.TrimSuffix(path.Base(f.Group), path.Ext(f.Group)) == stem {
				f.Title = title
				if f.Track == 0 {
					f.Track = n + 1
				}
			}
		}
	}
	item.Narrator = strings.Join(readers, "; ")
	return nil
}
