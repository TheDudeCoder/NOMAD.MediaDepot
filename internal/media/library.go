package media

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

// ErrNotSaved means that a path is not something this application saved.
var ErrNotSaved = errors.New("not in the library")

// Title is a folder with files this application saved.
type Title struct {
	Path        string // relative to the media folder, with slashes
	Kind        provider.Kind
	Provider    string // the source's ID
	ItemID      string // the source's ID for the item
	Name        string
	Creator     string
	Director    string
	Narrator    string
	Year        int
	Description string
	Subjects    []string
	SourceURL   string
	RightsLabel string
	LicenseURL  string
	Added       time.Time // when its newest file was saved
	Files       []SavedFile
}

// SavedFile is one media file of a Title.
type SavedFile struct {
	Path string
	Name string
	Size int64
	URL  string // where it was downloaded from
}

// Size returns the bytes of all files.
func (t Title) Size() (n int64) {
	for _, f := range t.Files {
		n += f.Size
	}
	return n
}

// Library lists what is saved, by name. It reads the source.json files, so it
// does not depend on the download history, and ignores everything else.
func (d *Drive) Library() ([]Title, error) {
	root, err := d.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var titles []Title
	for _, top := range []string{"Movies", "Audio"} {
		entries, err := fs.ReadDir(root.FS(), top)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			t, _, err := readTitle(root, path.Join(top, entry.Name()))
			if err == nil && len(t.Files) > 0 {
				titles = append(titles, t)
			} else if err != nil && !errors.Is(err, ErrNotSaved) {
				return nil, err
			}
		}
	}
	slices.SortFunc(titles, func(a, b Title) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Path, b.Path))
	})
	return titles, nil
}

// SavedURLs returns the download addresses of all files in the library. They
// identify a file whichever source it came through, also without a checksum.
func (d *Drive) SavedURLs() (map[string]bool, error) {
	titles, err := d.Library()
	urls := map[string]bool{}
	for _, t := range titles {
		for _, f := range t.Files {
			if f.URL != "" {
				urls[f.URL] = true
			}
		}
	}
	return urls, err
}

// readTitle reads a folder's source.json and finds the listed files that still exist.
func readTitle(root *os.Root, dir string) (Title, source, error) {
	top, folder, _ := strings.Cut(dir, "/")
	if (top != "Movies" && top != "Audio") || !fs.ValidPath(dir) || folder == "" || strings.Contains(folder, "/") {
		return Title{}, source{}, ErrNotSaved
	}
	for _, name := range []string{top, dir} {
		if info, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
			return Title{}, source{}, ErrNotSaved
		} else if err != nil {
			return Title{}, source{}, err
		}
	}
	sourceName := path.Join(dir, "source.json")
	if info, err := root.Lstat(sourceName); err != nil || !info.Mode().IsRegular() {
		return Title{}, source{}, ErrNotSaved
	}
	r, err := root.Open(sourceName)
	if err != nil {
		logDamaged(sourceName, err)
		return Title{}, source{}, ErrNotSaved
	}
	s, ours, err := decodeSource(r, sourceName)
	if err != nil || !ours {
		return Title{}, source{}, errors.Join(err, ErrNotSaved)
	}
	t := Title{
		Path: dir, Kind: provider.Audio, Provider: s.Provider, ItemID: s.ItemID, Name: s.Title, Creator: s.Creator, Director: s.Director, Narrator: s.Narrator,
		Year: s.Year, Description: s.Description, Subjects: s.Subjects, SourceURL: s.URL, RightsLabel: s.RightsLabel, LicenseURL: s.LicenseURL,
	}
	if top == "Movies" {
		// The folder has the film's own name and year, also when the source holds several films.
		t.Kind = provider.Video
		if i := strings.LastIndex(folder, " ["); i > 0 {
			t.Name = folder[:i]
		}
	}
	for _, f := range s.Files {
		ext := strings.ToLower(path.Ext(f.SavedAs))
		if f.SavedAs != path.Base(f.SavedAs) || strings.ContainsAny(f.SavedAs, `/\`) || !(slices.Contains(provider.VideoExts, ext) || slices.Contains(provider.AudioExts, ext)) {
			continue
		}
		rel := path.Join(dir, f.SavedAs)
		if info, err := root.Lstat(rel); err == nil && info.Mode().IsRegular() {
			t.Files = append(t.Files, SavedFile{Path: rel, Name: strings.TrimSuffix(f.SavedAs, path.Ext(f.SavedAs)), Size: info.Size(), URL: f.URL})
			if f.SavedUTC.After(t.Added) {
				t.Added = f.SavedUTC
			}
		}
	}
	slices.SortFunc(t.Files, func(a, b SavedFile) int { return strings.Compare(a.Path, b.Path) })
	return t, s, nil
}

func (t Title) has(rel string) bool {
	return slices.ContainsFunc(t.Files, func(f SavedFile) bool { return f.Path == rel })
}

// Saved returns one title by its folder.
func (d *Drive) Saved(dir string) (Title, error) {
	root, err := d.open()
	if err != nil {
		return Title{}, err
	}
	defer root.Close()
	t, _, err := readTitle(root, dir)
	if err == nil && len(t.Files) == 0 {
		err = ErrNotSaved
	}
	return t, err
}

// OpenSaved opens a file from the library for playing.
func (d *Drive) OpenSaved(rel string) (*os.File, time.Time, error) {
	root, err := d.open()
	if err != nil {
		return nil, time.Time{}, err
	}
	defer root.Close()
	t, _, err := readTitle(root, path.Dir(rel))
	if err != nil {
		return nil, time.Time{}, err
	}
	if !t.has(rel) {
		return nil, time.Time{}, ErrNotSaved
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, time.Time{}, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, time.Time{}, err
	}
	return f, info.ModTime(), nil
}

// RemoveSaved permanently deletes a title's folder or one file of it, and
// returns the deleted media files. The information files go with the last media
// file. Anything else in the folder stays.
func (d *Drive) RemoveSaved(rel string) ([]string, error) {
	sidecars.Lock()
	defer sidecars.Unlock()
	d.publish.Lock()
	defer d.publish.Unlock()
	root, err := d.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()

	dir := rel
	if strings.Count(rel, "/") == 2 {
		dir = path.Dir(rel)
	}
	t, s, err := readTitle(root, dir)
	if err != nil {
		return nil, err
	}
	if dir != rel && !t.has(rel) {
		return nil, ErrNotSaved
	}
	var removed []string
	for _, f := range t.Files {
		if dir != rel && f.Path != rel {
			continue
		}
		if err := root.Remove(f.Path); err != nil {
			return removed, fmt.Errorf("delete a media file: %w", err)
		}
		removed = append(removed, f.Path)
	}
	if len(removed) < len(t.Files) {
		s.Files = slices.DeleteFunc(s.Files, func(f sourceFile) bool { return slices.Contains(removed, path.Join(dir, f.SavedAs)) })
		text, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return removed, err
		}
		return removed, replaceFile(root, path.Join(dir, "source.json"), append(text, '\n'))
	}
	for _, name := range []string{"movie.nfo", "attribution.txt", "source.json"} {
		if err := root.Remove(path.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, err
		}
	}
	_ = root.Remove(dir) // fails if the user or Jellyfin put something else there
	return removed, nil
}
