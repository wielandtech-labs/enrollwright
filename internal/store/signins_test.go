// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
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

// On a slow disk, a run holds SQLite's write lock nearly all the time and takes
// it back at once. People must still be able to sign in.
func TestSignInDuringSlowWrites(t *testing.T) {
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

	var stop atomic.Bool
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		var once sync.Once
		for !stop.Load() {
			err := run.inTx(t.Context(), func(*sql.Tx) error {
				once.Do(func() { close(started) })
				time.Sleep(60 * time.Millisecond)
				return nil
			})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	<-started
	now := time.Date(2027, 7, 1, 4, 0, 0, 0, time.UTC)
	for _, token := range []string{"one", "two", "three", "four", "five"} {
		time.Sleep(100 * time.Millisecond) // so that the run is writing again
		if err := s.SaveSignInLink(t.Context(), token, "tech", now, now.Add(time.Minute)); err != nil {
			t.Errorf("SaveSignInLink during slow writes: %v", err)
		}
	}
	stop.Store(true)
	if err := <-done; err != nil {
		t.Errorf("the run failed: %v", err)
	}
}

// A sign-in that hangs must not stop a run.
func TestRunGoesOnWithoutATurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	run, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = run.Close() }()
	write := func() time.Duration {
		start := time.Now()
		if err := run.EnableTarget(t.Context(), EnabledTarget{Target: "google", Connector: "google", Person: "tech", At: start}); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}

	hung := run.turns.file()
	if ok, err := hung.TryRLock(); !ok || err != nil {
		t.Fatalf("TryRLock = %v, %v", ok, err)
	}
	if took := write(); took < maxYield {
		t.Errorf("the write waited %s for a sign-in, want %s", took, maxYield)
	}
	if err := hung.Unlock(); err != nil {
		t.Fatal(err)
	}
	if took := write(); took >= maxYield {
		t.Errorf("the write took %s with no sign-in waiting", took)
	}
}

// Alerts are saved while a run has the database.
func TestAlertsSent(t *testing.T) {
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
	view, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = view.Close() }()

	at := time.Date(2027, 7, 1, 4, 0, 0, 0, time.UTC)
	email := []AlertSent{{"expires", "a", at, true}, {"expires", "b", at, false}}
	webhook := []AlertSent{{"run_failed", "", at, true}}
	for channel, sent := range map[string][]AlertSent{"email": {{"run_failed", "", at, true}}, "webhook": webhook} {
		if err := s.SaveAlertsSent(t.Context(), channel, sent); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveAlertsSent(t.Context(), "email", email); err != nil {
		t.Fatal(err)
	}
	got, err := view.AlertsSent(t.Context())
	if err != nil || len(got) != 2 || !slices.Equal(got["email"], email) || !slices.Equal(got["webhook"], webhook) {
		t.Errorf("got %v, %v", got, err)
	}
	if err := s.SaveAlertsSent(t.Context(), "email", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := view.AlertsSent(t.Context()); err != nil || len(got) != 1 {
		t.Errorf("after email was turned off: %v, %v", got, err)
	}

	if _, found, err := view.LastExport(t.Context()); found || err != nil {
		t.Errorf("an export before any: %v, %v", found, err)
	}
	for _, want := range []ExportSeen{{"", at}, {"abc", at.Add(time.Hour)}} {
		if err := s.SaveLastExport(t.Context(), want); err != nil {
			t.Fatal(err)
		}
		if got, found, err := view.LastExport(t.Context()); !found || err != nil || got != want {
			t.Errorf("got %v, %v, %v", got, found, err)
		}
	}
}
