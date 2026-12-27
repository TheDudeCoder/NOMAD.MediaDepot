package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func job(n int) Job {
	id := fmt.Sprint(n)
	return Job{ID: id, ProviderID: "p", ItemID: "i", FileID: id, Canonical: "p:" + id, Title: "T", Kind: "video", RelPath: "Movies/" + id, Expected: 100}
}

func TestSurvivesReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with space # and ?x%")
	if strings.Contains(os.Getenv("OS"), "Windows") {
		dir = filepath.Join(t.TempDir(), "with space # and %41")
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	s := open(t, dir)
	settings := DefaultSettings()
	settings.MaxFilesPerBatch, settings.DisabledProviders = 7, []string{"x"}
	if err := s.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddJob(ctx, job(1)); !ok || err != nil {
		t.Fatal(ok, err)
	}
	j, err := s.Claim(ctx)
	if err != nil || j.State != Active {
		t.Fatal(j, err)
	}
	j.Received, j.ETag = 42, `"e"`
	if err := s.SaveJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatal("the database is not where it should be:", err)
	}

	s = open(t, dir)
	if got, _ := s.Settings(ctx); got.MaxFilesPerBatch != 7 || len(got.DisabledProviders) != 1 {
		t.Errorf("settings: %+v", got)
	}
	if n, err := s.RecoverInterrupted(ctx); n != 1 || err != nil {
		t.Error(n, err)
	}
	if got, _ := s.Job(ctx, "1"); got.State != Paused || got.Message != InterruptedMessage || got.Received != 42 || got.ETag != `"e"` {
		t.Errorf("job: %+v", got)
	}
}

func TestJobsAreUnique(t *testing.T) {
	s, ctx := open(t, t.TempDir()), t.Context()
	var added sync.Map
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			j := job(1)
			j.ID = fmt.Sprint("id", i)
			if ok, err := s.AddJob(ctx, j); err != nil {
				t.Error(err)
			} else if ok {
				added.Store(i, true)
			}
		})
	}
	wg.Wait()
	n := 0
	added.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Errorf("the same file was queued %d times", n)
	}
	samePath := job(2)
	samePath.RelPath = "MOVIES/1"
	if ok, _ := s.AddJob(ctx, samePath); ok {
		t.Error("two jobs share a destination")
	}
	if taken, err := s.PathTaken(ctx, "movies/1"); !taken || err != nil {
		t.Error(taken, err)
	}
}

func TestClaimIsExclusiveAndOrdered(t *testing.T) {
	s, ctx := open(t, t.TempDir()), t.Context()
	for i := range 10 {
		if _, err := s.AddJob(ctx, job(i)); err != nil {
			t.Fatal(err)
		}
	}
	if first, _ := s.Claim(ctx); first.ID != "0" {
		t.Errorf("claimed %s first", first.ID)
	}
	var claimed sync.Map
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			j, err := s.Claim(ctx)
			if errors.Is(err, ErrNoRecord) {
				return
			}
			if err != nil {
				t.Error(err)
			} else if _, twice := claimed.LoadOrStore(j.ID, true); twice {
				t.Errorf("job %s was claimed twice", j.ID)
			}
		})
	}
	wg.Wait()
	if counts, _ := s.CountJobs(ctx); counts[Active] != 10 {
		t.Errorf("%v", counts)
	}
}

func TestTransitions(t *testing.T) {
	s, ctx := open(t, t.TempDir()), t.Context()
	for i := range 3 {
		if _, err := s.AddJob(ctx, job(i)); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := s.Move(ctx, "0", Paused, Queued); !ok {
		t.Error("could not pause a queued job")
	}
	if ok, _ := s.Move(ctx, "0", Paused, Queued); ok {
		t.Error("paused twice")
	}
	if n, _ := s.OutstandingBytes(ctx); n != 300 {
		t.Errorf("outstanding %d", n)
	}
	if ok, _ := s.Move(ctx, "1", Canceled, Queued); !ok {
		t.Error("could not cancel")
	}
	if err := errors.Join(s.ResumeAll(ctx), s.ClearFinished(ctx)); err != nil {
		t.Fatal(err)
	}
	if counts, _ := s.CountJobs(ctx); counts[Queued] != 2 || len(counts) != 1 {
		t.Errorf("%v", counts)
	}
	if jobs, err := s.Jobs(ctx, 1, 1); err != nil || len(jobs) != 1 || jobs[0].ID != "2" {
		t.Errorf("%+v, %v", jobs, err)
	}
	if _, err := s.Job(ctx, "nope"); !errors.Is(err, ErrNoRecord) {
		t.Error(err)
	}
}

func TestSessions(t *testing.T) {
	s, ctx := open(t, t.TempDir()), t.Context()
	if err := errors.Join(s.AddSession(ctx, []byte("old"), time.Now().Add(-time.Minute)), s.AddSession(ctx, []byte("new"), time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasSession(ctx, []byte("old")); ok {
		t.Error("expired session accepted")
	}
	if ok, _ := s.HasSession(ctx, []byte("new")); !ok {
		t.Error("session lost")
	}
	if ok, _ := s.CreateAdmin(ctx, "a", "h"); !ok {
		t.Error("no admin")
	}
	if ok, _ := s.CreateAdmin(ctx, "b", "h"); ok {
		t.Error("second admin created")
	}
	if err := s.SetPassword(ctx, "h2"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasSession(ctx, []byte("new")); ok {
		t.Error("session survived a password change")
	}
}

func TestBackupAndMigrationSafety(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	s := open(t, dir)
	if _, err := s.AddJob(ctx, job(1)); err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	if err := s.Backup(ctx, filepath.Join(restored, FileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := open(t, restored).Job(ctx, "1"); err != nil {
		t.Error("the backup misses recent changes:", err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(ctx, dir); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Errorf("opened a database from the future: %v", err)
	}
	if err := os.WriteFile(filepath.Join(restored, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, FileName), []byte(strings.Repeat("garbage ", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, broken); err == nil {
		t.Error("opened a damaged database")
	}
}

func TestDatabaseIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such permissions")
	}
	dir := t.TempDir()
	// An earlier version left files that everyone could read.
	file := filepath.Join(dir, FileName)
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	copied := filepath.Join(dir, "copy.db")
	if err := s.Backup(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{file, file + "-wal", file + "-shm", copied} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || (name == copied && info.Size() == 0) {
			t.Errorf("%s: %v, %d bytes", filepath.Base(name), info.Mode(), info.Size())
		}
	}
	if err := s.Backup(t.Context(), copied); err == nil {
		t.Error("a backup was overwritten")
	}
}
