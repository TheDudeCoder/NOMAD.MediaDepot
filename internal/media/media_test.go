package media

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

func newDrive(t *testing.T) (*Drive, string) {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, MarkerFile), "drive-1\n")
	d := NewDrive(dir, "drive-1")
	d.FreeSpace = func(string) (int64, error) { return 1 << 40, nil }
	return d, dir
}

func write(t *testing.T, file, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(content), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func unavailable(err error) bool {
	_, ok := errors.AsType[*UnavailableError](err)
	return ok
}

func partial(t *testing.T, d *Drive, id, content string) {
	t.Helper()
	f, err := d.OpenPartial(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestDriveIsRecognized(t *testing.T) {
	d, dir := newDrive(t)
	if err := d.Check(); err != nil {
		t.Fatal(err)
	}
	for name, breakIt := range map[string]func(*Drive, string){
		"no ID configured": func(d *Drive, _ string) { d.SetID("") },
		"wrong marker":     func(_ *Drive, dir string) { write(t, filepath.Join(dir, MarkerFile), "drive-2") },
		"huge marker":      func(_ *Drive, dir string) { write(t, filepath.Join(dir, MarkerFile), strings.Repeat("x", 5000)) },
		"missing marker":   func(_ *Drive, dir string) { os.Remove(filepath.Join(dir, MarkerFile)) },
		"missing folder":   func(d *Drive, _ string) { d.dir += "-gone" },
	} {
		d, dir := newDrive(t)
		breakIt(d, dir)
		if err := d.Check(); !unavailable(err) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := d.OpenPartial("job", 0); !unavailable(err) {
			t.Errorf("%s: a partial file could be written: %v", name, err)
		}
		if name == "missing marker" {
			// An empty mount point must stay empty: no files on the boot drive.
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("wrote to an unrecognized folder: %v", entries)
			}
		}
	}
	entries, _ := os.ReadDir(filepath.Join(dir, partialDir))
	if len(entries) != 0 {
		t.Error("the write test left files behind")
	}
}

func TestRequireSpace(t *testing.T) {
	d, _ := newDrive(t)
	d.FreeSpace = func(string) (int64, error) { return 100, nil }
	if err := d.Require(100); err != nil {
		t.Error(err)
	}
	if err := d.Require(101); !unavailable(err) {
		t.Error("a full drive was accepted", err)
	}
	d.FreeSpace = func(string) (int64, error) { return 0, errors.New("x") }
	if err := d.Require(0); !unavailable(err) {
		t.Error("unknown free space was accepted", err)
	}
	if n, err := freeSpace(t.TempDir()); err != nil || n <= 0 {
		t.Errorf("freeSpace = %d, %v", n, err)
	}
}

func TestPublish(t *testing.T) {
	d, dir := newDrive(t)
	partial(t, d, "a", "new")
	if err := d.Publish("a", "Movies/Film/Film.mp4"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "Movies/Film/Film.mp4")); got != "new" {
		t.Error(got)
	}
	// Never overwrite, also when only the case differs.
	partial(t, d, "b", "other")
	if err := d.Publish("b", "Movies/Film/FILM.MP4"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("overwrote a file: %v", err)
	}
	if got := read(t, filepath.Join(dir, "Movies/Film/Film.mp4")); got != "new" {
		t.Error(got)
	}
	for _, rel := range []string{"../out.mp4", "Movies/../../out.mp4", "/abs/out.mp4"} {
		if err := d.Publish("b", rel); err == nil {
			t.Errorf("published to %s", rel)
		}
	}
}

func TestLinksAreRefused(t *testing.T) {
	d, dir := newDrive(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "Movies")); err != nil {
		t.Skip("this system does not allow creating links:", err)
	}
	partial(t, d, "a", "x")
	if err := d.Publish("a", "Movies/Film/Film.mp4"); err == nil {
		t.Error("followed a link out of the drive")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Error("wrote outside the drive")
	}
	inside := filepath.Join(dir, "elsewhere")
	if err := errors.Join(os.Mkdir(inside, 0o755), os.Symlink("elsewhere", filepath.Join(dir, "Audio"))); err != nil {
		t.Fatal(err)
	}
	if err := d.Publish("a", "Audio/x.mp3"); err == nil {
		t.Error("followed a link inside the drive")
	}
	os.Remove(filepath.Join(dir, MarkerFile))
	write(t, filepath.Join(outside, "m"), "drive-1")
	if err := os.Symlink(filepath.Join(outside, "m"), filepath.Join(dir, MarkerFile)); err != nil {
		t.Fatal(err)
	}
	if d.Check() == nil {
		t.Error("accepted a linked marker")
	}
}

