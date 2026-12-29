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
)

// Backup copies the database at path to a new file. It takes no lock, and the
// copy is consistent even while another process is writing. It never overwrites
// a file.
//
// The copy leaves out one-time secrets, because first passwords must not
// outlive their 14 days in a backup.
func Backup(ctx context.Context, path, destination string) (err error) {
	source, _, err := openView(ctx, path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()

	// Checked again below. Checking first saves the work.
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("back up: %s already exists: choose a new file name", destination)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("back up: %w", err)
	}

	// Work under another name, so that an unfinished backup never looks like a
	// good one. CreateTemp lets only the owner read the file.
	temp, err := os.CreateTemp(filepath.Dir(destination), ".enrollwright-backup-*.db")
	if err != nil {
		return fmt.Errorf("back up: %w", err)
	}
	defer func() {
		if removeErr := os.Remove(temp.Name()); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	if err := temp.Close(); err != nil {
		return fmt.Errorf("back up: %w", err)
	}
	if _, err := source.db.ExecContext(ctx, "VACUUM INTO ?", temp.Name()); err != nil {
		return fmt.Errorf("back up: %w", err)
	}
	if err := finishCopy(ctx, temp.Name()); err != nil {
		return fmt.Errorf("back up: %w", err)
	}

	// Claim the name, so that a file created meanwhile is not overwritten.
	claimed, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("back up: %w", err)
	}
	if err := claimed.Close(); err != nil {
		return errors.Join(fmt.Errorf("back up: %w", err), os.Remove(destination))
	}
	if err := os.Rename(temp.Name(), destination); err != nil {
		return errors.Join(fmt.Errorf("back up: %w", err), os.Remove(destination))
	}
	return nil
}

// finishCopy removes the one-time secrets from a copy, checks it, and makes sure
// it is on disk.
func finishCopy(ctx context.Context, path string) (err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, url.Values{"mode": {"rw"}}))
	if err != nil {
		return err
	}
	// VACUUM rewrites the file, so the deleted rows don't linger in it.
	_, err = db.ExecContext(ctx, "DELETE FROM plan_passwords; DELETE FROM password_uses; DELETE FROM one_time_secrets; "+
		"UPDATE password_resets SET ciphertext = NULL; VACUUM;")
	if err == nil {
		err = checkIntegrity(ctx, db)
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return err
	}

	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

func checkIntegrity(ctx context.Context, db *sql.DB) error {
	var result string
	// It returns one row that says ok, or a row for each problem.
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("the integrity check failed: %s", result)
	}
	return nil
}
