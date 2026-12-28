package download

import (
	"context"
	"crypto/sha1" //nolint:gosec // integrity check against the source's own checksum
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/media"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/store"
)

const (
	maxAttempts = 4
	maxDuration = 24 * time.Hour
	bufferSize  = 128 << 10
)

// networkError is a failure worth retrying.
type networkError struct {
	err        error
	retryAfter string
}

func (e *networkError) Error() string { return e.err.Error() }
func (e *networkError) Unwrap() error { return e.err }

var errTooLong = errors.New("download exceeded its time limit")

// work carries one claimed job to its next resting state and saves it.
func (m *Manager) work(ctx context.Context, job store.Job, settings store.Settings) {
	log := m.log.With("job", job.ID, "provider", job.ProviderID, "item", job.ItemID)
	limited, cancel := context.WithTimeoutCause(ctx, maxDuration, errTooLong)
	defer cancel()
	log.Info("Download started", "event", event.DownloadStarted, "path", job.RelPath, "resume_at", job.Received)
	err := m.download(limited, &job, settings)

	m.mu.Lock()
	stopAs := m.running[job.ID].stopAs
	m.mu.Unlock()

	var refused *provider.RefusedError
	var unavailable *media.UnavailableError
	var network *networkError
	var pathErr *fs.PathError
	id := event.Unexpected
	switch {
	case err == nil:
		job.State, job.Message, job.CompletedAt = store.Completed, "", time.Now()
		log.Info("Download completed", "event", event.DownloadCompleted, "path", job.RelPath, "bytes", job.Received)
	case ctx.Err() != nil && stopAs != "":
		id, job.State, job.Message = event.DownloadStopped, stopAs, ""
	case ctx.Err() != nil:
		id, job.State, job.Message = event.DownloadInterrupted, store.Paused, store.InterruptedMessage
	case context.Cause(limited) == errTooLong:
		id, job.State, job.Message = event.DownloadTooLong, store.Failed, "The download took longer than 24 hours."
	case errors.As(err, &refused):
		id, job.State, job.Message = event.DownloadRefused, store.Failed, refused.Message
	case errors.Is(err, provider.ErrNotFound):
		id, job.State, job.Message = event.SourceNotFound, store.Failed, "The source no longer has this title."
	case errors.As(err, &unavailable):
		id, job.State, job.Message = unavailable.Event, store.Paused, unavailable.Message
	case errors.As(err, &network):
		id, job.State, job.Message = event.SourceUnreachable, store.Failed, "The source could not be reached. Check the internet connection, then retry."
	case errors.As(err, &pathErr) || errors.Is(err, fs.ErrExist):
		id, job.State, job.Message = event.DriveError, store.Paused, "The media drive reported an error. Check that it is connected and not full, then resume."
	default:
		job.State, job.Message = store.Failed, "Something unexpected went wrong. The application log has details."
	}
	switch {
	case err == nil:
	case ctx.Err() != nil: // by the user or a restart, which is no problem
		log.Info("Download stopped", "event", id, "state", job.State)
	default:
		job.Message = event.Show(job.Message, id)
		log.Warn("Download stopped by a problem", "event", id, "state", job.State, "error", err)
	}
	if job.State == store.Canceled {
		m.discard(&job)
	}

	// Save and unregister together, so a stop request cannot fall in between.
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer done()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.store.SaveJob(saveCtx, job); err != nil {
		log.Error("Could not save the download's result; it will be recovered at the next start", "event", event.QueueError, "error", err)
	}
	delete(m.running, job.ID)
}

// discard deletes a job's partial file and forgets its progress.
func (m *Manager) discard(job *store.Job) {
	if err := m.drive.RemovePartial(job.ID); err != nil {
		m.log.Warn("Could not delete a partial file", "event", event.PartialNotDeleted, "job", job.ID, "error", err)
	}
	job.Received, job.ETag, job.LastModified = 0, "", ""
}

