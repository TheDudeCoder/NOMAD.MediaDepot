package download

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

// source is a provider backed by a local test server.
type source struct {
	mu   sync.Mutex
	item provider.Item
	err  error
	url  string
}

func (s *source) Info() provider.Info { return provider.Info{ID: "test", Name: "Test"} }
func (s *source) Search(context.Context, provider.Criteria) (provider.Page, error) {
	return provider.Page{}, nil
}
func (s *source) Details(context.Context, string) (provider.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.item, s.err
}
func (s *source) Open(ctx context.Context, f provider.File, h http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"/"+f.ID, nil)
	if err != nil {
		return nil, err
	}
	req.Header = h
	return http.DefaultClient.Do(req)
}
func (s *source) change(f func(*provider.Item)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.item.Files = append([]provider.File(nil), s.item.Files...)
	f(&s.item)
}

type fixture struct {
	*Manager
	t       *testing.T
	source  *source
	dir     string
	config  string
	content []byte
	stop    func()
}

func noise(n int) []byte {
	b := make([]byte, n)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// newFixture has an item with the given number of files and serves them through handler.
func newFixture(t *testing.T, files int, handler http.HandlerFunc) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir(), config: t.TempDir(), content: noise(3 << 20)}
	if handler == nil {
		handler = f.serve
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	sum := sha1.Sum(f.content)
	item := provider.Item{ProviderID: "test", ID: "item", Title: "Album", Kind: provider.Audio, Rights: provider.Rights{Eligible: true, Label: "CC0"}}
	for i := range files {
		id := fmt.Sprintf("f%d.mp3", i)
		item.Files = append(item.Files, provider.File{
			ID: id, Canonical: "test:item/" + id, Group: id, Title: fmt.Sprintf("Song %d", i), Ext: ".mp3",
			Size: int64(len(f.content)), SHA1: hex.EncodeToString(sum[:]),
		})
	}
	f.source = &source{item: item, url: server.URL}
	if err := os.WriteFile(filepath.Join(f.dir, media.MarkerFile), []byte("d"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.start()
	t.Cleanup(func() { f.stop() })
	return f
}

// start opens the database and runs the queue, as a new process would.
func (f *fixture) start() {
	f.t.Helper()
	s, err := store.Open(context.Background(), f.config)
	if err != nil {
		f.t.Fatal(err)
	}
	drive := media.NewDrive(f.dir, "d")
	drive.FreeSpace = func(string) (int64, error) { return 1 << 40, nil }
	f.Manager = NewManager(s, drive, []provider.Provider{f.source}, slog.New(slog.DiscardHandler))
	f.RetryBase, f.CheckInterval, f.StallTimeout = time.Millisecond, 5*time.Millisecond, time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.Run(ctx); close(done) }()
	f.stop = sync.OnceFunc(func() { cancel(); <-done; s.Close() })
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("ETag", `"v1"`)
	http.ServeContent(w, r, "", time.Unix(1000, 0), bytes.NewReader(f.content))
}

// slowly sends the first part of the file, then waits for release or the client.
func (f *fixture) slowly(w http.ResponseWriter, r *http.Request, release <-chan struct{}) {
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("ETag", `"v1"`)
	w.Header().Set("Content-Length", fmt.Sprint(len(f.content)))
	_, _ = w.Write(f.content[:1<<20])
	w.(http.Flusher).Flush()
	select {
	case <-release:
		_, _ = w.Write(f.content[1<<20:])
	case <-r.Context().Done():
	}
}

func (f *fixture) add() {
	f.t.Helper()
	item, _ := f.source.Details(f.t.Context(), "")
	var batch []Selection
	for _, file := range item.Files {
		batch = append(batch, Selection{item, file})
	}
	if n, err := f.Enqueue(f.t.Context(), batch); err != nil || n != len(batch) {
		f.t.Fatalf("queued %d: %v", n, err)
	}
}

func (f *fixture) job() store.Job {
	f.t.Helper()
	jobs, err := f.store.Jobs(context.Background(), store.Scope{}, 100)
	if err != nil || len(jobs) == 0 {
		f.t.Fatal("no job", err)
	}
	return jobs[0]
}

func (f *fixture) wait(want store.State) store.Job {
	f.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		j := f.job()
		if j.State == want {
			return j
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("state is %s (%s), want %s", j.State, j.Message, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (f *fixture) waitProgress() store.Job {
	f.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if j := f.job(); j.Received > 0 && j.State == store.Active {
			return j
		}
		if j := f.job(); j.State == store.Active {
			if p, ok := f.Progress(j.ID); ok && p.Received > 0 {
				return j
			}
			// Nudge: progress is reported when data arrives, so look at the partial file too.
			if n, _ := f.drive.PartialSize(j.ID); n > 0 {
				return j
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	f.t.Fatal("the download made no progress")
	return store.Job{}
}

func (f *fixture) checkFile(j store.Job) {
	f.t.Helper()
	got, err := os.ReadFile(filepath.Join(f.dir, j.RelPath))
	if err != nil || !bytes.Equal(got, f.content) {
		f.t.Fatalf("%s: wrong content (%d bytes), %v", j.RelPath, len(got), err)
	}
	if left, _ := os.ReadDir(filepath.Join(f.dir, ".media-depot-partial")); len(left) != 0 {
		f.t.Errorf("left %d partial files", len(left))
	}
}

func TestDownload(t *testing.T) {
	f := newFixture(t, 1, nil)
	f.add()
	j := f.wait(store.Completed)
	f.checkFile(j)
	if j.RelPath != "Audio/Album [item]/Song 0.mp3" || j.Received != int64(len(f.content)) || j.CompletedAt.IsZero() {
		t.Errorf("%+v", j)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "Audio/Album [item]/source.json")); err != nil {
		t.Error(err)
	}
	// Asking again does nothing, until the user deletes the file.
	item, _ := f.source.Details(t.Context(), "")
	again := []Selection{{item, item.Files[0]}}
	if n, err := f.Enqueue(t.Context(), again); n != 0 || err != nil {
		t.Errorf("downloaded twice: %d, %v", n, err)
	}
	os.Remove(filepath.Join(f.dir, j.RelPath))
	if n, err := f.Enqueue(t.Context(), again); n != 1 || err != nil {
		t.Errorf("could not download a deleted file again: %d, %v", n, err)
	}
	f.checkFile(f.wait(store.Completed))
}

func TestResumeAfterConnectionLoss(t *testing.T) {
	var f *fixture
	var requests atomic.Int32
	var ranges sync.Map
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		ranges.Store(n, r.Header.Get("Range")+" "+r.Header.Get("If-Range"))
		if n == 1 {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(f.content)))
			_, _ = w.Write(f.content[:1<<20])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		f.serve(w, r)
	})
	f.add()
	f.checkFile(f.wait(store.Completed))
	if got, _ := ranges.Load(int32(2)); !strings.HasPrefix(got.(string), "bytes=") || !strings.HasSuffix(got.(string), `"v1"`) || got == "bytes=0- \"v1\"" {
		t.Errorf("did not resume: %q", got)
	}
}

func TestUnsafeResumeStartsOver(t *testing.T) {
	for name, second := range map[string]func(f *fixture, w http.ResponseWriter, r *http.Request){
		"source ignores ranges": func(f *fixture, w http.ResponseWriter, r *http.Request) { r.Header.Del("Range"); f.serve(w, r) },
		"wrong position": func(f *fixture, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-9/%d", len(f.content)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(f.content[:10])
		},
		"changed version": func(f *fixture, w http.ResponseWriter, r *http.Request) {
			r.Header.Del("If-Range")
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("ETag", `"v2"`)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.content))
		},
		"range refused": func(_ *fixture, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var f *fixture
			var requests atomic.Int32
			f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
				switch requests.Add(1) {
				case 1:
					w.Header().Set("Content-Type", "audio/mpeg")
					w.Header().Set("ETag", `"v1"`)
					w.Header().Set("Content-Length", fmt.Sprint(len(f.content)))
					_, _ = w.Write(f.content[:1<<20])
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				case 2:
					second(f, w, r)
				default:
					f.serve(w, r)
				}
			})
			f.add()
			f.checkFile(f.wait(store.Completed))
		})
	}
}

