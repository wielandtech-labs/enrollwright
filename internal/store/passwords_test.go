// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"
	"time"
)

// An expired password must not stay in any file, also not where SQLite keeps
// what was deleted.
func TestExpiredPasswordsAreGoneFromTheFiles(t *testing.T) {
	s, path := newStore(t)
	saveTestImport(t, s, student("1"))
	created := time.Now().Add(-14*24*time.Hour - time.Minute)
	const expired, kept = "expired password", "password that is kept"
	insert := func(text string, count int, created time.Time) {
		t.Helper()
		for i := range count {
			mustExec(t, s.db, "INSERT INTO one_time_secrets (student_number, ciphertext, created_at, expires_at) VALUES (?, ?, ?, ?)",
				fmt.Sprint(i), bytes.Repeat([]byte(text+" "), 1+i%40), FormatTime(created), FormatTime(created.Add(14*24*time.Hour)))
		}
	}
	insert(expired, 300, created)
	insert(kept, 5, created.Add(time.Hour))
	inFiles := func(text string) bool {
		t.Helper()
		found := false
		for _, end := range []string{"", "-wal", "-shm", "-journal"} {
			data, err := os.ReadFile(path + end)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			found = found || bytes.Contains(data, []byte(text))
		}
		return found
	}
	if !inFiles(expired) {
		t.Fatal("the password was never in the files, so the test shows nothing")
	}

	// While someone reads, SQLite can't tidy up. The next command does.
	reader, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := reader.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(t.Context(), "SELECT count(*) FROM one_time_secrets").Scan(&n); err != nil || n != 305 {
		t.Fatalf("%d passwords, %v", n, err)
	}
	closeStore(t, s)
	s = open(t, path)
	if n := count(t, s.db, "one_time_secrets"); n != 5 {
		t.Errorf("%d passwords are left, want 5", n)
	}
	if err := errors.Join(tx.Rollback(), reader.Close()); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	s = open(t, path)
	if inFiles(expired) {
		t.Error("an expired password is still in the files")
	}
	if !inFiles(kept) {
		t.Error("a password that has not expired is gone")
	}
	closeStore(t, s)
	if inFiles(expired) {
		t.Error("an expired password is in the files after closing")
	}
}
