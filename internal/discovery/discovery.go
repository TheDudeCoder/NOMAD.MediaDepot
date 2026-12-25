// Package discovery searches providers and picks sensible files.
package discovery

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	searchTimeout  = 60 * time.Second // loc.gov can need 20 seconds
	detailsTimeout = 60 * time.Second
	searchAge      = 5 * time.Minute
	// detailsAge bounds how old rights information may be when a batch is
	// queued. It is fetched again when each download starts.
	detailsAge = 2 * time.Minute
	cacheSize  = 40
)

// Service is safe for concurrent use.
type Service struct {
	providers []provider.Provider
	pages     cache[pageKey, provider.Page]
	items     cache[Ref, provider.Item]
}

type pageKey struct {
	provider string
	criteria provider.Criteria
}

// Ref identifies an item.
type Ref struct{ ProviderID, ItemID string }

// New returns a service for the given providers.
func New(providers []provider.Provider) *Service {
	return &Service{providers: providers}
}

// Providers lists the enabled providers.
func (s *Service) Providers(settings store.Settings) []provider.Info {
	var infos []provider.Info
	for _, p := range s.providers {
		if info := p.Info(); !slices.Contains(settings.DisabledProviders, info.ID) {
			infos = append(infos, info)
		}
	}
	return infos
}

func (s *Service) find(id string) provider.Provider {
	i := slices.IndexFunc(s.providers, func(p provider.Provider) bool { return p.Info().ID == id })
	if i < 0 {
		return nil
	}
	return s.providers[i]
}

// Search asks one provider for one page.
func (s *Service) Search(ctx context.Context, providerID string, c provider.Criteria) (provider.Page, error) {
	p := s.find(providerID)
	if p == nil {
		return provider.Page{}, provider.ErrNotFound
	}
	return s.pages.get(pageKey{providerID, c}, searchAge, func() (provider.Page, error) {
		ctx, cancel := context.WithTimeout(ctx, searchTimeout)
		defer cancel()
		return p.Search(ctx, c)
	})
}

// Result is the outcome of looking up one item.
type Result struct {
	Ref  Ref
	Item provider.Item
	Err  error
}

// Details looks up several items at once, a few at a time, in the given order.
func (s *Service) Details(ctx context.Context, refs []Ref) []Result {
	ctx, cancel := context.WithTimeout(ctx, detailsTimeout)
	defer cancel()
	results := make([]Result, len(refs))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, ref := range refs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			results[i].Ref = ref
			p := s.find(ref.ProviderID)
			if p == nil {
				results[i].Err = provider.ErrNotFound
				return
			}
			results[i].Item, results[i].Err = s.items.get(ref, detailsAge, func() (provider.Item, error) { return p.Details(ctx, ref.ItemID) })
		})
	}
	wg.Wait()
	return results
}

// Recommend picks one format per recording: the main film of a video item, or
// every track of an audio item.
func Recommend(item provider.Item, settings store.Settings) map[string]bool {
	preferred := settings.VideoFormat
	if item.Kind == provider.Audio {
		preferred = settings.AudioFormat
	}
	better := func(a, b provider.File) int {
		if (a.Ext == preferred) != (b.Ext == preferred) {
			if a.Ext == preferred {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(a.Height, b.Height), cmp.Compare(a.Size, b.Size))
	}
	best := map[string]provider.File{}
	for _, f := range item.Files {
		if current, ok := best[f.Group]; !ok || better(f, current) > 0 {
			best[f.Group] = f
		}
	}
	chosen := map[string]bool{}
	var main provider.File
	for _, f := range best {
		if item.Kind == provider.Audio {
			chosen[f.ID] = true
		} else if main.ID == "" || cmp.Or(cmp.Compare(f.Seconds, main.Seconds), cmp.Compare(f.Size, main.Size), cmp.Compare(main.ID, f.ID)) > 0 {
			main = f
		}
	}
	if main.ID != "" {
		chosen[main.ID] = true
	}
	return chosen
}

// cache is a small time-limited cache. Failures are not kept.
type cache[K comparable, V any] struct {
	mu      sync.Mutex
	entries map[K]entry[V]
}

type entry[V any] struct {
	value V
	at    time.Time
}

func (c *cache[K, V]) get(key K, maxAge time.Duration, load func() (V, error)) (V, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	c.mu.Unlock()
	if ok && time.Since(e.at) < maxAge {
		return e.value, nil
	}
	value, err := load()
	if err != nil {
		return value, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[K]entry[V]{}
	}
	for len(c.entries) >= cacheSize {
		var oldest K
		var at time.Time
		for k, e := range c.entries {
			if at.IsZero() || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = entry[V]{value, time.Now()}
	return value, nil
}