func TestPauseResumeCancel(t *testing.T) {
	var f *fixture
	release := make(chan struct{})
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			f.serve(w, r)
			return
		}
		f.slowly(w, r, release)
	})
	f.add()
	id := f.waitProgress().ID
	if err := f.Pause(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if j := f.wait(store.Paused); j.Received == 0 || j.Message != "" {
		t.Errorf("%+v", j)
	}
	if err := f.Resume(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.checkFile(f.wait(store.Completed))
}

func TestCancelDeletesPartial(t *testing.T) {
	var f *fixture
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) { f.slowly(w, r, nil) })
	f.add()
	id := f.waitProgress().ID
	if err := f.Pause(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.wait(store.Paused)
	if n, _ := f.drive.PartialSize(id); n == 0 {
		t.Error("pausing lost the partial file")
	}
	if err := f.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.wait(store.Canceled)
	if n, _ := f.drive.PartialSize(id); n != 0 {
		t.Error("canceling kept the partial file")
	}
	// Canceling a running download works too.
	if err := f.Resume(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.waitProgress()
	if err := f.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.wait(store.Canceled)
	if n, _ := f.drive.PartialSize(id); n != 0 {
		t.Error("canceling a running download kept the partial file")
	}
	// So do pausing and canceling the whole title.
	scope := store.Scope{ProviderID: f.job().ProviderID, ItemID: f.job().ItemID}
	if err := f.ResumeAll(t.Context(), scope, store.Canceled); err != nil {
		t.Fatal(err)
	}
	f.waitProgress()
	if err := f.PauseAll(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	f.wait(store.Paused)
	if n, _ := f.drive.PartialSize(id); n == 0 {
		t.Error("pausing the title lost the partial file")
	}
	if err := f.CancelAll(t.Context(), store.Scope{ProviderID: scope.ProviderID, ItemID: "another"}); err != nil {
		t.Fatal(err)
	}
	if f.job().State != store.Paused {
		t.Error("canceling another title changed this one")
	}
	if err := f.CancelAll(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	f.wait(store.Canceled)
	if n, _ := f.drive.PartialSize(id); n != 0 {
		t.Error("canceling the title kept the partial file")
	}
}

func TestRestartPausesAndResumes(t *testing.T) {
	var f *fixture
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			f.serve(w, r)
			return
		}
		f.slowly(w, r, nil)
	})
	f.add()
	id := f.waitProgress().ID
	f.stop()
	f.start()
	if j := f.wait(store.Paused); j.Message != store.InterruptedMessage {
		t.Errorf("%+v", j)
	}
	if err := f.Resume(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	f.checkFile(f.wait(store.Completed))
}

// A crash can hit after the file was moved into place but before the database knew.
func TestCrashAfterPublish(t *testing.T) {
	var requests atomic.Int32
	var f *fixture
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); f.serve(w, r) })
	f.add()
	j := f.wait(store.Completed)
	j.State, j.CompletedAt, j.Received = store.Active, time.Time{}, 0
	if err := f.store.SaveJob(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.start()
	f.wait(store.Paused)
	if err := f.ResumeAll(t.Context(), store.Scope{}, store.Paused); err != nil {
		t.Fatal(err)
	}
	f.checkFile(f.wait(store.Completed))
	if n := requests.Load(); n != 1 {
		t.Errorf("downloaded %d times", n)
	}
}

