// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func date(month time.Month, day int) time.Time {
	return time.Date(2027, month, day, 0, 0, 0, 0, time.UTC)
}

func TestInactiveSince(t *testing.T) {
	s, _ := newStore(t)
	for i, step := range []struct {
		status core.Status
		want   int // the import, counted from 0, or -1
	}{
		{core.StatusActive, -1}, {core.StatusInactive, 1}, {core.StatusInactive, 1}, {core.StatusPreEnrolled, -1},
		{core.StatusInactive, 4}, {core.StatusActive, -1}, {core.StatusInactive, 6},
	} {
		left := student("1")
		left.Status = step.status
		if _, err := s.SaveImport(t.Context(), Import{ImportedAt: testTime.AddDate(0, 0, i)}, []core.Student{left}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Students(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var want time.Time
		if step.want >= 0 {
			want = testTime.AddDate(0, 0, step.want)
		}
		if !got[0].InactiveSince.Equal(want) {
			t.Errorf("after import %d: %v, want %v", i, got[0].InactiveSince, want)
		}
	}
	imports, err := s.ImportsAfter(t.Context(), 5)
	if err != nil || len(imports) != 2 || imports[0].ID != 6 || !imports[1].ImportedAt.Equal(testTime.AddDate(0, 0, 6)) {
		t.Errorf("imports after 5: %+v, %v", imports, err)
	}
}

func TestInactiveSinceForOldRows(t *testing.T) {
	released := migrations
	setMigrations(t, released[:7])
	s, path := oldStore(t)
	mustExec(t, s.db, `INSERT INTO imports (source, file_hash, imported_at, student_count, active_count) VALUES ('a.csv', 'abc', ?, 2, 1)`, formatTime(testTime))
	mustExec(t, s.db, `INSERT INTO students (student_number, status, first_name, middle_name, last_name, preferred_name,
			grade, school_code, grad_year, exit_reason, extra, last_import_id)
		VALUES ('1', 'active', 'Alex', '', 'Smith', '', '9', '300', 0, '', '{}', 1), ('2', 'inactive', 'Alex', '', 'Smith', '', '9', '300', 0, '', '{}', 1)`)
	closeStore(t, s)
	migrations = released
	got, err := open(t, path).Students(t.Context())
	if err != nil || len(got) != 2 || !got[0].InactiveSince.IsZero() || !got[1].InactiveSince.Equal(testTime) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestHolds(t *testing.T) {
	s, _ := newStore(t)
	saveTestImport(t, s, student("1"), student("2"))
	hold := Hold{StudentNumber: "1", Until: date(time.July, 10), Reason: "credit recovery", Person: "tech", At: testTime}
	want := func(today time.Time, holds ...Hold) {
		t.Helper()
		got, err := s.Holds(t.Context(), today)
		if err != nil || !reflect.DeepEqual(got, holds) {
			t.Errorf("on %s: %+v, %v, want %+v", today.Format(time.DateOnly), got, err, holds)
		}
		held, err := s.CheckHold(t.Context(), "1", today)
		if err != nil || held != (len(holds) > 0) {
			t.Errorf("on %s: held is %t, %v", today.Format(time.DateOnly), held, err)
		}
	}
	if err := s.AddHold(t.Context(), hold, date(time.July, 1)); err != nil {
		t.Fatal(err)
	}
	want(date(time.July, 10), hold)
	want(date(time.July, 11))
	if err := s.AddHold(t.Context(), hold, date(time.July, 10)); !errors.Is(err, ErrHoldExists) {
		t.Errorf("a second hold: %v", err)
	}
	later := hold
	later.Until, later.Reason = date(time.August, 1), "more time"
	if err := s.AddHold(t.Context(), later, date(time.July, 11)); err != nil {
		t.Errorf("after the first has ended: %v", err)
	}
	want(date(time.July, 11), later)
	if err := s.RemoveHold(t.Context(), "1"); err != nil {
		t.Error(err)
	}
	want(date(time.July, 11))
	if err := s.RemoveHold(t.Context(), "1"); !errors.Is(err, ErrNoHold) {
		t.Errorf("removing it twice: %v", err)
	}
	if _, err := s.CheckHold(t.Context(), "3", date(time.July, 1)); !errors.Is(err, ErrNoStudent) {
		t.Errorf("unknown student: %v", err)
	}
}

func TestPendingDisables(t *testing.T) {
	s, _ := newStore(t)
	next := testTime.Add(time.Hour)
	first := []PendingDisable{{StudentNumber: "1", Due: date(time.August, 3), Reason: "left"}, {StudentNumber: "2", Reason: "graduated"}}
	second := []PendingDisable{{StudentNumber: "1", Due: date(time.August, 9), Reason: "left"}, {StudentNumber: "3", Due: date(time.August, 3), Reason: "left"}}
	for i, list := range [][]PendingDisable{first, second} {
		if err := s.SavePendingDisables(t.Context(), list, testTime.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	second[0].Since, second[1].Since = testTime, next
	if got, err := s.PendingDisables(t.Context()); err != nil || !reflect.DeepEqual(got, second) {
		t.Errorf("got %+v, %v, want %+v", got, err, second)
	}
}

func TestKnownAccounts(t *testing.T) {
	s, _ := newStore(t)
	account := func(number, id string, enabled bool) SeenAccount {
		return SeenAccount{KnownAccount{Connector: "google (file)", Target: "google", StudentNumber: number, TargetID: id}, enabled, 0}
	}
	save := func(now time.Time, accounts ...SeenAccount) {
		t.Helper()
		if err := s.SaveSeen(t.Context(), accounts, now); err != nil {
			t.Fatal(err)
		}
	}
	want := func(ids ...string) {
		t.Helper()
		known, err := s.KnownAccounts(t.Context())
		var got []string
		for _, a := range known {
			got = append(got, a.StudentNumber+" "+a.TargetID)
		}
		if err != nil || !slices.Equal(got, ids) {
			t.Errorf("got %q, %v, want %q", got, err, ids)
		}
	}
	save(testTime, account("1", "a", true), account("2", "b", true))
	save(testTime, account("2", "c", true)) // 1 is gone, and 2 has another account
	want("1 a", "2 c")
	if err := s.ForgetAccount(t.Context(), "google", "1"); err != nil {
		t.Error(err)
	}
	want("2 c")
	for _, target := range []string{"google", "entra"} {
		if err := s.ForgetAccount(t.Context(), target, map[string]string{"google": "1", "entra": "2"}[target]); !errors.Is(err, ErrNotKnown) {
			t.Errorf("%s: %v", target, err)
		}
	}

	// A directory can show an old state for a while after Enrollwright's change.
	mustExec(t, s.db, "PRAGMA foreign_keys = OFF") // there is no plan
	mustExec(t, s.db, "INSERT INTO turned_off (connector, target_id, student_number, plan_id, at, created) VALUES ('google (file)', 'c', '2', 1, ?, 0)", formatTime(testTime))
	off := func(want int) {
		t.Helper()
		if got, err := s.TurnedOff(t.Context()); err != nil || len(got) != want {
			t.Errorf("turned off: %+v, %v, want %d", got, err, want)
		}
	}
	save(testTime.Add(time.Minute), account("2", "c", true))
	off(1)
	save(testTime.Add(48*time.Hour), account("2", "c", false))
	off(1)
	save(testTime.Add(48*time.Hour), account("2", "c", true))
	off(0)
}
