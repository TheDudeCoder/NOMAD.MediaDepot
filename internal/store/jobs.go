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

// scanJob reads the job columns and then any others.
func scanJob(row interface{ Scan(...any) error }, others ...any) (Job, error) {
	var j Job
	var created, completed int64
	err := row.Scan(append([]any{&j.ID, &j.ProviderID, &j.ItemID, &j.FileID, &j.Canonical, &j.Title, &j.FileTitle, &j.Kind, &j.SourceURL, &j.RightsLabel, &j.LicenseURL,
		&j.RelPath, &j.State, &j.Message, &j.Expected, &j.Received, &j.SHA1, &j.ETag, &j.LastModified, &created, &completed}, others...)...)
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

// Scope limits something to the jobs of one item. The zero value means all jobs.
type Scope struct{ ProviderID, ItemID string }

// Has reports whether the job is in the scope.
func (c Scope) Has(j Job) bool {
	return c == Scope{} || (c.ProviderID == j.ProviderID && c.ItemID == j.ItemID)
}

const inScope = `(? = '' OR (provider_id = ? AND item_id = ?))`

func (c Scope) args() []any { return []any{c.ItemID, c.ProviderID, c.ItemID} }

// Jobs lists up to limit jobs, or all if limit is negative: running and failed ones first, finished ones last.
func (s *Store) Jobs(ctx context.Context, scope Scope, limit int) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE `+inScope+`
		ORDER BY CASE state WHEN 'active' THEN 0 WHEN 'failed' THEN 1 WHEN 'queued' THEN 2 WHEN 'paused' THEN 3 WHEN 'completed' THEN 4 ELSE 5 END, seq
		LIMIT ?`, append(scope.args(), limit)...)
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

// Title sums up the jobs of one item. Its Job is one of them, or the only one
// if Files is 1, except that Message explains why any of them failed or paused.
type Title struct {
	Job
	Files, Active, Queued, Paused, Failed, Completed, Canceled int
	// Size and Done are in bytes and leave out canceled files.
	Size, Done int64
	// UnknownSizes counts the unfinished files whose size the source did not state.
	UnknownSizes int
	// LastCompleted is when its latest file was finished.
	LastCompleted time.Time
}

const unfinished = `SUM(state NOT IN ('completed', 'canceled'))`

// Titles lists items that have unfinished jobs, in the order of the queue, or
// those with finished ones only, the latest first.
func (s *Store) Titles(ctx context.Context, finished bool, limit, offset int) ([]Title, error) {
	which, order := unfinished+" > 0", `CASE WHEN SUM(state = 'active') > 0 THEN 0 WHEN SUM(state = 'queued') > 0 THEN 1 ELSE 2 END, MIN(seq)`
	if finished {
		which, order = unfinished+" = 0", `MAX(MAX(completed_at), MAX(created_at)) DESC, MAX(seq) DESC`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+`, COUNT(*), SUM(state = 'active'), SUM(state = 'queued'), SUM(state = 'paused'),
			SUM(state = 'failed'), SUM(state = 'completed'), SUM(state = 'canceled'),
			SUM(CASE state WHEN 'canceled' THEN 0 WHEN 'completed' THEN received_bytes ELSE expected_bytes END),
			SUM(CASE state WHEN 'canceled' THEN 0 ELSE received_bytes END),
			SUM(expected_bytes = 0 AND state NOT IN ('completed', 'canceled')), MAX(completed_at),
			COALESCE(MAX(CASE state WHEN 'failed' THEN message END), MAX(CASE state WHEN 'paused' THEN message END), '')
		FROM jobs GROUP BY provider_id, item_id HAVING `+which+` ORDER BY `+order+` LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var titles []Title
	for rows.Next() {
		var t Title
		var last int64
		var message string
		t.Job, err = scanJob(rows, &t.Files, &t.Active, &t.Queued, &t.Paused, &t.Failed, &t.Completed, &t.Canceled, &t.Size, &t.Done, &t.UnknownSizes, &last, &message)
		if err != nil {
			return nil, err
		}
		t.Message = message
		if last > 0 {
			t.LastCompleted = time.Unix(last, 0).UTC()
		}
		titles = append(titles, t)
	}
	return titles, rows.Err()
}

// CountUnfinishedTitles returns how many items have unfinished jobs.
func (s *Store) CountUnfinishedTitles(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM jobs WHERE state NOT IN ('completed', 'canceled') GROUP BY provider_id, item_id)`).Scan(&n)
	return n, err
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

// MoveAll changes the state of every job in the scope that is in one of the
// from states. Canceled jobs also forget their progress.
func (s *Store) MoveAll(ctx context.Context, scope Scope, to State, from ...State) error {
	set := "state = ?, message = ''"
	if to == Canceled {
		set += ", received_bytes = 0, etag = '', last_modified = ''"
	}
	args := append([]any{to}, scope.args()...)
	for _, f := range from {
		args = append(args, f)
	}
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET "+set+" WHERE "+inScope+" AND state IN ("+placeholders(len(from))+")", args...)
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

// ClearFinished forgets the items that have finished jobs only. It never touches files.
func (s *Store) ClearFinished(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE (provider_id, item_id) IN
		(SELECT provider_id, item_id FROM jobs GROUP BY provider_id, item_id HAVING `+unfinished+` = 0)`)
	return err
}

// ForgetCompleted removes the entry of a finished download whose file was deleted.
func (s *Store) ForgetCompleted(ctx context.Context, relPath string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM jobs WHERE rel_path = ? AND state = 'completed'", relPath)
	return err
}
