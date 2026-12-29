// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	_ "modernc.org/sqlite" // the "sqlite" driver
)

// ErrAlreadyRunning means another process holds the database's lock.
var ErrAlreadyRunning = errors.New("already running")

// View reads the database. It has no method that writes, and SQLite refuses
// writes on its connection too when it comes from OpenReadOnly.
type View struct {
	db *sql.DB
}

// Store reads and writes the database. Only one can be open at a time. SignIns
// is the only other way to write.
type Store struct {
	View
	lock  *flock.Flock
	turns turns
}

// Open opens the database for writing, creates it if it does not exist, and
// brings its tables up to date. It holds a lock until Close. If another process
// holds the lock, it returns ErrAlreadyRunning at once.
func Open(ctx context.Context, path string) (*Store, error) {
	path, err := resolve(path)
	if err != nil {
		return nil, err
	}
	return openStore(ctx, path, os.O_CREATE)
}

// OpenExisting is like Open, but if the database does not exist it returns an
// error that matches fs.ErrNotExist and creates nothing. A mistyped path would
// otherwise look like a district with no students.
func OpenExisting(ctx context.Context, path string) (*Store, error) {
	path, err := resolve(path)
	if err != nil {
		return nil, err
	}
	// Look before locking, because locking creates a file beside the database.
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	return openStore(ctx, path, 0)
}

// openStore takes a resolved path, and either os.O_CREATE or zero.
func openStore(ctx context.Context, path string, create int) (*Store, error) {
	// The operating system releases this lock if the process dies. The lock
	// file itself stays: removing it would let two processes lock two
	// different files.
	lock := flock.New(path+".lock", flock.SetPermissions(0o600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock the database: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("enrollwright is %w with the database %s: wait for it to finish, then try again",
			ErrAlreadyRunning, path)
	}
	db, err := openForWriting(ctx, path, create)
	if err != nil {
		return nil, errors.Join(err, lock.Unlock())
	}
	if err := erasePasswords(ctx, db, time.Now()); err != nil {
		return nil, errors.Join(err, db.Close(), lock.Unlock())
	}
	return &Store{View: View{db}, lock: lock, turns: turnsFor(path)}, nil
}

func openForWriting(ctx context.Context, path string, create int) (*sql.DB, error) {
	// Create the file here, because SQLite would let other users read it. The
	// files SQLite adds beside it copy its permissions.
	file, err := os.OpenFile(path, create|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path, writeOptions()))
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	if err := prepare(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("open the database %s: %w", path, err), db.Close())
	}
	return db, nil
}

func writeOptions() url.Values {
	return url.Values{
		"_txlock": {"immediate"},
		"_pragma": {
			"busy_timeout(5000)",
			"foreign_keys(1)",
			"synchronous(full)",
			// Without this, INSERT OR REPLACE would skip the triggers that
			// forbid deleting.
			"recursive_triggers(1)",
			// Without this, erased passwords would stay readable in the file.
			"secure_delete(1)",
		},
	}
}

func prepare(ctx context.Context, db *sql.DB) error {
	if err := migrate(ctx, db); err != nil {
		return err
	}
	// This lets others read, and take backups, during a write. It is saved in
	// the file, so set it only once the file is known to be ours.
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("SQLite can't use a write-ahead log here (journal mode is %q): use a local disk", mode)
	}
	return nil
}

// Close closes the database and releases the lock.
func (s *Store) Close() error {
	return errors.Join(s.db.Close(), s.lock.Unlock())
}

// OpenReadOnly opens an existing database for reading. It takes no lock, so it
// works while another process is writing.
func OpenReadOnly(ctx context.Context, path string) (*View, error) {
	view, version, err := openView(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := checkLatest(view, version); err != nil {
		return nil, err
	}
	return view, nil
}

// checkLatest closes the view if the database is from an older version.
func checkLatest(view *View, version int) error {
	if version == latestVersion() {
		return nil
	}
	return errors.Join(errors.New(
		"this database is from an older version of Enrollwright: the next command that writes to it will update it"),
		view.Close())
}

// openView also accepts a database from an older version, and returns its
// version.
func openView(ctx context.Context, path string) (*View, int, error) {
	return openAs(ctx, path, url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout(5000)"},
	})
}

// openAs opens an existing database without changing it.
func openAs(ctx context.Context, path string, options url.Values) (*View, int, error) {
	path, err := resolve(path)
	if err != nil {
		return nil, 0, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, 0, fmt.Errorf("open the database: %w", err)
	}
	db, err := sql.Open("sqlite", dsn(path, options))
	if err != nil {
		return nil, 0, fmt.Errorf("open the database: %w", err)
	}
	version, err := schemaVersion(ctx, db)
	if err == nil && version == 0 {
		err = errNotOurs
	}
	if err != nil {
		return nil, 0, errors.Join(fmt.Errorf("open the database %s: %w", path, err), db.Close())
	}
	return &View{db}, version, nil
}

// Close closes the database.
func (v *View) Close() error {
	return v.db.Close()
}

// inTx runs fn in one transaction, which is undone if fn fails. Waiting sign-ins
// go first.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.turns.yield(ctx)
	return inTx(ctx, s.db, fn)
}

// exec runs one statement that writes. Waiting sign-ins go first.
func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s.turns.yield(ctx)
	return s.db.ExecContext(ctx, query, args...)
}

func inTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		if undoErr := tx.Rollback(); undoErr != nil && !errors.Is(undoErr, sql.ErrTxDone) {
			return errors.Join(err, undoErr)
		}
		return err
	}
	return tx.Commit()
}

// resolve returns one absolute path for a file, however it was named. Otherwise
// two processes could reach one database through a link and take two locks.
func resolve(path string) (string, error) {
	if path == "" {
		return "", errors.New("the database path is empty")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// The file is new, so only its folder can be resolved.
	folder, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("find the database's folder: %w", err)
	}
	return filepath.Join(folder, filepath.Base(path)), nil
}

// dsn builds a file: URL, so that characters such as ? and % in the path are
// not read as options.
func dsn(path string, options url.Values) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") { // a Windows drive letter
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}).String()
}

const (
	timeFormat = "2006-01-02T15:04:05.000Z"
	dateFormat = time.DateOnly
)

func formatTime(t time.Time) string {
	return t.UTC().Format(timeFormat)
}
