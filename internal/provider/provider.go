// Package provider defines what a content source must offer, plus the rights
// rules and guarded HTTP access that all sources share.
//
// To add a source, implement Provider in a new sub-package and add it to the
// list in cmd/media-depot/main.go. Nothing else needs to change.
package provider

import (
	"context"
	"errors"
	"net/http"
)

// ErrNotFound reports that a source does not have the requested item.
var ErrNotFound = errors.New("not found at the source")

// Kind is the broad type of an item.
type Kind string

// The supported kinds of media.
const (
	Video Kind = "video"
	Audio Kind = "audio"
)

// Provider is a source of media.
type Provider interface {
	Info() Info
	// Search finds items by metadata only. Results carry no files.
	Search(ctx context.Context, c Criteria) (Page, error)
	// Details fetches an item's current metadata, rights and downloadable files.
	// It returns ErrNotFound when the item does not exist.
	Details(ctx context.Context, itemID string) (Item, error)
	// Open starts a download of one of the item's files, following approved
	// redirects only. The caller closes the response body.
	Open(ctx context.Context, f File, header http.Header) (*http.Response, error)
}

// Info describes a provider to the rest of the application.
type Info struct {
	// ID is stored with every download, so it must never change.
	ID    string
	Name  string
	About string
	Kinds []Kind
	// ImageHosts are the origins browsers may load thumbnails from.
	ImageHosts []string
	// HasRatings reports whether visitor ratings and review counts exist.
	HasRatings bool
	RatingNote string
	YearNote   string
}

// Supports reports whether the provider has media of kind k. An empty kind means any.
func (i Info) Supports(k Kind) bool {
	for _, kind := range i.Kinds {
		if k == "" || k == kind {
			return true
		}
	}
	return false
}

// Sort is a result order.
type Sort string

// The supported orders. Providers fall back to relevance for ones they lack.
const (
	ByRelevance  Sort = "relevance"
	ByRating     Sort = "rating"
	ByNewest     Sort = "newest"
	ByOldest     Sort = "oldest"
	ByPopularity Sort = "popularity"
)

// Criteria is a search request. It is comparable so it can be a cache key.
type Criteria struct {
	Keywords string
	Kind     Kind
	Genre    string
	// Title holds words that the title must contain.
	Title            string
	YearFrom, YearTo int
	MinRating        float64
	MinReviews       int
	IncludeUnrated   bool
	DownloadableOnly bool
	Sort             Sort
	PageSize         int
	// PageNumber counts from 1.
	PageNumber int
}

// Page is one page of results.
type Page struct {
	Items []Item
	// Examined counts the items looked at, including those filtered out.
	Examined int
	// Total is the source's own count, which can be approximate. Zero if unknown.
	Total   int
	HasMore bool
}

// Item is a title: a film, a radio series, an audiobook.
type Item struct {
	ProviderID   string
	ID           string
	Title        string
	Kind         Kind
	Description  string
	Year         int
	Creator      string
	Director     string
	Narrator     string
	Subjects     []string
	SourceURL    string
	ThumbnailURL string
	Rating       float64
	Reviews      int
	Rights       Rights
	Files        []File
	// BetterProvider names a more specialized provider that offers this same
	// item. Its copy is shown instead when both providers are searched.
	BetterProvider string
}

// File is a downloadable file of an item.
type File struct {
	// ID identifies the file within its item.
	ID string
	// Canonical identifies the file across providers, preventing double downloads.
	Canonical string
	// Group links files that hold the same recording in different formats.
	Group string
	Title string
	// Ext is the lower-case file extension including the dot.
	Ext    string
	Format string
	// Size in bytes, or zero if the source does not say.
	Size int64
	// SHA1 is the source's checksum in lower-case hex, or empty.
	SHA1    string
	Seconds float64
	Height  int
	Track   int
	URL     string
}

// VideoExts and AudioExts list the formats that may be saved.
var (
	VideoExts = []string{".mp4", ".m4v", ".webm"}
	AudioExts = []string{".mp3", ".m4a", ".ogg", ".opus", ".flac", ".wav"}
)
