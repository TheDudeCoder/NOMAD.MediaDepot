package media

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

const (
	maxTitleBytes = 90
	maxIDBytes    = 60
)

// PathFor chooses folder and file names that Jellyfin understands.
func PathFor(item provider.Item, f provider.File) string {
	id := SafeName(item.ID, maxIDBytes)
	if item.Kind == provider.Audio {
		name := SafeName(withoutTrack(f.Title, f.Track), maxTitleBytes) + f.Ext
		if f.Track > 0 {
			name = fmt.Sprintf("%02d - %s", f.Track, name)
		}
		return path.Join("Audio", SafeName(item.Title, maxTitleBytes)+" ["+id+"]", name)
	}

	name := SafeName(MovieTitle(item, f), maxTitleBytes)
	if item.Year > 0 {
		name += fmt.Sprintf(" (%d)", item.Year)
	}
	if severalFilms(item) {
		// Unrelated films in one source item each get their own movie folder.
		id += "-" + shortHash(f.Group)
	}
	return path.Join("Movies", name+" ["+id+"]", name+f.Ext)
}

// Alternative returns another name for a file whose first choice is taken.
func Alternative(rel, fileID string) string {
	ext := path.Ext(rel)
	return strings.TrimSuffix(rel, ext) + " - " + shortHash(fileID) + ext
}

// MovieTitle returns the film's own title when an item holds several films.
func MovieTitle(item provider.Item, f provider.File) string {
	if severalFilms(item) {
		return f.Title
	}
	return item.Title
}

func severalFilms(item provider.Item) bool {
	return slices.ContainsFunc(item.Files, func(f provider.File) bool { return f.Group != item.Files[0].Group })
}

// withoutTrack drops a number the title repeats, as in "01 - A Scandal in Bohemia".
func withoutTrack(title string, track int) string {
	rest := strings.TrimLeft(title, "0123456789")
	n, err := strconv.Atoi(title[:len(title)-len(rest)])
	rest = strings.TrimLeft(rest, " -._:")
	if err != nil || n != track || rest == "" {
		return title
	}
	return rest
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

var reservedNames = []string{"CON", "PRN", "AUX", "NUL", "COM", "LPT"}

// SafeName turns untrusted text into one path segment that is valid on ext4, NTFS and exFAT.
func SafeName(text string, maxBytes int) string {
	var b strings.Builder
	space := true // drops leading spaces
	for _, r := range text {
		if !unicode.IsPrint(r) || r == utf8.RuneError || strings.ContainsRune(`<>:"/\|?*`, r) {
			r = ' '
		}
		if r == ' ' && space {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		space = r == ' '
		b.WriteRune(r)
	}
	name := strings.Trim(b.String(), " .")
	if name == "" {
		return "Untitled"
	}
	stem, _, _ := strings.Cut(name, ".")
	stem = strings.ToUpper(strings.TrimRight(strings.TrimSpace(stem), "0123456789"))
	if slices.Contains(reservedNames, stem) {
		return "_" + name
	}
	return name
}
