package media

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

const generator = "Media Depot"

var sidecars sync.Mutex // several tracks of one album can finish together

type sourceFile struct {
	ID       string    `json:"fileId"`
	SavedAs  string    `json:"savedAs"`
	Title    string    `json:"title"`
	Format   string    `json:"format,omitempty"`
	Size     int64     `json:"size,omitempty"`
	SHA1     string    `json:"sha1,omitempty"`
	URL      string    `json:"downloadUrl"`
	SavedUTC time.Time `json:"savedUtc"`
}

type source struct {
	Generator   string       `json:"generator"`
	Provider    string       `json:"provider"`
	ItemID      string       `json:"itemId"`
	URL         string       `json:"sourceUrl"`
	Title       string       `json:"title"`
	Creator     string       `json:"creator,omitempty"`
	Director    string       `json:"director,omitempty"`
	Narrator    string       `json:"narrator,omitempty"`
	Year        int          `json:"year,omitempty"`
	Description string       `json:"description,omitempty"`
	Subjects    []string     `json:"subjects,omitempty"`
	RightsLabel string       `json:"rightsLabel"`
	RightsBasis string       `json:"rightsBasis"`
	LicenseURL  string       `json:"licenseUrl"`
	Statement   string       `json:"rightsStatement,omitempty"`
	Caution     string       `json:"rightsCaution,omitempty"`
	Files       []sourceFile `json:"files"`
}

// WriteSidecars saves source.json, attribution.txt and, for films, movie.nfo
// next to a downloaded file. Files a user created or edited are left alone.
func (d *Drive) WriteSidecars(item provider.Item, f provider.File, rel string) error {
	sidecars.Lock()
	defer sidecars.Unlock()
	dir := path.Dir(rel)

	s := source{
		Generator: generator, Provider: item.ProviderID, ItemID: item.ID, URL: item.SourceURL, Title: item.Title,
		Creator: item.Creator, Director: item.Director, Narrator: item.Narrator, Year: item.Year, Description: item.Description,
		Subjects: item.Subjects, RightsLabel: item.Rights.Label, RightsBasis: item.Rights.Reason, LicenseURL: item.Rights.LicenseURL,
		Statement: item.Rights.Statement, Caution: item.Rights.Caution,
	}
	sourceName := path.Join(dir, "source.json")
	existing, _, err := d.Find(sourceName)
	if err != nil {
		return err
	}
	ours := true
	if existing != "" {
		var old source
		old, ours, err = d.readSource(existing)
		if err != nil {
			return err
		}
		for _, o := range old.Files {
			if o.ID != f.ID {
				s.Files = append(s.Files, o)
			}
		}
	}
	s.Files = append(s.Files, sourceFile{
		ID: f.ID, SavedAs: path.Base(rel), Title: f.Title, Format: f.Format, Size: f.Size, SHA1: f.SHA1, URL: f.URL,
		SavedUTC: time.Now().UTC().Truncate(time.Second),
	})
	text, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if ours {
		if err := d.writeFile(sourceName, append(text, '\n'), true); err != nil {
			return err
		}
	}
	if err := d.writeFile(path.Join(dir, "attribution.txt"), []byte(attribution(item)), false); err != nil {
		return err
	}
	if item.Kind != provider.Video {
		return nil
	}
	nfo, err := movieNFO(item, f)
	if err != nil {
		return err
	}
	return d.writeFile(path.Join(dir, "movie.nfo"), nfo, false)
}

func (d *Drive) readSource(rel string) (s source, ours bool, err error) {
	r, err := d.Read(rel)
	if err != nil {
		return s, false, err
	}
	return decodeSource(r, rel)
}

// damaged holds the information files that were logged as unreadable, so that each is logged once.
var damaged sync.Map

func logDamaged(rel string, err error) {
	if _, logged := damaged.LoadOrStore(rel, true); !logged {
		slog.Warn("An information file cannot be read, so its title is missing in the Library", "event", event.SourceFileDamaged, "path", rel, "error", err)
	}
}

// decodeSource reads the source.json at rel, reporting whether this application wrote it, and closes r.
func decodeSource(r io.ReadCloser, rel string) (s source, ours bool, err error) {
	defer r.Close()
	err = json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&s)
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &kind) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		logDamaged(rel, err)
		return source{}, false, nil // not written by us
	}
	if err == nil {
		damaged.Delete(rel)
	}
	return s, s.Generator == generator, err
}

func attribution(item provider.Item) string {
	var b strings.Builder
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "%s: %s\n", name, value)
		}
	}
	line("Title", item.Title)
	line("Creator", item.Creator)
	line("Read by", item.Narrator)
	line("Source", item.SourceURL)
	line("License label", item.Rights.Label)
	line("License", item.Rights.LicenseURL)
	line("Basis", item.Rights.Reason)
	line("Rights statement", item.Rights.Statement)
	b.WriteString("\nSaved by " + generator + ". Rights information came with the item and is not guaranteed to be accurate.\n")
	return b.String()
}

type movie struct {
	XMLName  xml.Name `xml:"movie"`
	Title    string   `xml:"title"`
	Plot     string   `xml:"plot,omitempty"`
	Year     int      `xml:"year,omitempty"`
	Genres   []string `xml:"genre,omitempty"`
	Director string   `xml:"director,omitempty"`
}

func movieNFO(item provider.Item, f provider.File) ([]byte, error) {
	// encoding/xml escapes markup and replaces characters XML cannot hold.
	body, err := xml.MarshalIndent(movie{
		Title: MovieTitle(item, f), Plot: item.Description, Year: item.Year, Genres: item.Subjects, Director: item.Director,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`+"\n"), append(body, '\n')...), nil
}