func TestForeignFileIsKept(t *testing.T) {
	f := newFixture(t, 1, nil)
	mine := filepath.Join(f.dir, "Audio/Album [item]/SONG 0.mp3")
	if err := errors.Join(os.MkdirAll(filepath.Dir(mine), 0o755), os.WriteFile(mine, []byte("mine"), 0o644)); err != nil {
		t.Fatal(err)
	}
	f.add()
	j := f.wait(store.Completed)
	f.checkFile(j)
	if got, _ := os.ReadFile(mine); string(got) != "mine" || strings.EqualFold(filepath.Base(j.RelPath), "song 0.mp3") {
		t.Errorf("user file touched, saved as %s", j.RelPath)
	}
}

func TestBadContentIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(f *fixture) http.HandlerFunc
		message string
	}{
		"wrong checksum": {func(f *fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(bytes.Repeat([]byte("x"), len(f.content)))
			}
		}, "checksum"},
		"web page": {func(*fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>please log in</html>") }
		}, "instead of audio or video"},
		"too much data": {func(f *fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(append(bytes.Clone(f.content), "extra"...))
			}
		}, "more data"},
		"always truncated": {func(f *fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "audio/mpeg")
				_, _ = w.Write(f.content[:100])
			}
		}, "could not be reached"},
		"forbidden": {func(*fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
		}, "refused"},
		"always busy": {func(*fixture) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
		}, "could not be reached"},
	} {
		t.Run(name, func(t *testing.T) {
			var handler http.HandlerFunc
			f := newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) { handler(w, r) })
			handler = tc.handler(f)
			f.add()
			if j := f.wait(store.Failed); !strings.Contains(j.Message, tc.message) {
				t.Errorf("message %q", j.Message)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "Audio")); err == nil {
				t.Error("something was published")
			}
			// Once the source behaves, a retry succeeds.
			f.stop()
			handler = f.serve
			f.start()
			if err := f.Resume(t.Context(), f.job().ID); err != nil {
				t.Fatal(err)
			}
			f.checkFile(f.wait(store.Completed))
		})
	}
}

