package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/provider"
)

// State is a step in the life of a job.
type State string

// The job states. Only Active jobs are being worked on.
const (
	Queued    State = "queued"
	Active    State = "active"
	Paused    State = "paused"
	Completed State = "completed"
	Failed    State = "failed"
	Canceled  State = "canceled"
)

// InterruptedMessage explains jobs that were cut off by a shutdown or crash.
const InterruptedMessage = "Interrupted when Media Depot stopped. Resume when ready."

// Job is one file to download.
type Job struct {
	ID          string
	ProviderID  string
	ItemID      string
	FileID      string
	Canonical   string
	Title       string
	FileTitle   string
	Kind        provider.Kind
	SourceURL   string
	RightsLabel string
	LicenseURL  string
	// RelPath is the destination below the media folder, with forward slashes.
	RelPath  string
	State    State
	Message  string
	Expected int64
	Received int64
	SHA1     string
	// ETag and LastModified identify the version a partial file belongs to.
	ETag         string
	LastModified string
	Created      time.Time
	CompletedAt  time.Time
}

const jobColumns = `id, provider_id, item_id, file_id, canonical, title, file_title, kind, source_url, rights_label, license_url,
	rel_path, state, message, expected_bytes, received_bytes, sha1, etag, last_modified, created_at, completed_at`

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var created, completed int64
	err := row.Scan(&j.ID, &j.ProviderID, &j.ItemID, &j.FileID, &j.Canonical, &j.Title, &j.FileTitle, &j.Kind, &j.SourceURL, &j.RightsLabel, &j.LicenseURL,
		&j.RelPath, &j.State, &j.Message, &j.Expected, &j.Received, &j.SHA1, &j.ETag, &j.LastModified, &created, &completed)
	j.Created = time.Unix(created, 0).UTC()
	if completed > 0 {
		j.CompletedAt = time.Unix(completed, 0).UTC()
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoRecord
	}
	return j, err
}

// AddJob queues a new job. It reports false if the same file or destination is already listed.
func (s *Store) AddJob(ctx context.Context, j Job) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO jobs (`+jobColumns+`) VALUES (`+placeholders(21)+`) ON CONFLICT DO NOTHING`,
		j.ID, j.ProviderID, j.ItemID, j.FileID, j.Canonical, j.Title, j.FileTitle, j.Kind, j.SourceURL, j.RightsLabel, j.LicenseURL,
		j.RelPath, Queued, "", j.Expected, 0, j.SHA1, "", "", time.Now().Unix(), 0)
	return changed(res, err)
}

// Job returns one job, or ErrNoRecord.
func (s *Store) Job(ctx context.Context, id string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE id = ?", id))
}

// JobByCanonical finds the job for a file, whichever provider it came through.
func (s *Store) JobByCanonical(ctx context.Context, canonical string) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE canonical = ?", canonical))
}

// PathTaken reports whether a job already owns a destination.
func (s *Store) PathTaken(ctx context.Context, relPath string) (bool, error) {
	var taken bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM jobs WHERE rel_path = ?)", relPath).Scan(&taken)
	return taken, err
}

// Jobs lists jobs: unfinished ones first, then the newest.
func (s *Store) Jobs(ctx context.Context, limit, offset int) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs
		ORDER BY CASE state WHEN 'active' THEN 0 WHEN 'queued' THEN 1 WHEN 'paused' THEN 2 WHEN 'failed' THEN 2 ELSE 3 END,
			CASE WHEN state IN ('active', 'queued') THEN seq ELSE -seq END
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// CountJobs returns the number of jobs per state.
func (s *Store) CountJobs(ctx context.Context) (map[State]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT state, COUNT(*) FROM jobs GROUP BY state")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[State]int{}
	for rows.Next() {
		var state State
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		counts[state] = n
	}
	return counts, rows.Err()
}

// OutstandingBytes sums what unfinished jobs still have to write.
func (s *Store) OutstandingBytes(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(MAX(expected_bytes - received_bytes, 0)), 0) FROM jobs
		WHERE state IN ('queued', 'active', 'paused')`).Scan(&n)
	return n, err
}

// Claim marks the oldest queued job active and returns it, or ErrNoRecord.
func (s *Store) Claim(ctx context.Context) (Job, error) {
	return scanJob(s.db.QueryRowContext(ctx, `UPDATE jobs SET state = 'active', message = ''
		WHERE seq = (SELECT seq FROM jobs WHERE state = 'queued' ORDER BY seq LIMIT 1) RETURNING `+jobColumns))
}

// SaveJob stores what a running download learned: progress, outcome and destination.
func (s *Store) SaveJob(ctx context.Context, j Job) error {
	var completed int64
	if !j.CompletedAt.IsZero() {
		completed = j.CompletedAt.Unix()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET state = ?, message = ?, rel_path = ?, expected_bytes = ?, received_bytes = ?,
		sha1 = ?, etag = ?, last_modified = ?, completed_at = ? WHERE id = ?`,
		j.State, j.Message, j.RelPath, j.Expected, j.Received, j.SHA1, j.ETag, j.LastModified, completed, j.ID)
	return err
}

// Move changes a job's state if it is currently in one of the from states.
func (s *Store) Move(ctx context.Context, id string, to State, from ...State) (bool, error) {
	args := []any{to, id}
	for _, f := range from {
		args = append(args, f)
	}
	return changed(s.db.ExecContext(ctx, "UPDATE jobs SET state = ?, message = '' WHERE id = ? AND state IN ("+placeholders(len(from))+")", args...))
}

// ResumeAll queues every paused job.
func (s *Store) ResumeAll(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET state = 'queued', message = '' WHERE state = 'paused'")
	return err
}

// RecoverInterrupted pauses jobs that a crash left active.
func (s *Store) RecoverInterrupted(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE jobs SET state = 'paused', message = ? WHERE state = 'active'", InterruptedMessage)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClearFinished removes completed and canceled jobs from the list. It never touches files.
func (s *Store) ClearFinished(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM jobs WHERE state IN ('completed', 'canceled')")
	return err
}

// ForgetCompleted removes the entry of a finished download whose file was deleted.
func (s *Store) ForgetCompleted(ctx context.Context, relPath string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM jobs WHERE rel_path = ? AND state = 'completed'", relPath)
	return err
}
