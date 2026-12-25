// Package media guards the media drive and decides what is written to it.
package media

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// MarkerFile proves that the intended drive is mounted. It is created only when
	// the user chooses the folder, never on its own.
	MarkerFile = ".media-depot-destination"
	partialDir = ".media-depot-partial"
)

// UnavailableError means the destination is missing, wrong, unwritable or full.
// Downloads pause on it. Its message is suitable for users.
type UnavailableError struct {
	Message string
	// Unrecognized means that the folder is there, but is not the chosen one.
	Unrecognized bool
}

func (e *UnavailableError) Error() string { return e.Message }

// Drive is the only access to the media folder. All paths are relative to it and
// go through os.Root, so neither ".." nor symbolic links can lead outside.
type Drive struct {
	dir string
	id  atomic.Pointer[string]
	// FreeSpace reports the bytes available in a folder. Tests replace it.
	FreeSpace func(dir string) (int64, error)
	publish   sync.Mutex
}

// NewDrive returns the drive at dir, recognized by a marker file containing id.
func NewDrive(dir, id string) *Drive {
	d := &Drive{dir: dir, FreeSpace: freeSpace}
	d.SetID(id)
	return d
}

// Folders returns the media folder dir and the folders directly in it that the application writes to.
func Folders(dir string) []string {
	return []string{dir, filepath.Join(dir, "Movies"), filepath.Join(dir, "Audio"), filepath.Join(dir, partialDir)}
}

// SetID changes which marker is accepted.
func (d *Drive) SetID(id string) { d.id.Store(&id) }

// Claim returns the ID of the folder that is mounted now, marking it with a new
// one if it has none. Call it only when the user chose this folder.
func (d *Drive) Claim() (string, error) {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return "", errNotOpen
	}
	defer root.Close()
	id, err := readMarker(root)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	id = rand.Text()
	f, err := root.OpenFile(MarkerFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", errNotWritable
	}
	_, err = f.WriteString(id + "\n")
	return id, errors.Join(err, f.Sync(), f.Close())
}

var (
	errNotOpen     = &UnavailableError{Message: "The media folder cannot be opened. The drive may be disconnected."}
	errNotWritable = &UnavailableError{Message: "The media folder is not writable by Media Depot. Check its ownership and permissions."}
)

// open reopens the folder every time, so an unplugged or replaced drive is noticed.
func (d *Drive) open() (*os.Root, error) {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return nil, errNotOpen
	}
	if err := d.checkMarker(root); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func (d *Drive) checkMarker(root *os.Root) error {
	want := *d.id.Load()
	if want == "" {
		return &UnavailableError{Message: "The media folder has not been chosen yet. Choose it in Settings.", Unrecognized: true}
	}
	id, err := readMarker(root)
	if errors.Is(err, fs.ErrNotExist) {
		return &UnavailableError{Message: "The marker file " + MarkerFile + " was not found. The media drive may be disconnected.", Unrecognized: true}
	}
	if err != nil {
		return err
	}
	if id != want {
		return &UnavailableError{Message: "The marker file " + MarkerFile + " does not match. This may be the wrong drive.", Unrecognized: true}
	}
	return nil
}

// readMarker returns the ID in the marker file, or fs.ErrNotExist without one.
func readMarker(root *os.Root) (string, error) {
	info, err := root.Lstat(MarkerFile)
	if errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err == nil && (!info.Mode().IsRegular() || info.Size() > 1024) {
		return "", &UnavailableError{Message: "The marker file " + MarkerFile + " is not valid. This may be the wrong drive."}
	}
	content, err := root.ReadFile(MarkerFile)
	if err != nil {
		return "", &UnavailableError{Message: "The marker file " + MarkerFile + " cannot be read. Check the permissions of the media folder."}
	}
	id := strings.TrimSpace(strings.TrimPrefix(string(content), "\ufeff"))
	if id == "" {
		return "", &UnavailableError{Message: "The marker file " + MarkerFile + " is empty. Delete it, then choose the folder in Settings."}
	}
	return id, nil
}

// Check verifies that this is the right drive and that it is writable.
func (d *Drive) Check() error {
	root, err := d.open()
	if err != nil {
		return err
	}
	defer root.Close()
	probe := path.Join(partialDir, "probe-"+rand.Text())
	if err = root.MkdirAll(partialDir, 0o755); err == nil {
		var f *os.File
		if f, err = root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
			err = errors.Join(f.Close(), root.Remove(probe))
		}
	}
	if err != nil {
		return errNotWritable
	}
	return nil
}

