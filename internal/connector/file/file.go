// SPDX-License-Identifier: AGPL-3.0-or-later

// Package file is a directory kept in a CSV file, for development and tests. It
// can stand in for AD, Entra or Google. Never use it in a live district.
package file

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// ErrLocked means another run is using the file.
var ErrLocked = errors.New("another run is using this file")

const listSeparator = ";" // between groups, and between aliases

// Reader reads the accounts in the file. It takes no lock, because a write
// replaces the whole file at once. It has no way to write.
type Reader struct {
	target string
	path   string
}

// Directory reads and changes the accounts in the file. It holds a lock on the
// file until Close.
type Directory struct {
	*Reader
	mu   sync.Mutex
	lock io.Closer // nil once closed
}

var (
	_ core.Reader        = (*Reader)(nil)
	_ core.Connector     = (*Directory)(nil)
	_ core.StudentFinder = (*Reader)(nil)
)

// OpenReader opens a file for reading only. The target is its name in the
// settings, such as "google".
func OpenReader(target, path string) (*Reader, error) {
	// Follow links, so that a write replaces the file and not a link to it, and
	// so that two paths to one file share a lock.
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("open file target %s: %w", target, err)
	}
	if path, err = filepath.Abs(path); err != nil {
		return nil, fmt.Errorf("open file target %s: %w", target, err)
	}
	r := &Reader{target: target, path: path}
	if _, err := r.load(); err != nil {
		return nil, err
	}
	return r, nil
}

// Open opens a file for a run and locks it. It returns ErrLocked if another run
// has it open.
func Open(target, path string) (*Directory, error) {
	r, err := OpenReader(target, path)
	if err != nil {
		return nil, err
	}
	lock, err := lockFile(r.path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", r.Name(), err)
	}
	return &Directory{Reader: r, lock: lock}, nil
}

// Close releases the lock. The .lock file stays, because removing it could let
// two runs in at once.
func (d *Directory) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lock == nil {
		return nil
	}
	err := d.lock.Close()
	d.lock = nil
	return err
}

// Name returns the target's name marked as a file, so that nobody mistakes it
// for a real directory.
func (r *Reader) Name() string { return r.target + " (file)" }

// Capabilities leaves out create_ou, because the file has nowhere to keep an
// empty OU. A placement is only text.
func (r *Reader) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: []core.ChangeKind{
		core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeDisable,
		core.ChangeEnable, core.ChangeSetPassword, core.ChangeAddGroup, core.ChangeRemoveGroup,
	}}
}

// List returns every account, in file order.
func (r *Reader) List(ctx context.Context) ([]core.Account, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t, err := r.load()
	if err != nil {
		return nil, err
	}
	accounts := make([]core.Account, 0, len(t.rows))
	for _, rw := range t.rows {
		accounts = append(accounts, t.account(rw))
	}
	return accounts, nil
}

// FindStudent returns the accounts that have the student number.
func (r *Reader) FindStudent(ctx context.Context, studentNumber string) ([]core.Account, error) {
	accounts, err := r.List(ctx)
	return slices.DeleteFunc(accounts, func(a core.Account) bool { return a.StudentNumber != studentNumber }), err
}

// Get returns one account.
func (r *Reader) Get(ctx context.Context, targetID string) (core.Account, error) {
	if err := ctx.Err(); err != nil {
		return core.Account{}, err
	}
	t, err := r.load()
	if err != nil {
		return core.Account{}, err
	}
	rw, err := t.find(targetID)
	if err != nil {
		return core.Account{}, err
	}
	return t.account(rw), nil
}

// CheckPassword reports whether an account has this password, for tests.
func (r *Reader) CheckPassword(ctx context.Context, targetID string, password core.Secret) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	t, err := r.load()
	if err != nil {
		return false, err
	}
	rw, err := t.find(targetID)
	if err != nil {
		return false, err
	}
	return passwordMatches(t.get(rw, colPasswordHash), password), nil
}

// CheckMustChange reports whether the student must choose a new password at the
// next sign-in, for tests.
func (r *Reader) CheckMustChange(ctx context.Context, targetID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	t, err := r.load()
	if err != nil {
		return false, err
	}
	rw, err := t.find(targetID)
	if err != nil {
		return false, err
	}
	return t.mustChange(rw), nil
}

func (r *Reader) load() (*table, error) {
	data, err := os.ReadFile(r.path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", r.Name(), err)
	}
	t, err := parseTable(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %s: %w", r.Name(), filepath.Base(r.path), err)
	}
	return t, nil
}

// save writes a temporary file and renames it over the old one, so a crash
// leaves either the old file or the new one.
func (r *Reader) save(t *table) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("write %s: %w", r.Name(), err)
		}
	}()
	info, err := os.Stat(r.path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.path), "."+filepath.Base(r.path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if _, err := f.Write(t.bytes()); err != nil {
		return err
	}
	if err := f.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), r.path); err != nil {
		// On Windows this happens while another program has the file open.
		return &core.RetryableError{Err: err}
	}
	return nil
}

func (t *table) find(targetID string) (*row, error) {
	for _, rw := range t.rows {
		if t.get(rw, colTargetID) == targetID {
			return rw, nil
		}
	}
	return nil, core.ErrNotFound
}

func (t *table) account(rw *row) core.Account {
	// checkRows has already refused anything but true and false.
	enabled, _ := parseBool(t.get(rw, colEnabled))
	privileged, _ := parseBool(t.get(rw, colPrivileged))
	readOnly, _ := parseBool(t.get(rw, colReadOnly))
	fields := map[string]string{}
	for column, i := range t.columns {
		if name, ok := strings.CutPrefix(column, fieldPrefix); ok && rw.cells[i] != "" {
			fields[name] = rw.cells[i]
		}
	}
	return core.Account{
		TargetID:      t.get(rw, colTargetID),
		StudentNumber: t.get(rw, colStudentNumber),
		Username:      t.get(rw, colUsername),
		Aliases:       splitList(t.get(rw, colAliases)),
		Email:         t.get(rw, colEmail),
		Enabled:       enabled,
		Placement:     t.get(rw, colPlacement),
		Groups:        splitList(t.get(rw, colGroups)),
		Fields:        fields,
		Privileged:    privileged,
		ReadOnly:      readOnly,
		Version:       t.version(rw),
	}
}

func (t *table) mustChange(rw *row) bool {
	on, _ := parseBool(t.get(rw, colMustChange)) // checkRows has refused anything else
	return on
}

// version is a hash of the row's values. It ignores empty cells, because adding
// a column for one account must not change the version of every other one.
func (t *table) version(rw *row) string {
	values := map[string]string{}
	for column, i := range t.columns {
		if rw.cells[i] != "" {
			values[column] = rw.cells[i]
		}
	}
	b, _ := json.Marshal(values) // sorts the keys; strings never fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func splitList(cell string) []string {
	var list []string
	for item := range strings.SplitSeq(cell, listSeparator) {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(list, item) {
			list = append(list, item)
		}
	}
	return list
}