func (m *Manager) download(ctx context.Context, job *store.Job, settings store.Settings) error {
	reserve := int64(settings.MinFreeGB) * gigabyte
	if err := m.drive.Require(reserve); err != nil {
		return err
	}
	p := m.provider(job.ProviderID)
	if p == nil {
		return provider.Refusedf("This source is no longer supported.")
	}
	item, err := p.Details(ctx, job.ItemID)
	if err != nil {
		if _, ok := errors.AsType[*provider.RefusedError](err); ok || errors.Is(err, provider.ErrNotFound) {
			return err
		}
		return &networkError{err: err}
	}
	if !item.Rights.Eligible {
		return provider.Refusedf("%s: %s", item.Rights.Label, item.Rights.Reason)
	}
	var file provider.File
	for _, f := range item.Files {
		if f.ID == job.FileID {
			file = f
		}
	}
	if file.ID == "" {
		return provider.Refusedf("The source no longer offers this file for download.")
	}
	if file.Size > int64(settings.MaxFileGB)*gigabyte {
		return provider.Refusedf("The file is larger than the %d GB limit in Settings.", settings.MaxFileGB)
	}
	if job.SHA1 != file.SHA1 || job.Expected != file.Size {
		// The source replaced the file, so a partial one belongs to other content.
		m.discard(job)
		job.SHA1, job.Expected = file.SHA1, file.Size
	}

	done, err := m.alreadyPublished(ctx, job)
	if err != nil {
		return err
	}
	if !done {
		if err := m.drive.CheckFolder(job.RelPath); err != nil {
			return err
		}
		t := transfer{m: m, job: job, provider: p, file: file, reserve: reserve, maximum: int64(settings.MaxFileGB) * gigabyte}
		if err := t.runWithRetries(ctx); err != nil {
			return err
		}
		if err := m.verify(ctx, job); err != nil {
			return err
		}
		if err := m.drive.Publish(job.ID, job.RelPath); err != nil {
			return err
		}
	}
	return m.drive.WriteSidecars(item, file, job.RelPath)
}

// alreadyPublished recognizes a file finished just before a crash or by an
// earlier installation. If a different file has the name, the job gets another.
func (m *Manager) alreadyPublished(ctx context.Context, job *store.Job) (bool, error) {
	for _, rel := range []string{job.RelPath, media.Alternative(job.RelPath, job.FileID)} {
		existing, size, err := m.drive.Find(rel)
		if err != nil {
			return false, err
		}
		if existing == "" {
			job.RelPath = rel
			return false, m.store.SaveJob(ctx, *job)
		}
		if job.SHA1 != "" && size == job.Expected {
			r, err := m.drive.Read(existing)
			if err != nil {
				return false, err
			}
			sum, err := hash(ctx, r)
			if err != nil {
				return false, err
			}
			if sum == job.SHA1 {
				job.RelPath, job.Received = rel, size
				return true, nil
			}
		}
	}
	return false, provider.Refusedf("Different files with this name already exist. Nothing was overwritten.")
}

func (m *Manager) verify(ctx context.Context, job *store.Job) error {
	r, err := m.drive.ReadPartial(job.ID)
	if err != nil {
		return err
	}
	size, err := m.drive.PartialSize(job.ID)
	valid := size > 0 && (job.Expected == 0 || size == job.Expected)
	if err == nil && valid && job.SHA1 != "" {
		var sum string
		sum, err = hash(ctx, r)
		valid = sum == job.SHA1
	} else {
		r.Close()
	}
	if err != nil {
		return err
	}
	if !valid {
		m.discard(job)
		return provider.Refusedf("The downloaded file did not match the source's size or checksum, so it was discarded. Retry to download it again.")
	}
	return nil
}

// hash reads r to the end and closes it.
func hash(ctx context.Context, r io.ReadCloser) (string, error) {
	defer r.Close()
	h := sha1.New() //nolint:gosec // see import
	_, err := io.CopyBuffer(struct{ io.Writer }{h}, readerFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return r.Read(p)
	}), make([]byte, bufferSize))
	return hex.EncodeToString(h.Sum(nil)), err
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// transfer moves one file from the source into the job's partial file.
type transfer struct {
	m                *Manager
	job              *store.Job
	provider         provider.Provider
	file             provider.File
	reserve, maximum int64
}

func (t *transfer) runWithRetries(ctx context.Context) error {
	for attempt := 1; ; attempt++ {
		before := t.job.Received
		err := t.once(ctx)
		network, retry := errors.AsType[*networkError](err)
		if !retry || ctx.Err() != nil {
			return err
		}
		if t.job.Received > before {
			attempt = 1 // it is getting somewhere
		}
		if attempt >= maxAttempts {
			return err
		}
		t.m.log.Warn("Transfer interrupted, trying again", "event", event.TransferRetry, "job", t.job.ID, "attempt", attempt, "error", err)
		if err := provider.Sleep(ctx, provider.Backoff(t.m.RetryBase, attempt, network.retryAfter)); err != nil {
			return err
		}
	}
}