func TestStalledSourceIsAbandoned(t *testing.T) {
	var f *fixture
	var requests atomic.Int32
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			f.slowly(w, r, nil)
			return
		}
		f.serve(w, r)
	})
	f.StallTimeout = 300 * time.Millisecond
	f.add()
	f.checkFile(f.wait(store.Completed))
}

func TestRightsAreCheckedAgain(t *testing.T) {
	var requests atomic.Int32
	var f *fixture
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); f.serve(w, r) })
	item, _ := f.source.Details(t.Context(), "")
	f.source.change(func(i *provider.Item) { i.Rights = provider.Rights{Label: "Not permitted", Reason: "withdrawn"} })
	if _, err := f.Enqueue(t.Context(), []Selection{{item, item.Files[0]}}); err != nil {
		t.Fatal(err)
	}
	if j := f.wait(store.Failed); !strings.Contains(j.Message, "withdrawn") || requests.Load() != 0 {
		t.Errorf("%q after %d requests", j.Message, requests.Load())
	}
}

func TestLostDrivePausesAndWaits(t *testing.T) {
	var f *fixture
	release := make(chan struct{})
	f = newFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("Range") != "" {
			f.serve(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(f.content)))
		_, _ = w.Write(f.content[:1<<20])
		w.(http.Flusher).Flush()
		<-release
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write(f.content[1<<20 : 2<<20])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	f.add()
	f.waitProgress()
	marker := filepath.Join(f.dir, media.MarkerFile)
	if err := os.Rename(marker, marker+".away"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if j := f.wait(store.Paused); !strings.Contains(j.Message, "disconnected") {
		t.Errorf("%q", j.Message)
	}
	// Resuming without the drive keeps the job waiting instead of writing elsewhere.
	if err := f.ResumeAll(t.Context(), store.Scope{}, store.Paused); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if j := f.job(); j.State != store.Queued {
		t.Errorf("state %s", j.State)
	}
	if err := os.Rename(marker+".away", marker); err != nil {
		t.Fatal(err)
	}
	f.notify()
	f.checkFile(f.wait(store.Completed))
}

func TestFullDrivePauses(t *testing.T) {
	f := newFixture(t, 1, nil)
	f.add()
	f.wait(store.Completed)
	f.source.change(func(i *provider.Item) { i.Files[0].ID, i.Files[0].Canonical, i.Files[0].Title = "b.mp3", "test:b", "B" })
	f.add()
	f.drive.FreeSpace = func(string) (int64, error) { return 0, nil }
	// The queue may have been quicker than the drive filling up, which is fine.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if j := f.job(); j.State == store.Paused && strings.Contains(j.Message, "free space") || j.State == store.Completed {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Errorf("%+v", f.job())
}

func TestConcurrencyLimit(t *testing.T) {
	var f *fixture
	var now, peak atomic.Int32
	f = newFixture(t, 8, func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		f.serve(w, r)
	})
	f.add()
	deadline := time.Now().Add(60 * time.Second)
	for counts := map[store.State]int{}; counts[store.Completed] != 8; counts, _ = f.store.CountJobs(t.Context()) {
		if time.Now().After(deadline) {
			t.Fatalf("%v", counts)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if peak.Load() != 2 {
		t.Errorf("ran %d downloads at once, want 2", peak.Load())
	}
}

func TestBatchLimits(t *testing.T) {
	f := newFixture(t, 1, nil)
	item, _ := f.source.Details(t.Context(), "")
	sized := func(size int64, n int) []Selection {
		var batch []Selection
		for range n {
			file := item.Files[0]
			file.Size = size
			batch = append(batch, Selection{item, file})
		}
		return batch
	}
	blocked := item
	blocked.Rights = provider.Rights{Reason: "no"}
	for name, batch := range map[string][]Selection{
		"empty": nil, "too many": sized(1, 26), "file too large": sized(21*gigabyte, 1), "batch too large": sized(18*gigabyte, 3), "not eligible": {{blocked, item.Files[0]}},
	} {
		if n, err := f.Enqueue(t.Context(), batch); n != 0 || err == nil {
			t.Errorf("%s: queued %d, %v", name, n, err)
		} else if _, ok := errors.AsType[*RejectedError](err); !ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.drive.FreeSpace = func(string) (int64, error) { return 11 * gigabyte, nil }
	if _, err := f.Enqueue(t.Context(), sized(2*gigabyte, 1)); err == nil {
		t.Error("ignored the free space reserve")
	}
}

func BenchmarkDownload(b *testing.B) {
	content := noise(64 << 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
	}))
	defer server.Close()
	dir, cfg := b.TempDir(), b.TempDir()
	if err := os.WriteFile(filepath.Join(dir, media.MarkerFile), []byte("d"), 0o644); err != nil {
		b.Fatal(err)
	}
	s, err := store.Open(b.Context(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	sum := sha1.Sum(content)
	src := &source{url: server.URL, item: provider.Item{ID: "i", Title: "T", Kind: provider.Audio, Rights: provider.Rights{Eligible: true}, Files: []provider.File{
		{ID: "f", Size: int64(len(content)), SHA1: hex.EncodeToString(sum[:])},
	}}}
	drive := media.NewDrive(dir, "d")
	m := NewManager(s, drive, []provider.Provider{src}, slog.New(slog.DiscardHandler))
	b.SetBytes(int64(len(content)))
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		job := store.Job{ID: fmt.Sprint(i), ProviderID: "test", FileID: "f", RelPath: fmt.Sprintf("Audio/%d/x.mp3", i), Expected: int64(len(content)), SHA1: hex.EncodeToString(sum[:])}
		settings := store.DefaultSettings()
		settings.MinFreeGB = 0
		if err := m.download(b.Context(), &job, settings); err != nil {
			b.Fatal(err)
		}
		os.RemoveAll(filepath.Join(dir, "Audio"))
	}
}

func TestSavedFileIsNotDownloadedAgainAfterClearing(t *testing.T) {
	f := newFixture(t, 1, nil)
	// Like the Library of Congress, which supplies no checksums.
	f.source.change(func(i *provider.Item) { i.Files[0].SHA1, i.Files[0].URL = "", "https://x.example/f0.mp3" })
	f.add()
	j := f.wait(store.Completed)
	if err := f.store.ClearFinished(t.Context()); err != nil {
		t.Fatal(err)
	}
	item, _ := f.source.Details(t.Context(), "")
	again := []Selection{{item, item.Files[0]}}
	if n, err := f.Enqueue(t.Context(), again); n != 0 || err != nil {
		t.Errorf("queued a saved file: %d, %v", n, err)
	}
	if err := os.Remove(filepath.Join(f.dir, j.RelPath)); err != nil {
		t.Fatal(err)
	}
	if n, err := f.Enqueue(t.Context(), again); n != 1 || err != nil {
		t.Errorf("could not download a deleted file again: %d, %v", n, err)
	}
	f.checkFile(f.wait(store.Completed))
}