// CheckFolder verifies that rel's top folder, such as Movies, is writable if it
// exists. Another application may have created it for a different user.
func (d *Drive) CheckFolder(rel string) error {
	root, err := d.open()
	if err != nil {
		return err
	}
	defer root.Close()
	top, _, _ := strings.Cut(rel, "/")
	if _, err := root.Lstat(top); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	probe := path.Join(top, ".media-depot-"+rand.Text())
	if err := errors.Join(root.Mkdir(probe, 0o755), root.Remove(probe)); err != nil {
		return &UnavailableError{Message: "Media Depot is not allowed to write to the " + top + " folder. Make user 1000 its owner, then resume."}
	}
	return nil
}

// Free returns the available bytes.
func (d *Drive) Free() (int64, error) {
	n, err := d.FreeSpace(d.dir)
	if err != nil {
		return 0, &UnavailableError{Message: "The free space on the media drive could not be read."}
	}
	return n, nil
}

// Require checks the drive and that at least need bytes are available.
func (d *Drive) Require(need int64) error {
	if err := d.Check(); err != nil {
		return err
	}
	free, err := d.Free()
	if err != nil {
		return err
	}
	if free < need {
		return &UnavailableError{Message: "There is not enough free space on the media drive, counting the reserve set in Settings."}
	}
	return nil
}

func partialName(jobID string) string { return path.Join(partialDir, jobID+".part") }

// OpenPartial opens a job's partial file for writing at offset, discarding anything beyond it.
func (d *Drive) OpenPartial(jobID string, offset int64) (*os.File, error) {
	root, err := d.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(partialDir, 0o755); err != nil {
		return nil, err
	}
	f, err := root.OpenFile(partialName(jobID), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	if err = f.Truncate(offset); err == nil {
		_, err = f.Seek(offset, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// PartialSize returns the size of a job's partial file, or zero if there is none.
func (d *Drive) PartialSize(jobID string) (int64, error) {
	root, err := d.open()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	info, err := root.Lstat(partialName(jobID))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// ReadPartial opens a job's partial file for verification.
func (d *Drive) ReadPartial(jobID string) (io.ReadCloser, error) { return d.read(partialName(jobID)) }

// Read opens a finished file.
func (d *Drive) Read(rel string) (io.ReadCloser, error) { return d.read(rel) }

func (d *Drive) read(rel string) (io.ReadCloser, error) {
	root, err := d.open()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}

// RemovePartial deletes a job's partial file. Finished media is never deleted.
func (d *Drive) RemovePartial(jobID string) error {
	root, err := d.open()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(partialName(jobID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Find returns the actual name and size of the entry at rel, ignoring case
// because many external drives do. It returns "" if there is none.
func (d *Drive) Find(rel string) (string, int64, error) {
	root, err := d.open()
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	return find(root, rel)
}

func find(root *os.Root, rel string) (string, int64, error) {
	dir, err := root.Open(path.Dir(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return "", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return "", 0, err
	}
	for _, name := range names {
		if strings.EqualFold(name, path.Base(rel)) {
			actual := path.Join(path.Dir(rel), name)
			info, err := root.Lstat(actual)
			if err != nil {
				return "", 0, err
			}
			return actual, info.Size(), nil
		}
	}
	return "", 0, nil
}

// Publish moves a finished partial file to rel. It never overwrites anything.
func (d *Drive) Publish(jobID, rel string) error {
	d.publish.Lock()
	defer d.publish.Unlock()
	if err := d.Check(); err != nil {
		return err
	}
	root, err := d.open()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := plainFolders(root, path.Dir(rel)); err != nil {
		return err
	}
	existing, _, err := find(root, rel)
	if err != nil {
		return err
	}
	if existing != "" {
		return fmt.Errorf("%s: %w", rel, fs.ErrExist)
	}
	return root.Rename(partialName(jobID), rel)
}

// plainFolders creates dir and refuses links on the way, even ones that stay inside the drive.
func plainFolders(root *os.Root, dir string) error {
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for current := dir; current != "."; current = path.Dir(current) {
		info, err := root.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return &UnavailableError{Message: "Refused to follow a link inside the media folder (" + path.Base(current) + ")."}
		}
	}
	return nil
}

// writeFile atomically writes a small file. Existing files are replaced only if replace is set.
func (d *Drive) writeFile(rel string, content []byte, replace bool) error {
	d.publish.Lock()
	defer d.publish.Unlock()
	root, err := d.open()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := plainFolders(root, path.Dir(rel)); err != nil {
		return err
	}
	existing, _, err := find(root, rel)
	if err != nil || (existing != "" && !replace) {
		return err
	}
	return replaceFile(root, rel, content)
}

// replaceFile writes a complete file or none.
func replaceFile(root *os.Root, rel string, content []byte) error {
	if err := root.MkdirAll(partialDir, 0o755); err != nil {
		return err
	}
	temporary := path.Join(partialDir, "write-"+rand.Text())
	if err := root.WriteFile(temporary, content, 0o644); err != nil {
		return err
	}
	return root.Rename(temporary, rel)
}