func TestPartialOffsets(t *testing.T) {
	d, _ := newDrive(t)
	partial(t, d, "a", "0123456789")
	f, err := d.OpenPartial("a", 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("X"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if n, err := d.PartialSize("a"); n != 5 || err != nil {
		t.Errorf("size %d, %v", n, err)
	}
	if err := errors.Join(d.RemovePartial("a"), d.RemovePartial("a")); err != nil {
		t.Error(err)
	}
	if n, err := d.PartialSize("a"); n != 0 || err != nil {
		t.Errorf("size %d, %v", n, err)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"Plain (1950)": "Plain (1950)", "../../etc/passwd": "etc passwd", `a<b>:"c"|d?*`: "a b c d", "...": "Untitled", "": "Untitled",
		"CON": "_CON", "com1.txt": "_com1.txt", "Console": "Console", "trailing. ": "trailing", "tab\tnew\nline": "tab new line",
		"Amélie 日本": "Amélie 日本", "right\u202eleft": "right left", "\x00": "Untitled", ".hidden": "hidden",
	} {
		if got := SafeName(in, 100); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SafeName(strings.Repeat("日", 100), 90); len(got) > 90 || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("bad truncation: %q", got)
	}
}

func film() (provider.Item, provider.File) {
	f := provider.File{ID: "f.mp4", Group: "f.mpg", Title: "f", Ext: ".mp4", URL: "https://archive.org/download/x/f.mp4"}
	return provider.Item{
		ProviderID: "internet-archive", ID: "x-1", Title: `Tom & "Jerry" <1>`, Kind: provider.Video, Year: 1950, Description: "a\x01b ]]> & c",
		Subjects: []string{"Crime & Noir"}, SourceURL: "https://archive.org/details/x-1", Files: []provider.File{f},
		Rights: provider.Rights{Eligible: true, Label: "CC BY 3.0", LicenseURL: "http://creativecommons.org/licenses/by/3.0/"},
	}, f
}

func TestPathFor(t *testing.T) {
	item, f := film()
	if got := PathFor(item, f); got != "Movies/Tom & Jerry 1 (1950) [x-1]/Tom & Jerry 1 (1950).mp4" {
		t.Error(got)
	}
	item.Year = 0
	other := provider.File{ID: "g.mp4", Group: "g", Title: "Other", Ext: ".mp4"}
	item.Files = append(item.Files, other)
	a, b := PathFor(item, f), PathFor(item, other)
	if filepath.Dir(a) == filepath.Dir(b) || !strings.HasPrefix(b, "Movies/Other [x-1-") {
		t.Errorf("films share a folder: %s, %s", a, b)
	}
	book := provider.Item{ID: "b", Title: "Book", Kind: provider.Audio}
	if got := PathFor(book, provider.File{Title: "01 - One", Track: 1, Ext: ".mp3"}); got != "Audio/Book [b]/01 - One.mp3" {
		t.Error(got)
	}
	if got := PathFor(book, provider.File{Title: "39 Steps", Track: 2, Ext: ".mp3"}); got != "Audio/Book [b]/02 - 39 Steps.mp3" {
		t.Error(got)
	}
	if got := Alternative("Audio/B/x.mp3", "id"); !strings.HasPrefix(got, "Audio/B/x - ") || !strings.HasSuffix(got, ".mp3") {
		t.Error(got)
	}
}

func TestSidecars(t *testing.T) {
	d, dir := newDrive(t)
	item, f := film()
	folder := filepath.Join(dir, "Movies/F")
	if err := d.WriteSidecars(item, f, "Movies/F/F.mp4"); err != nil {
		t.Fatal(err)
	}
	var nfo movie
	if err := xml.Unmarshal([]byte(read(t, filepath.Join(folder, "movie.nfo"))), &nfo); err != nil {
		t.Fatal(err)
	}
	if nfo.Title != item.Title || nfo.Year != 1950 || nfo.Genres[0] != "Crime & Noir" || nfo.Director != "" || !strings.Contains(nfo.Plot, "]]> & c") {
		t.Errorf("nfo: %+v", nfo)
	}
	if strings.Contains(read(t, filepath.Join(folder, "movie.nfo")), "<director>") {
		t.Error("invented a director")
	}
	if text := read(t, filepath.Join(folder, "attribution.txt")); !strings.Contains(text, item.Rights.LicenseURL) || !strings.Contains(text, item.SourceURL) {
		t.Error(text)
	}

	// A second file joins source.json; the user's edits elsewhere survive.
	write(t, filepath.Join(folder, "movie.nfo"), "mine")
	f.ID = "g.mp4"
	for range 2 {
		if err := d.WriteSidecars(item, f, "Movies/F/G.mp4"); err != nil {
			t.Fatal(err)
		}
	}
	var s source
	if err := json.Unmarshal([]byte(read(t, filepath.Join(folder, "source.json"))), &s); err != nil || len(s.Files) != 2 || s.RightsLabel != "CC BY 3.0" {
		t.Errorf("source: %+v, %v", s, err)
	}
	if read(t, filepath.Join(folder, "movie.nfo")) != "mine" {
		t.Error("overwrote a user's file")
	}
	for _, foreign := range []string{`{"a":1}`, "not json", ""} {
		write(t, filepath.Join(folder, "source.json"), foreign)
		if err := d.WriteSidecars(item, f, "Movies/F/G.mp4"); err != nil || read(t, filepath.Join(folder, "source.json")) != foreign {
			t.Errorf("replaced a foreign source.json %q: %v", foreign, err)
		}
	}

	item.Kind = provider.Audio
	if err := d.WriteSidecars(item, f, "Audio/A/1.mp3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Audio/A/movie.nfo")); err == nil {
		t.Error("wrote movie metadata for audio")
	}
}

func TestCheckFolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, MarkerFile), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := NewDrive(dir, "d")
	if err := d.CheckFolder("Movies/A/a.mp4"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "Movies"), 0o755); err != nil { // fails if the check created it
		t.Fatal(err)
	}
	if err := d.CheckFolder("Movies/A/a.mp4"); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "Movies")); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not apply to this user")
	}
	if err := os.Chmod(filepath.Join(dir, "Movies"), 0o555); err != nil {
		t.Fatal(err)
	}
	var unavailable *UnavailableError
	if err := d.CheckFolder("Movies/A/a.mp4"); !errors.As(err, &unavailable) || !strings.Contains(err.Error(), "Movies") {
		t.Errorf("read-only folder: %v", err)
	}
}

