// Package store persists jobs, settings, the administrator and sessions in SQLite.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // SQLite driver, pure Go

	"github.com/TheDudeCoder/NOMAD.MediaDepot/internal/event"
)

//go:embed migrations/*.sql
var migrations embed.FS

// FileName is the database file inside the config folder.
const FileName = "mediadepot.db"

// ErrNoRecord reports that the requested record does not exist.
var ErrNoRecord = errors.New("no such record")

// Store is safe for concurrent use.
type Store struct{ db *sql.DB }

// Open opens the database in dir and applies pending migrations.
func Open(ctx context.Context, dir string) (*Store, error) {
	file := filepath.Join(dir, FileName)
	keepPrivate(file)
	query := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(10000)", "journal_mode(WAL)", "synchronous(FULL)", "foreign_keys(ON)", "temp_store(MEMORY)", "cache_size(-1000)",
	}}
	dsn := url.URL{Scheme: "file", Opaque: (&url.URL{Path: filepath.ToSlash(file)}).EscapedPath(), RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	s := &Store{db: db}
	if err := s.migrate(ctx, dir); err != nil {
		db.Close()
		return nil, fmt.Errorf("prepare database %s: %w", file, err)
	}
	return s, nil
}

// keepPrivate lets only the application's user read the database, which holds the
// password hash. SQLite gives its companion files the same permissions. Some file
// systems have no permissions, so failing is not an error; SQLite reports real problems.
func keepPrivate(file string) {
	if f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	}
	for _, suffix := range []string{"", "-wal", "-shm"} { // made by an earlier version
		_ = os.Chmod(file+suffix, 0o600)
	}
}

// Close flushes and closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

// migrate runs each numbered file once, in its own transaction. An existing
// database is copied to backups/ first.
func (s *Store) migrate(ctx context.Context, dir string) error {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(names) {
		return fmt.Errorf("the database was written by a newer version of Media Depot (schema %d, this version knows %d); restore a backup or upgrade", version, len(names))
	}
	if version > 0 && version < len(names) {
		if err := s.Backup(ctx, filepath.Join(dir, "backups", fmt.Sprintf("schema-%d-%s.db", version, time.Now().UTC().Format("20060102-150405")))); err != nil {
			return fmt.Errorf("back up before migrating: %w", err)
		}
	}
	for i := version; i < len(names); i++ {
		script, err := migrations.ReadFile(names[i])
		if err != nil {
			return err
		}
		err = s.inTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, string(script)+fmt.Sprintf("\nPRAGMA user_version = %d;", i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("%s: %w", names[i], err)
		}
		slog.Info("Applied database migration", "event", event.Migrated, "file", names[i])
	}
	return nil
}

// Backup writes a consistent copy, including changes still in the write-ahead log.
func (s *Store) Backup(ctx context.Context, file string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	// SQLite accepts an empty file, so this one decides who can read the copy.
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", file); err != nil {
		return errors.Join(err, os.Remove(file))
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Settings are the limits and defaults users can change.
type Settings struct {
	MaxFilesPerBatch    int      `json:"maxFilesPerBatch"`
	MaxBatchGB          int      `json:"maxBatchGB"`
	MaxFileGB           int      `json:"maxFileGB"`
	MinFreeGB           int      `json:"minFreeGB"`
	ConcurrentDownloads int      `json:"concurrentDownloads"`
	ResultsPerPage      int      `json:"resultsPerPage"`
	VideoFormat         string   `json:"videoFormat"`
	AudioFormat         string   `json:"audioFormat"`
	DisabledProviders   []string `json:"disabledProviders"`
	// DestinationID identifies the media folder the user chose. Empty before that.
	DestinationID string `json:"destinationID"`
}

// DefaultSettings returns the settings of a new installation.
func DefaultSettings() Settings {
	return Settings{
		MaxFilesPerBatch: 25, MaxBatchGB: 50, MaxFileGB: 20, MinFreeGB: 10, ConcurrentDownloads: 2, ResultsPerPage: 24,
		VideoFormat: ".mp4", AudioFormat: ".mp3",
	}
}

// Settings loads the current settings. Fields added by an upgrade get their defaults.
func (s *Store) Settings(ctx context.Context) (Settings, error) {
	settings := DefaultSettings()
	var text string
	err := s.db.QueryRowContext(ctx, "SELECT json FROM settings WHERE id = 1").Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	return settings, json.Unmarshal([]byte(text), &settings)
}

// SaveSettings replaces the settings.
func (s *Store) SaveSettings(ctx context.Context, settings Settings) error {
	text, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO settings (id, json) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET json = excluded.json", string(text))
	return err
}

// CreateAdmin stores the administrator. It reports false if one already exists.
func (s *Store) CreateAdmin(ctx context.Context, username, hash string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO admin (id, username, password_hash) VALUES (1, ?, ?) ON CONFLICT DO NOTHING", username, hash)
	return changed(res, err)
}

// Admin returns the administrator, or ErrNoRecord before setup.
func (s *Store) Admin(ctx context.Context) (username, hash string, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT username, password_hash FROM admin WHERE id = 1").Scan(&username, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoRecord
	}
	return username, hash, err
}

// ReplaceAdmin creates or replaces the administrator and ends all sessions.
func (s *Store) ReplaceAdmin(ctx context.Context, username, hash string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO admin (id, username, password_hash) VALUES (1, ?, ?) ON CONFLICT (id) DO UPDATE SET username = excluded.username, password_hash = excluded.password_hash", username, hash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions")
		return err
	})
}

// SetPassword replaces the password hash and ends all sessions.
func (s *Store) SetPassword(ctx context.Context, hash string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE admin SET password_hash = ? WHERE id = 1", hash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions")
		return err
	})
}

// AddSession stores a session and drops expired ones.
func (s *Store) AddSession(ctx context.Context, tokenHash []byte, expires time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", time.Now().Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO sessions (token_hash, expires_at) VALUES (?, ?)", tokenHash, expires.Unix())
		return err
	})
}

// HasSession reports whether a session exists and has not expired.
func (s *Store) HasSession(ctx context.Context, tokenHash []byte) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sessions WHERE token_hash = ? AND expires_at > ?)", tokenHash, time.Now().Unix()).Scan(&ok)
	return ok, err
}

// DeleteSession ends one session.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
