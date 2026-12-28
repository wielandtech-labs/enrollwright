// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Strangers can send made-up tokens, which must not compete with a run's writes.
func TestMadeUpLinkNeedsNoWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	run, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Close() }()
	s, err := OpenSignIns(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	err = run.inTx(t.Context(), func(*sql.Tx) error { // holds SQLite's write lock
		start := time.Now()
		_, err := s.UseSignInLink(t.Context(), "made-up", start)
		if !errors.Is(err, ErrLinkNotValid) || time.Since(start) > 4*time.Second {
			t.Errorf("UseSignInLink during a write: %v after %s", err, time.Since(start))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSignInLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	if _, err := OpenSignIns(t.Context(), path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenSignIns without a database: %v", err)
	}
	// The lock stays taken, as it is during a long run.
	run, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Close() }()
	s, err := OpenSignIns(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	now := time.Date(2027, 7, 1, 4, 0, 0, 0, time.UTC)
	expires := now.Add(10 * time.Minute)
	for _, token := range []string{"once", "late"} {
		if err := s.SaveSignInLink(t.Context(), token, "root", now, expires); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.UseSignInLink(t.Context(), "wrong", now); !errors.Is(err, ErrLinkNotValid) {
		t.Errorf("a made-up link: %v", err)
	}
	if _, err := s.UseSignInLink(t.Context(), "late", expires); !errors.Is(err, ErrLinkNotValid) {
		t.Errorf("a link after ten minutes: %v", err)
	}
	var used atomic.Int32
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			by, err := s.UseSignInLink(t.Context(), "once", expires.Add(-time.Second))
			if err == nil && by == "root" {
				used.Add(1)
			} else if !errors.Is(err, ErrLinkNotValid) {
				t.Errorf("UseSignInLink = %q, %v", by, err)
			}
		})
	}
	wait.Wait()
	if used.Load() != 1 {
		t.Errorf("the link worked %d times", used.Load())
	}

	if err := s.SaveSignInLink(t.Context(), "next", "root", expires, expires.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM sign_in_links").Scan(&left); err != nil || left != 1 {
		t.Errorf("%d links are left, want only the new one: %v", left, err)
	}
}