func TestClaim(t *testing.T) {
	dir := t.TempDir()
	d := NewDrive(dir, "")
	if entries, _ := os.ReadDir(dir); d.Check() == nil || len(entries) != 0 {
		t.Fatal("used a folder nobody chose")
	}
	id, err := d.Claim()
	if err != nil || len(id) < 20 {
		t.Fatal(id, err)
	}
	if d.Check() == nil {
		t.Error("accepted before the ID was saved")
	}
	d.SetID(id)
	if err := d.Check(); err != nil {
		t.Error(err)
	}
	if again, err := NewDrive(dir, "").Claim(); again != id || err != nil {
		t.Errorf("a new installation did not adopt the marker: %q, %v", again, err)
	}
	for name, content := range map[string]string{"empty": " \n", "huge": strings.Repeat("x", 5000)} {
		write(t, filepath.Join(dir, MarkerFile), content)
		if _, err := d.Claim(); !unavailable(err) {
			t.Errorf("%s marker: %v", name, err)
		}
	}
	if _, err := NewDrive(filepath.Join(dir, "gone"), "").Claim(); !unavailable(err) {
		t.Errorf("missing folder: %v", err)
	}
}

func TestLibrary(t *testing.T) {
	d, dir := newDrive(t)
	if titles, err := d.Library(); err != nil || len(titles) != 0 {
		t.Fatal(titles, err)
	}
	save := func(kind provider.Kind, id, rel string) {
		write(t, filepath.Join(dir, filepath.FromSlash(rel)), "media")
		item := provider.Item{ProviderID: "p", ID: id, Kind: kind, Title: "Item " + id, Creator: "Someone"}
		if err := d.WriteSidecars(item, provider.File{ID: rel, Title: rel}, rel); err != nil {
			t.Fatal(err)
		}
	}
	save(provider.Audio, "b", "Audio/Book [b]/02 - Two.mp3")
	save(provider.Audio, "b", "Audio/Book [b]/01 - One.mp3")
	save(provider.Video, "f", "Movies/Film (1950) [f]/Film (1950).mp4")
	// None of this is ours, or it must not be reachable.
	write(t, filepath.Join(dir, "Movies", "Mine", "mine.mp4"), "x")
	write(t, filepath.Join(dir, "Movies", "Other", "a.mp4"), "x")
	write(t, filepath.Join(dir, "Movies", "Other", "source.json"), `{"generator":"Another app","files":[{"savedAs":"a.mp4"}]}`)
	write(t, filepath.Join(dir, "Audio", "Forged", "source.json"), `{"generator":"Media Depot","files":[{"savedAs":"../Book [b]/01 - One.mp3"},{"savedAs":"..\\x.mp3"},{"savedAs":"source.json"},{"savedAs":""}]}`)

	titles, err := d.Library()
	if err != nil || len(titles) != 2 || titles[0].Name != "Film (1950)" || titles[1].Name != "Item b" || titles[1].Size() != 10 || titles[1].Files[0].Name != "01 - One" {
		t.Fatalf("%+v %v", titles, err)
	}
	refused := []string{
		"", ".", "/", "Audio", "Audio/", "Audio/Nope", "Audio/Nope/x.mp3", "Audio/Book [b]/source.json", "Audio/Book [b]/03.mp3",
		"Movies/Mine", "Movies/Mine/mine.mp4", "Movies/Other", "Movies/Other/a.mp4", "Audio/Forged/x.mp3", "Audio/../" + MarkerFile, "Audio/Book [b]/../../" + MarkerFile,
		MarkerFile, "Photos/x/y.mp4", "Audio/Book [b]/x/01 - One.mp3",
	}
	for _, rel := range refused {
		if f, _, err := d.OpenSaved(rel); !errors.Is(err, ErrNotSaved) {
			t.Errorf("opened %q: %v", rel, err)
			if f != nil {
				f.Close()
			}
		}
		if removed, err := d.RemoveSaved(rel); len(removed) != 0 || !errors.Is(err, ErrNotSaved) {
			t.Errorf("removed %q: %v, %v", rel, removed, err)
		}
	}
	f, _, err := d.OpenSaved("Audio/Book [b]/01 - One.mp3")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	// One file: the rest of the title stays.
	if removed, err := d.RemoveSaved("Audio/Book [b]/01 - One.mp3"); err != nil || len(removed) != 1 {
		t.Fatal(removed, err)
	}
	if s := read(t, filepath.Join(dir, "Audio", "Book [b]", "source.json")); strings.Contains(s, "One") || !strings.Contains(s, "Two") {
		t.Error(s)
	}
	// The last file takes the information files and the folder along.
	if _, err := d.RemoveSaved("Audio/Book [b]/02 - Two.mp3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Audio", "Book [b]")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the empty folder stayed")
	}
	// Files that are not ours stay.
	write(t, filepath.Join(dir, "Movies", "Film (1950) [f]", "holiday.mp4"), "x")
	if removed, err := d.RemoveSaved("Movies/Film (1950) [f]"); err != nil || len(removed) != 1 {
		t.Fatal(removed, err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "Movies", "Film (1950) [f]")); len(left) != 1 || left[0].Name() != "holiday.mp4" {
		t.Errorf("left %v", left)
	}
	for _, name := range []string{"Movies/Mine/mine.mp4", "Movies/Other/a.mp4", "Movies/Other/source.json", MarkerFile} {
		read(t, filepath.Join(dir, filepath.FromSlash(name)))
	}
	write(t, filepath.Join(dir, MarkerFile), "drive-2")
	if _, err := d.Library(); !unavailable(err) {
		t.Errorf("listed another drive: %v", err)
	}
}

