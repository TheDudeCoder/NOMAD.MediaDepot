// Package download runs the persistent download queue.
package download

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	gigabyte = 1 << 30
	// MaxConcurrent is the hard limit on simultaneous downloads.
	MaxConcurrent = 4
	idlePoll      = 15 * time.Second
)

// Progress is a live snapshot of a running download.
type Progress struct {
	Received, Total int64
	BytesPerSecond  float64
}

type running struct {
	cancel context.CancelFunc
	// stopAs is the state the user asked for, or empty.
	stopAs   store.State
	job      store.Job // as it was when it started
	progress Progress
}

// Manager owns the queue. Its methods are safe for concurrent use.
type Manager struct {
	store     *store.Store
	drive     *media.Drive
	providers []provider.Provider
	log       *slog.Logger

	// Timing, shortened by tests.
	RetryBase     time.Duration
	CheckInterval time.Duration
	StallTimeout  time.Duration

	wake    chan struct{}
	mu      sync.Mutex
	running map[string]*running
	enqueue sync.Mutex
}

// NewManager returns a manager. Call Run to start working.
func NewManager(s *store.Store, d *media.Drive, providers []provider.Provider, log *slog.Logger) *Manager {
	return &Manager{
		store: s, drive: d, providers: providers, log: log,
		RetryBase: 2 * time.Second, CheckInterval: 3 * time.Second, StallTimeout: time.Minute,
		wake: make(chan struct{}, 1), running: map[string]*running{},
	}
}

func (m *Manager) provider(id string) provider.Provider {
	i := slices.IndexFunc(m.providers, func(p provider.Provider) bool { return p.Info().ID == id })
	if i < 0 {
		return nil
	}
	return m.providers[i]
}

