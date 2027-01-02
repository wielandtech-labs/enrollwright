// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// wantUsable checks that a plan could be started now.
func (d *district) wantUsable(id int64) {
	d.t.Helper()
	settings, err := config.Load(d.settings)
	if err != nil {
		d.t.Fatal(err)
	}
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	if err != nil {
		d.t.Fatal(err)
	}
	db, err := store.OpenExisting(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	plans, err := planstore.Open(d.t.Context(), db, keys, settings, time.Now)
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := plans.Check(d.t.Context(), id); err != nil {
		d.t.Errorf("at %s: %v", time.Now(), err)
	}
}

// With one run a day and the same export, each day's plan can be approved and applied
// for most of that day. The clocks go forward on March 14, so that day's run is only 23
// hours after the one before.
func TestDailyRunsReportUsablePlans(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduledAt(t, "{times: ['05:30']}", time.March, 11)
		d.receiveMany()
		d.target(0, "enable", "google")
		d.serve()
		for day := int64(1); day <= 7; day++ {
			run := time.Date(2027, time.March, 11+int(day), 5, 30, 0, 0, d.zone())
			d.wait(time.Until(run.Add(12 * time.Hour)))
			last := d.runs()[0]
			if last.PlanID != day || last.Outcome != store.RunNeedsApproval {
				t.Fatalf("day %d: plan %d, %s", day, last.PlanID, last.Outcome)
			}
			if want := "It can be used until " + run.Add(24*time.Hour).Format("January 2, 2006 at 15:04"); !strings.Contains(last.Detail, want) {
				t.Errorf("day %d: no %q in %q", day, want, last.Detail)
			}
			if day > 1 {
				if want := fmt.Sprintf("Plan %d had the same changes, but too little time left, so plan %d replaced it. A person had approved it. That approval does not count for plan %d, which needs its own.", day-1, day, day); !strings.Contains(last.Detail, want) {
					t.Errorf("day %d: no %q in %q", day, want, last.Detail)
				}
			}
			d.plan(0, "approve", fmt.Sprint(day), "--reason", "new school")
			d.wantUsable(day)
		}
		d.stop()
		d.applyPlan(0, "7")
	})
}

// An approval of the afternoon still counts the next morning.
func TestRunKeepsAnApprovedPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30', '13:00']}")
		d.receiveMany()
		d.target(0, "enable", "google")
		d.serve()
		d.wait(4 * time.Hour) // 16:00
		d.plan(0, "approve", "1", "--reason", "new school")
		d.wait(16 * time.Hour) // 08:00
		d.stop()
		d.wantRuns("2027-03-01 13:00 needs_approval", "2027-03-02 05:30 plan_ready")
		if r := d.runs()[0]; r.PlanID != 1 || !strings.Contains(r.Detail, "It can be used until March 2, 2027 at 13:00.") {
			t.Errorf("the morning's run: %+v", r)
		}
		d.applyPlan(0, "1")
	})
}

// Whatever ends an approved plan, and wherever the new one is made, people are told.
func TestReplacingAnApprovedPlanIsNotSilent(t *testing.T) {
	const own = "A person had approved it. That approval does not count for plan 2, which needs its own."
	for name, tt := range map[string]struct {
		change func(*scheduled)
		want   string
	}{
		"age": {func(d *scheduled) { d.wait(20*time.Hour + time.Minute) },
			"Plan 1 had the same changes, but too little time left, so plan 2 replaced it. " + own},
		"export": {func(d *scheduled) {
			d.receiveMany()
			text := readFile(d.t, d.export)
			write(d.t, d.export, text+strings.ReplaceAll(strings.Split(text, "\n")[1], "001001", "002099")+"\n")
		}, "Plan 1 has expired, because this is a newer look at the directory. " + own},
		"settings": {func(d *scheduled) {
			write(d.t, d.settings, strings.Replace(readFile(d.t, d.settings), testSchedule, "\nlimits: {max_disable_percent: 3}"+testSchedule, 1))
		}, "Plan 1 has expired, because this is a newer look at the directory. " + own},
		"nothing left": {func(d *scheduled) { d.apply(d.latest()) },
			"Plan 1 has expired, because this is a newer look at the directory. A person had approved it."},
	} {
		for _, where := range []string{"command", "service", "dashboard"} {
			t.Run(name+" "+where, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := newDashboardRuns(t, newScheduled(t, "{on_new_export: true}"))
					d.receiveMany()
					d.target(0, "enable", "google")
					d.plan(11, "create")
					d.plan(0, "approve", "1", "--reason", "new school")
					tt.change(d.scheduled)
					var text string
					switch where {
					case "command":
						code := 11
						if name == "nothing left" {
							code = 0
						}
						d.plan(code, "create")
						text = d.stdout
					case "service":
						soon := time.Now().Add(3 * time.Minute).In(d.zone()).Format("15:04")
						d.start()
						d.schedule("{times: ['" + soon + "']}")
						d.wait(5 * time.Minute)
						d.stop()
						text = d.scheduled.runs()[0].Detail
						if !strings.Contains(d.log.String(), tt.want) {
							t.Errorf("no %q in the messages:\n%s", tt.want, d.log)
						}
					case "dashboard":
						d.start()
						text = d.ends(d.press("/", "/plans/new", nil))
						d.stop()
					}
					if !strings.Contains(text, tt.want) {
						t.Errorf("no %q in\n%s", tt.want, text)
					}
				})
			})
		}
	}
}

func (d *district) zone() *time.Location {
	d.t.Helper()
	settings, err := config.Load(d.settings)
	if err != nil {
		d.t.Fatal(err)
	}
	return settings.District.Timezone
}

// The dashboard says why there is a new plan although nothing changed. A scheduled run
// doesn't, because that happens each day.
func TestReplacingAnUnapprovedPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const note = "Plan 1 had the same changes, but too little time left, so plan 2 replaced it."
		d := newDashboardRuns(t, newScheduled(t, "{on_new_export: true}"))
		d.receiveMany()
		d.target(0, "enable", "google")
		d.plan(11, "create")
		d.wait(12*time.Hour + time.Minute)
		d.start()
		text := d.ends(d.press("/", "/plans/new", nil), "Plan 2 has 72 changes. It can be used until March 3, 2027 at 00:01.", note)
		if strings.Contains(text, "approved it") {
			t.Errorf("nobody had approved it:\n%s", text)
		}
		d.stop()
		d.wait(13 * time.Hour)
		d.plan(11, "create")
		d.wantOutput("Plan 2 had the same changes, but too little time left, so plan 3 replaced it.\n")
	})
}