func TestLibraryRefusesLinks(t *testing.T) {
	d, dir := newDrive(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "a.mp3"), "x")
	manifest := `{"generator":"Media Depot","files":[{"savedAs":"a.mp3"}]}`
	write(t, filepath.Join(outside, "source.json"), manifest)
	write(t, filepath.Join(dir, "Audio", "B", "source.json"), manifest)
	if err := errors.Join(os.Symlink(outside, filepath.Join(dir, "Audio", "A")), os.Symlink(filepath.Join(outside, "a.mp3"), filepath.Join(dir, "Audio", "B", "a.mp3"))); err != nil {
		t.Skip("cannot create links here:", err)
	}
	for _, rel := range []string{"Audio/A/a.mp3", "Audio/B/a.mp3"} {
		if _, _, err := d.OpenSaved(rel); !errors.Is(err, ErrNotSaved) {
			t.Errorf("opened %s: %v", rel, err)
		}
	}
	if _, err := d.RemoveSaved("Audio/A"); !errors.Is(err, ErrNotSaved) {
		t.Error(err)
	}
	read(t, filepath.Join(outside, "a.mp3"))
}

// logged collects the default log while the test runs. Such tests must not run in parallel.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &buf
}

func TestDriveProblemsAreLoggedOnceWithTheirCause(t *testing.T) {
	log := logged(t)
	d, dir := newDrive(t)
	partials := filepath.Join(dir, partialDir)
	write(t, partials, "a file where the folder belongs")
	for range 3 {
		if err := d.Check(); !unavailable(err) {
			t.Fatal(err)
		}
	}
	if n := strings.Count(log.String(), event.FolderNotWritable); n != 1 || !strings.Contains(log.String(), partialDir+":") {
		t.Errorf("logged %d times:\n%s", n, log)
	}
	if err := os.Remove(partials); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := d.Check(); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(log.String(), event.DriveReady); n != 1 {
		t.Errorf("ready again logged %d times:\n%s", n, log)
	}
}

func TestDamagedInformationFileIsLoggedOnce(t *testing.T) {
	log := logged(t)
	d, dir := newDrive(t)
	write(t, filepath.Join(dir, "Movies/Damaged [x]/source.json"), `{"generator":"Media De`)
	write(t, filepath.Join(dir, "Movies/Foreign [x]/source.json"), `{"generator":"Something else"}`)
	for range 3 {
		if titles, err := d.Library(); err != nil || len(titles) != 0 {
			t.Fatal(titles, err)
		}
	}
	if n := strings.Count(log.String(), event.SourceFileDamaged); n != 1 || !strings.Contains(log.String(), "Movies/Damaged [x]/source.json") || strings.Contains(log.String(), "Foreign") {
		t.Errorf("logged %d times:\n%s", n, log)
	}
}
