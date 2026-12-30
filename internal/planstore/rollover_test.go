// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"errors"
	"testing"
	"time"
)

func (f *fixture) progress() RolloverProgress {
	f.t.Helper()
	p, err := ReadRollover(f.t.Context(), &f.db.View, f.settings, 2027, f.now)
	f.must(err)
	return p
}

// wantOpen checks whether another import or plan would be stopped.
func (f *fixture) wantOpen(want bool) {
	f.t.Helper()
	check := CheckNoRollover(f.t.Context(), &f.db.View, f.settings, f.now)
	_, create := f.plans.Create(f.t.Context(), f.newPlan(1))
	for what, err := range map[string]error{"check": check, "create": create} {
		if errors.Is(err, ErrRolloverOpen) != want || !want && err != nil {
			f.t.Errorf("%s: %v, want stopped: %t", what, err, want)
		}
	}
}

func (f *fixture) rollover(creates int) int64 {
	f.t.Helper()
	in := f.newPlan(creates)
	in.RolloverYear, in.SchoolYear, in.ResetGrades = 2027, 2028, "9,10"
	created, err := f.plans.Create(f.t.Context(), in)
	f.must(err)
	return created.ID
}

func TestRolloverPlans(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2027, time.July, 7, 12, 0, 0, 0, time.UTC)
	ctx := t.Context()

	id := f.rollover(1) // it is over no limit
	if state := f.state(id); state != StateNeedsApproval {
		t.Fatalf("a new plan is %s", state)
	}
	if _, err := f.plans.Start(ctx, id); !errors.Is(err, ErrWrongState) {
		t.Errorf("starting it without approval: %v", err)
	}
	f.wantOpen(false)

	id = f.rollover(1)
	f.must(f.plans.Approve(ctx, id, "boss", "ok"))
	f.wantOpen(true)
	if p := f.progress(); p.Open == nil || p.Open.ID != id || p.Started || p.Applied || p.ResetGrades != "" {
		t.Errorf("approved: %+v", p)
	}
	approved := f.now
	f.now = f.now.Add(Lifetime)
	f.wantOpen(false)
	if p := f.progress(); p != (RolloverProgress{}) {
		t.Errorf("approved, then expired: %+v", p)
	}

	f.now = approved.Add(Lifetime + time.Hour)
	id = f.rollover(2)
	f.must(f.plans.Approve(ctx, id, "boss", "ok"))
	_, err := f.plans.Start(ctx, id)
	f.must(err)
	f.must(f.plans.Finish(ctx, id, false))
	f.wantOpen(true)
	if p := f.progress(); p.Open == nil || !p.Started || p.Applied || p.ResetGrades != "9,10" {
		t.Errorf("partly done: %+v", p)
	}

	// A new one for the rest takes its place. Then a person ends the rollover.
	next := f.rollover(1)
	if p := f.progress(); p.Open != nil || !p.Started {
		t.Errorf("replaced: %+v", p)
	}
	f.must(f.plans.Approve(ctx, next, "boss", "ok"))
	f.must(f.plans.FinishRollover(ctx, 2027))
	if state := f.state(next); state != StateExpired {
		t.Errorf("the plan of a finished rollover is %s", state)
	}
	f.wantOpen(false)
	if saved, found, err := f.db.Rollover(ctx, 2027); err != nil || !found || saved.State != "complete" {
		t.Errorf("saved: %+v, %t, %v", saved, found, err)
	}
}

// A plan without changes is saved, because applying it ends the rollover.
func TestEmptyRolloverPlan(t *testing.T) {
	f := newFixture(t)
	id := f.rollover(0)
	if id == 0 {
		t.Fatal("no plan was saved")
	}
	f.must(f.plans.Approve(t.Context(), id, "boss", "ok"))
	_, err := f.plans.Start(t.Context(), id)
	f.must(err)
	f.must(f.plans.Finish(t.Context(), id, true))
	if p := f.progress(); !p.Applied || p.Open != nil {
		t.Errorf("got %+v", p)
	}
}
