// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupWhileInUse(t *testing.T) {
	s, path := newStore(t)
	saveTestImport(t, s, student("1"))
	if err := s.ReserveUsernames(t.Context(), []Reservation{reservation("asmith", "1")}); err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte("encrypted first password "), 40)
	mustExec(t, s.db, `INSERT INTO one_time_secrets (student_number, ciphertext, created_at, expires_at)
		VALUES ('1', ?, '', '')`, secret)
	mustExec(t, s.db, "INSERT INTO password_uses VALUES (1, 'google', 'asmith', '')")
	if _, err := s.AddPasswordReset(t.Context(), PasswordReset{
		StudentNumber: "1", Person: "tester", At: testTime, Ciphertext: bytes.Repeat([]byte("encrypted reset password "), 40), ExpiresAt: time.Now().Add(time.Hour),
		Accounts: []ResetAccount{{Target: "google", Connector: "google", TargetID: "g-1"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Leave a write unfinished while the backup runs.
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := saveImport(t.Context(), tx, Import{ImportedAt: testTime}, manyStudents(5000)); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	backup := filepath.Join(folder, "backup.db")
	if err := Backup(t.Context(), path, backup); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("the backup disturbed the write: %v", err)
	}
	if n := count(t, s.db, "one_time_secrets"); n != 1 {
		t.Errorf("secrets left in the original = %d, want 1", n)
	}

	files, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Errorf("the backup left other files: %v", files)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("encrypted first password")) {
		t.Error("the backup still contains a first password")
	}
	if bytes.Contains(data, []byte("encrypted reset password")) {
		t.Error("the backup still contains the password of a reset")
	}

	// Restore it by putting it where a database belongs.
	restored := filepath.Join(t.TempDir(), "enrollwright.db")
	if err := os.WriteFile(restored, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := open(t, restored)
	if err := checkIntegrity(t.Context(), r.db); err != nil {
		t.Error(err)
	}
	for table, want := range map[string]int{"imports": 1, "students": 1, "reserved_usernames": 1, "one_time_secrets": 0, "password_uses": 0, "password_resets": 1} {
		if n := count(t, r.db, table); n != want {
			t.Errorf("%s = %d, want %d", table, n, want)
		}
	}
	saveTestImport(t, r, student("2")) // it can be used again
}

func TestBackupRefusals(t *testing.T) {
	s, path := newStore(t)
	saveTestImport(t, s, student("1"))
	folder := t.TempDir()

	existing := filepath.Join(folder, "existing.db")
	if err := os.WriteFile(existing, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Backup(t.Context(), path, existing); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("backup over a file = %v", err)
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep me" {
		t.Errorf("the existing file is now %q (%v)", data, err)
	}
	if err := Backup(t.Context(), path, path); err == nil {
		t.Error("backup over the database itself succeeded")
	}
	missing := filepath.Join(folder, "missing.db")
	if err := Backup(t.Context(), missing, filepath.Join(folder, "new.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup of a missing database = %v, want ErrNotExist", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Backup(canceled, path, filepath.Join(folder, "new.db")); err == nil {
		t.Error("a canceled backup succeeded")
	}

	files, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Errorf("failed backups left files behind: %v", files)
	}
}
