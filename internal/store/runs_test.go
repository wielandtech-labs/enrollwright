// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestServiceRuns(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	wantSlot := func(want string) {
		t.Helper()
		if got, err := db.HandledSlot(t.Context()); err != nil || got != want {
			t.Errorf("the handled slot is %q, want %q: %v", got, want, err)
		}
	}
	wantSlot("")
	if err := db.SetHandledSlot(t.Context(), "2027-03-01 05:30"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2027, 3, 2, 10, 30, 0, 0, time.UTC)
	do := func(r ServiceRun) {
		t.Helper()
		r.StartedAt = at
		if r.ID, err = db.StartServiceRun(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		if runs, err := db.ServiceRuns(t.Context(), 1); err != nil || runs[0].Outcome != "" || !runs[0].FinishedAt.IsZero() {
			t.Fatalf("a run that goes on: %+v, %v", runs, err)
		}
		r.FinishedAt = at.Add(time.Minute)
		if err := db.FinishServiceRun(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		if runs, err := db.ServiceRuns(t.Context(), 1); err != nil || runs[0] != r {
			t.Fatalf("saved %+v, want %+v: %v", runs, r, err)
		}
	}
	do(ServiceRun{Reason: RunSchedule, Slot: "2027-03-02 05:30", Outcome: RunInterrupted, Detail: "stopped"})
	wantSlot("2027-03-01 05:30") // it has to run again
	do(ServiceRun{Reason: RunNewExport, Outcome: RunNothing})
	wantSlot("2027-03-01 05:30")
	do(ServiceRun{Reason: RunSchedule, Slot: "2027-03-02 05:30", Outcome: RunFailed})
	wantSlot("2027-03-02 05:30")
	if runs, err := db.ServiceRuns(t.Context(), 2); err != nil || len(runs) != 2 || runs[0].ID < runs[1].ID {
		t.Errorf("the newest two: %+v, %v", runs, err)
	}
	if err := db.FinishServiceRun(t.Context(), ServiceRun{ID: 99}); err == nil {
		t.Error("finished a run that never started")
	}
}

func TestRunsOfAPerson(t *testing.T) {
	db, _ := newStore(t)
	cutOff, err := db.StartServiceRun(t.Context(), ServiceRun{Reason: RunSchedule, Slot: "2027-03-02 05:30", StartedAt: testTime})
	if err != nil {
		t.Fatal(err)
	}
	run := ServiceRun{Reason: RunPerson, Person: "op@example.org", Job: JobPlan, StartedAt: testTime.Add(time.Hour)}
	if run.ID, err = db.StartServiceRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	// Only one run is going at a time, so the earlier one was cut off.
	if old, _, err := db.ServiceRun(t.Context(), cutOff); err != nil || old.Outcome != RunInterrupted || !old.FinishedAt.IsZero() {
		t.Errorf("the run that was cut off: %+v, %v", old, err)
	}
	if got, _, err := db.ServiceRun(t.Context(), run.ID); err != nil || got != run {
		t.Errorf("got %+v, %v, want %+v", got, err, run)
	}
	skips := []RunSkip{{StudentNumber: "000123", Target: "file", Kind: "move", Reason: "refused", Changes: 2}, {Target: "file", Kind: "create_ou", Reason: "refused", Changes: 1}}
	if err := db.SaveRunSkips(t.Context(), run.ID, skips); err != nil {
		t.Fatal(err)
	}
	if got, err := db.RunSkips(t.Context(), run.ID); err != nil || !reflect.DeepEqual(got, skips) {
		t.Errorf("got %+v, %v, want %+v", got, err, skips)
	}
	if err := db.CloseCutOffRuns(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _, err := db.ServiceRun(t.Context(), run.ID); err != nil || got.Outcome != RunInterrupted {
		t.Errorf("after the start of the service: %+v, %v", got, err)
	}
	for _, bad := range []ServiceRun{{Reason: RunPerson, Job: JobPlan}, {Reason: RunPerson, Person: "op"}, {Reason: RunSchedule, Person: "op", Job: JobPlan}} {
		if _, err := db.StartServiceRun(t.Context(), bad); err == nil {
			t.Errorf("saved %+v", bad)
		}
	}
}

// Runs from before people could start them are kept, with their numbers.
func TestOldRunsAreKept(t *testing.T) {
	released := migrations
	setMigrations(t, released[:18])
	s, path := oldStore(t)
	mustExec(t, s.db, `INSERT INTO service_runs (id, reason, slot, started_at, finished_at, outcome, detail) VALUES
		(4, 'schedule', '2027-03-02 05:30', ?, ?, 'nothing_to_change', 'Nothing.'), (7, 'resume', '', ?, '', '', '')`,
		formatTime(testTime), formatTime(testTime), formatTime(testTime))
	closeStore(t, s)
	migrations = released
	db := open(t, path)
	runs, err := db.ServiceRuns(t.Context(), -1)
	want := []ServiceRun{{ID: 7, Reason: RunResume, StartedAt: testTime},
		{ID: 4, Reason: RunSchedule, Slot: "2027-03-02 05:30", StartedAt: testTime, FinishedAt: testTime, Outcome: RunNothing, Detail: "Nothing."}}
	if err != nil || !reflect.DeepEqual(runs, want) {
		t.Errorf("got %+v, %v, want %+v", runs, err, want)
	}
	if id, err := db.StartServiceRun(t.Context(), ServiceRun{Reason: RunNewExport, StartedAt: testTime}); err != nil || id != 8 {
		t.Errorf("the next run is %d, %v, want 8", id, err)
	}
}
