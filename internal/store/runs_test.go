// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"path/filepath"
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