// Run works on the queue until ctx ends, then waits for running downloads to
// save their state.
func (m *Manager) Run(ctx context.Context) {
	if n, err := m.store.RecoverInterrupted(ctx); err != nil {
		m.log.Error("Could not recover interrupted downloads", "event", event.QueueError, "error", err)
	} else if n > 0 {
		m.log.Warn("Paused interrupted downloads", "event", event.DownloadInterrupted, "count", n)
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	ticker := time.NewTicker(idlePoll)
	defer ticker.Stop()
	for {
		if err := m.startQueued(ctx, &workers); err != nil && ctx.Err() == nil {
			m.log.Error("Could not read the download queue", "event", event.QueueError, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-ticker.C:
		}
	}
}

func (m *Manager) notify() {
	select {
	case m.wake <- struct{}{}:
	default: // a wake-up is already pending
	}
}

func (m *Manager) startQueued(ctx context.Context, workers *sync.WaitGroup) error {
	counts, err := m.store.CountJobs(ctx)
	if err != nil || counts[store.Queued] == 0 {
		return err
	}
	settings, err := m.store.Settings(ctx)
	if err != nil {
		return err
	}
	// While the drive is missing, queued jobs wait and start by themselves when it returns.
	if m.drive.Check() != nil { // logs the reason
		return nil
	}
	for {
		m.mu.Lock()
		if len(m.running) >= min(max(settings.ConcurrentDownloads, 1), MaxConcurrent) || ctx.Err() != nil {
			m.mu.Unlock()
			return nil
		}
		// Claiming under the lock means a stop request always finds the job either queued or running.
		job, err := m.store.Claim(ctx)
		if err != nil {
			m.mu.Unlock()
			if errors.Is(err, store.ErrNoRecord) {
				return nil
			}
			return err
		}
		jobCtx, cancel := context.WithCancel(ctx)
		m.running[job.ID] = &running{cancel: cancel, job: job, progress: Progress{Received: job.Received, Total: job.Expected}}
		m.mu.Unlock()

		workers.Go(func() {
			defer cancel()
			m.work(jobCtx, job, settings)
			m.notify()
		})
	}
}

// Progress returns the live progress of a running job.
func (m *Manager) Progress(id string) (Progress, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.running[id]
	if !ok {
		return Progress{}, false
	}
	return r.progress, true
}

// TitleProgress adds up the live progress of an item's running jobs.
func (m *Manager) TitleProgress(scope store.Scope) Progress {
	m.mu.Lock()
	defer m.mu.Unlock()
	var sum Progress
	for _, r := range m.running {
		if scope.Has(r.job) {
			sum.Received += r.progress.Received
			sum.Total += r.progress.Total
			sum.BytesPerSecond += r.progress.BytesPerSecond
		}
	}
	return sum
}

func (m *Manager) report(id string, p Progress) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.running[id]; ok {
		r.progress = p
	}
}

// reservedBytes sums what other running downloads still have to write.
func (m *Manager) reservedBytes(except string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, r := range m.running {
		if id != except {
			n += max(0, r.progress.Total-r.progress.Received)
		}
	}
	return n
}

// Pause stops a queued or running job, keeping its partial file.
func (m *Manager) Pause(ctx context.Context, id string) error {
	return m.stop(ctx, id, store.Paused, store.Queued)
}

// Cancel stops an unfinished job and deletes its partial file.
func (m *Manager) Cancel(ctx context.Context, id string) error {
	return m.stop(ctx, id, store.Canceled, store.Queued, store.Paused, store.Failed)
}

func (m *Manager) stop(ctx context.Context, id string, to store.State, from ...store.State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.running[id]; ok {
		r.stopAs = to
		r.cancel()
		return nil
	}
	moved, err := m.store.Move(ctx, id, to, from...)
	if err != nil || !moved || to != store.Canceled {
		return err
	}
	job, err := m.store.Job(ctx, id)
	if err != nil {
		return err
	}
	m.discard(&job)
	return m.store.SaveJob(ctx, job)
}

// Resume queues a paused, failed or canceled job again.
func (m *Manager) Resume(ctx context.Context, id string) error {
	_, err := m.store.Move(ctx, id, store.Queued, store.Paused, store.Failed, store.Canceled)
	m.notify()
	return err
}

// PauseAll stops the queued and running jobs in the scope, keeping their partial files.
func (m *Manager) PauseAll(ctx context.Context, scope store.Scope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopAll(ctx, scope, store.Paused, store.Queued)
}

// CancelAll stops the unfinished jobs in the scope and deletes their partial files.
func (m *Manager) CancelAll(ctx context.Context, scope store.Scope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs, err := m.store.Jobs(ctx, scope, -1)
	if err != nil {
		return err
	}
	if err := m.stopAll(ctx, scope, store.Canceled, store.Queued, store.Paused, store.Failed); err != nil {
		return err
	}
	for _, job := range jobs {
		if job.State != store.Queued && job.State != store.Paused && job.State != store.Failed {
			continue // running jobs clean up when they stop
		}
		if err := m.drive.RemovePartial(job.ID); err != nil {
			m.log.Warn("Could not delete partial files", "event", event.PartialNotDeleted, "item", scope.ItemID, "error", err)
			break // most likely the drive is gone, so the others would fail too
		}
	}
	return nil
}

// stopAll needs the lock, so that no job in the scope starts in between.
func (m *Manager) stopAll(ctx context.Context, scope store.Scope, to store.State, from ...store.State) error {
	if err := m.store.MoveAll(ctx, scope, to, from...); err != nil {
		return err
	}
	for _, r := range m.running {
		if scope.Has(r.job) {
			r.stopAs = to
			r.cancel()
		}
	}
	return nil
}

// ResumeAll queues the jobs in the scope that are in one of the from states again.
func (m *Manager) ResumeAll(ctx context.Context, scope store.Scope, from ...store.State) error {
	err := m.store.MoveAll(ctx, scope, store.Queued, from...)
	m.notify()
	return err
}

// Selection is a chosen file of an item.
type Selection struct {
	Item provider.Item
	File provider.File
}

// RejectedError explains why a whole batch was refused. Its message is suitable for users.
type RejectedError struct{ Message string }

func (e *RejectedError) Error() string { return e.Message }

func rejected(format string, args ...any) error {
	return &RejectedError{fmt.Sprintf(format, args...)}
}

// Enqueue checks the limits for a whole batch and then queues it. It returns
// how many files were added; the others were already listed or saved. Rights are checked
// again from fresh metadata when each download starts.
func (m *Manager) Enqueue(ctx context.Context, batch []Selection) (int, error) {
	settings, err := m.store.Settings(ctx)
	if err != nil {
		return 0, err
	}
	if len(batch) == 0 {
		return 0, rejected("Choose at least one file.")
	}
	if len(batch) > settings.MaxFilesPerBatch {
		return 0, rejected("You chose %d files, but the limit is %d per batch. You can change it in Settings.", len(batch), settings.MaxFilesPerBatch)
	}
	var total int64
	for _, s := range batch {
		if !s.Item.Rights.Eligible {
			return 0, rejected("%s: %s", s.Item.Title, s.Item.Rights.Reason)
		}
		if s.File.Size > int64(settings.MaxFileGB)*gigabyte {
			return 0, rejected("%s is larger than the %d GB per-file limit in Settings.", s.File.Title, settings.MaxFileGB)
		}
		total += s.File.Size
	}
	if total > int64(settings.MaxBatchGB)*gigabyte {
		return 0, rejected("This batch is larger than the %d GB limit in Settings.", settings.MaxBatchGB)
	}

	m.enqueue.Lock()
	defer m.enqueue.Unlock()
	outstanding, err := m.store.OutstandingBytes(ctx)
	if err != nil {
		return 0, err
	}
	if err := m.drive.Require(total + outstanding + int64(settings.MinFreeGB)*gigabyte); err != nil {
		return 0, err
	}
	saved, err := m.drive.SavedURLs()
	if err != nil {
		return 0, err
	}
	added := 0
	for _, s := range batch {
		if saved[s.File.URL] {
			continue
		}
		ok, err := m.add(ctx, s)
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	m.notify()
	return added, nil
}

func (m *Manager) add(ctx context.Context, s Selection) (bool, error) {
	job, err := m.store.JobByCanonical(ctx, s.File.Canonical)
	if err == nil {
		if job.State == store.Completed {
			if existing, _, err := m.drive.Find(job.RelPath); err != nil || existing != "" {
				return false, err
			}
			// The user removed the file and wants it again.
			return m.store.Move(ctx, job.ID, store.Queued, store.Completed)
		}
		return m.store.Move(ctx, job.ID, store.Queued, store.Failed, store.Canceled)
	}
	if !errors.Is(err, store.ErrNoRecord) {
		return false, err
	}

	rel := media.PathFor(s.Item, s.File)
	if taken, err := m.store.PathTaken(ctx, rel); err != nil {
		return false, err
	} else if taken {
		rel = media.Alternative(rel, s.File.ID)
	}
	return m.store.AddJob(ctx, store.Job{
		ID: rand.Text(), ProviderID: s.Item.ProviderID, ItemID: s.Item.ID, FileID: s.File.ID, Canonical: s.File.Canonical,
		Title: s.Item.Title, FileTitle: s.File.Title, Kind: s.Item.Kind, SourceURL: s.Item.SourceURL,
		RightsLabel: s.Item.Rights.Label, LicenseURL: s.Item.Rights.LicenseURL,
		RelPath: rel, Expected: s.File.Size, SHA1: s.File.SHA1,
	})
}