func (t *transfer) once(ctx context.Context) error {
	job := t.job
	offset, err := t.m.drive.PartialSize(job.ID)
	if err != nil {
		return err
	}
	if offset > 0 && offset == job.Expected {
		job.Received = offset
		return nil
	}
	validator := job.ETag
	if validator == "" {
		validator = job.LastModified
	}
	resume := offset > 0 && validator != "" && (job.Expected == 0 || offset < job.Expected)
	header := http.Header{"Accept-Encoding": {"identity"}}
	if resume {
		header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		header.Set("If-Range", validator)
	}

	// The watchdog cancels the request if the source goes silent.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(t.m.StallTimeout, cancel)
	defer watchdog.Stop()
	resp, err := t.provider.Open(reqCtx, t.file, header)
	if err != nil {
		if _, ok := errors.AsType[*provider.RefusedError](err); ok {
			return err
		}
		return &networkError{err: err}
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent && resume:
		if !continues(resp, offset, job) {
			t.m.discard(job)
			return &networkError{err: errors.New("the source changed the file, starting over")}
		}
	case resp.StatusCode == http.StatusOK:
		offset = 0
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && resume:
		t.m.discard(job)
		return &networkError{err: errors.New("the source rejected the resume position, starting over")}
	case provider.IsTransient(resp.StatusCode):
		return &networkError{err: fmt.Errorf("source answered %d", resp.StatusCode), retryAfter: resp.Header.Get("Retry-After")}
	default:
		return provider.Refusedf("The source refused the download (error %d).", resp.StatusCode)
	}
	if err := checkType(resp.Header.Get("Content-Type")); err != nil {
		return err
	}

	total := job.Expected
	if total == 0 && resp.ContentLength > 0 {
		total = offset + resp.ContentLength
	}
	if total > t.maximum {
		return provider.Refusedf("The file is larger than the per-file limit in Settings.")
	}
	if err := t.m.drive.Require(t.reserve + t.m.reservedBytes(job.ID) + max(0, total-offset)); err != nil {
		return err
	}
	job.ETag, job.LastModified = strongETag(resp), resp.Header.Get("Last-Modified")
	job.Received = offset
	t.m.report(job.ID, Progress{Received: offset, Total: total})
	if err := t.m.store.SaveJob(ctx, *job); err != nil {
		return err
	}
	return t.copy(ctx, resp.Body, watchdog, total)
}

func (t *transfer) copy(ctx context.Context, body io.Reader, watchdog *time.Timer, total int64) (err error) {
	job := t.job
	out, err := t.m.drive.OpenPartial(job.ID, job.Received)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()

	buf := make([]byte, bufferSize)
	last, lastBytes := time.Now(), job.Received
	for {
		watchdog.Reset(t.m.StallTimeout)
		n, readErr := body.Read(buf)
		if n > 0 {
			if job.Received+int64(n) > t.maximum || (total > 0 && job.Received+int64(n) > total) {
				t.m.discardLater(job)
				return provider.Refusedf("The source sent more data than it announced, or the file passed the size limit.")
			}
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
			job.Received += int64(n)
		}
		if elapsed := time.Since(last); elapsed >= t.m.CheckInterval {
			t.m.report(job.ID, Progress{Received: job.Received, Total: total, BytesPerSecond: float64(job.Received-lastBytes) / elapsed.Seconds()})
			last, lastBytes = time.Now(), job.Received
			if err := t.m.drive.Require(t.reserve); err != nil {
				return err
			}
			if err := t.m.store.SaveJob(ctx, *job); err != nil {
				return err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return &networkError{err: readErr}
		}
	}
	if total > 0 && job.Received < total {
		return &networkError{err: errors.New("the connection closed before the file was complete")}
	}
	return out.Sync()
}

// discardLater forgets progress so that a retry starts from the beginning.
func (m *Manager) discardLater(job *store.Job) { job.ETag, job.LastModified, job.Received = "", "", 0 }

// continues checks that a partial response extends exactly the file we have.
func continues(resp *http.Response, offset int64, job *store.Job) bool {
	var from, to, total int64
	if n, _ := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &total); n < 2 || from != offset {
		return false
	}
	etag := resp.Header.Get("ETag")
	return (job.Expected == 0 || total == 0 || total == job.Expected) && (job.ETag == "" || etag == "" || etag == job.ETag)
}

func strongETag(resp *http.Response) string {
	if tag := resp.Header.Get("ETag"); !strings.HasPrefix(tag, "W/") {
		return tag
	}
	return ""
}

func checkType(header string) error {
	kind, _, err := mime.ParseMediaType(header)
	if header == "" || (err == nil && (path.Dir(kind) == "video" || path.Dir(kind) == "audio" ||
		kind == "application/octet-stream" || kind == "application/ogg" || kind == "application/mp4")) {
		return nil
	}
	return provider.Refusedf("The source sent %q instead of audio or video.", kind)
}
