// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"errors"
	"reflect"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
)

func TestSnapshots(t *testing.T) {
	f := newFixture(t)
	save := func(year, creates int) int64 {
		t.Helper()
		in := f.newPlan(creates)
		in.RolloverYear = year
		in.Snapshots = map[config.Target]plan.Snapshot{config.TargetGoogle: {
			Accounts: []plan.SnapshotAccount{{TargetID: "a", StudentNumber: "0012", Username: "mli", Groups: []string{"x"}}}, Others: []string{"b"},
		}}
		created, err := f.plans.Create(t.Context(), in)
		f.must(err)
		if created.Kept {
			t.Fatal("no new plan was saved")
		}
		got, err := f.plans.Snapshots(t.Context(), created.ID)
		f.must(err)
		if !reflect.DeepEqual(got, in.Snapshots) {
			t.Errorf("got %+v, want %+v", got, in.Snapshots)
		}
		return created.ID
	}
	first, second := save(2027, 1), save(2027, 2)
	if got, err := f.plans.Snapshots(t.Context(), first); err != nil || len(got) != 1 {
		t.Errorf("the accounts of an earlier plan this year are gone: %v", err)
	}
	third := save(2028, 1)
	for _, id := range []int64{first, second} {
		if got, err := f.plans.Snapshots(t.Context(), id); err != nil || got != nil {
			t.Errorf("plan %d of last year still has accounts: %v, %v", id, got, err)
		}
	}

	for _, edit := range []string{
		"UPDATE plan_snapshots SET accounts = x'00'", "UPDATE plan_snapshots SET target = 'entra'", "UPDATE plan_snapshots SET plan_id = 1",
	} {
		id := third
		if edit == "UPDATE plan_snapshots SET plan_id = 1" {
			id = 1
		}
		f.edit(edit)
		if _, err := f.plans.Snapshots(t.Context(), id); !errors.Is(err, ErrEdited) {
			t.Errorf("%s: got %v, want %v", edit, err, ErrEdited)
		}
	}

	in := f.newPlan(3)
	in.Snapshots = map[config.Target]plan.Snapshot{config.TargetGoogle: {}}
	if _, err := f.plans.Create(t.Context(), in); err == nil {
		t.Error("a plan that isn't for a rollover was saved with accounts")
	}
}
