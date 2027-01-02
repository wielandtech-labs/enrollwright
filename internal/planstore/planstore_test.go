// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const settingsText = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [google]
google: {customer_id: C0test, group_domain: students.example.org}
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students]}
`

var start = time.Date(2027, time.March, 1, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t            *testing.T
	path, folder string
	db           *store.Store
	keys         *secrets.Store
	settings     *config.Settings
	now          time.Time
	plans        *Store
}

// emptyDatabase is a database without rows. Copying it is much faster than
// making the tables for each test, which would slow down the timed tests of other
// packages that run at the same moment.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "planstore")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "e.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, path: filepath.Join(dir, "e.db"), folder: filepath.Join(dir, "secrets"), now: start}
	empty, err := emptyDatabase()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	if f.db, err = store.OpenExisting(t.Context(), f.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	if f.keys, err = secrets.Open(f.folder); err != nil {
		t.Fatal(err)
	}
	f.importStudents()
	f.open(settingsText)
	return f
}

func (f *fixture) open(settings string) {
	f.t.Helper()
	var err error
	if f.settings, err = config.Parse("test.yaml", []byte(settings)); err != nil {
		f.t.Fatal(err)
	}
	if f.plans, err = Open(f.t.Context(), f.db, f.keys, f.settings, func() time.Time { return f.now }); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) importStudents() {
	f.t.Helper()
	grade, err := core.ParseGrade("9")
	if err != nil {
		f.t.Fatal(err)
	}
	_, err = f.db.SaveImport(f.t.Context(), store.Import{Source: "a.csv", FileHash: "x", ImportedAt: f.now},
		[]core.Student{{StudentNumber: "1", Status: core.StatusActive, First: "Mei", Last: "Li", Grade: grade, School: "300"}})
	if err != nil {
		f.t.Fatal(err)
	}
}

// newPlan creates accounts for students 1 to creates. More than 25 are over a
// limit.
func (f *fixture) newPlan(creates int) NewPlan {
	f.t.Helper()
	in := NewPlan{Person: "maker", TargetNames: map[config.Target]string{config.TargetGoogle: "google"}, Groups: []string{"students-300"}}
	latest, _, err := f.db.LatestImport(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	in.ImportID = latest.ID
	input := plan.Input{
		Targets: []config.Target{config.TargetGoogle},
		Existing: map[config.Target]plan.Existing{config.TargetGoogle: {
			OUs: []string{"/Students"}, Capabilities: core.Capabilities{Changes: []core.ChangeKind{core.ChangeCreateOU, core.ChangeCreate, core.ChangeAddGroup}},
		}},
	}
	for i := 1; i <= creates; i++ {
		number := fmt.Sprint(i)
		input.Students = append(input.Students, number)
		input.Desired = append(input.Desired, core.DesiredAccount{
			Target: string(config.TargetGoogle), StudentNumber: number, Username: "s" + number, Email: "s" + number + "@example.org",
			Enabled: true, Placement: "/Students/300", Groups: []string{"students-300"}, Fields: map[string]string{core.FieldFirstName: "Mei <&>"},
		})
		in.Usernames = append(in.Usernames, rules.AssignedUsername{
			Username: rules.Username{StudentNumber: number, Username: "s" + number, First: "Mei", Last: "Li"}, Unsaved: true,
		})
	}
	input.Review = []rules.ReviewItem{{StudentNumber: "1", Kind: rules.ReviewNameChanged, Detail: "look"}}
	made, err := plan.Make(input)
	if err != nil {
		f.t.Fatal(err)
	}
	if in.Checked, err = guard.Check(guard.Input{
		Plan: made, Existing: input.Existing, Students: input.Students, ManagedOUs: f.settings.Placement.ManagedOUs, MaxDisablePercent: 2,
		Scanned: map[config.Target]bool{config.TargetGoogle: true},
	}); err != nil {
		f.t.Fatal(err)
	}
	return in
}

func (f *fixture) create(creates int) int64 {
	f.t.Helper()
	created, err := f.plans.Create(f.t.Context(), f.newPlan(creates))
	if err != nil {
		f.t.Fatal(err)
	}
	return created.ID
}

func (f *fixture) state(id int64) State {
	f.t.Helper()
	p, err := f.plans.Get(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.State
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

// edit changes the database behind Enrollwright's back.
func (f *fixture) edit(query string) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(f.t.Context(), query); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

func (f *fixture) events() []string {
	f.t.Helper()
	var events []string
	f.must(f.db.EachAuditEvent(f.t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
		events = append(events, fmt.Sprintf("%s %d %s %s %s", e.Kind, e.PlanID, e.Person, e.Reason, e.Result))
		return nil
	}))
	return events
}

func TestSavedAsMade(t *testing.T) {
	f := newFixture(t)
	in := f.newPlan(3)
	created, err := f.plans.Create(t.Context(), in)
	f.must(err)
	got, err := f.plans.Get(t.Context(), created.ID)
	f.must(err)
	if !reflect.DeepEqual(got.Steps, in.Checked.Steps()) || !reflect.DeepEqual(got.Review, in.Checked.Review()) || !reflect.DeepEqual(got.TargetNames, in.TargetNames) {
		t.Errorf("got  %+v\nwant %+v", got, in.Checked)
	}
	want := Plan{ID: 1, State: StateReady, CreatedAt: start, CreatedBy: "maker", ImportID: 1, Changes: len(in.Checked.Steps())}
	if got.Plan != want || len(got.Limits) != 0 {
		t.Errorf("got %+v, want %+v", got.Plan, want)
	}
	usernames, err := f.db.ReservedUsernames(t.Context())
	f.must(err)
	if len(usernames) != 3 || usernames[0] != (store.Reservation{Username: "s1", StudentNumber: "1", First: "Mei", Last: "Li", ReservedAt: start}) {
		t.Errorf("saved usernames %+v", usernames)
	}
}

// Every pair of states, through the function that all changes of state use.
func TestEveryStateChange(t *testing.T) {
	allowed := map[string]bool{}
	for _, pair := range strings.Fields(`
		ready>applying ready>rejected ready>expired
		needs_approval>approved needs_approval>rejected needs_approval>expired
		approved>applying approved>rejected approved>expired
		applying>applying applying>applied applying>partial applying>expired
		partial>applying partial>expired`) {
		allowed[pair] = true
	}
	states := []State{StateReady, StateNeedsApproval, StateApproved, StateApplying, StatePartial, StateApplied, StateRejected, StateExpired}
	f := newFixture(t)
	tried := 0
	for _, from := range append(states, "", "other") {
		for _, to := range append(states, "", "other") {
			row := store.PlanRow{ID: 1, State: string(from)}
			err := f.plans.move(&row, to, nil)
			if allowed[string(from+">"+to)] {
				tried++
				if err != nil || row.State != string(to) {
					t.Errorf("%s to %s: %v", from, to, err)
				}
			} else if !errors.Is(err, ErrWrongState) || row.State != string(from) || row.MAC != nil {
				t.Errorf("%s to %s was not refused: %v", from, to, err)
			}
		}
	}
	if tried != len(allowed) {
		t.Errorf("%d of %d allowed changes tried", tried, len(allowed))
	}
}

// What a caller can do in each state, saved for real.
func TestActionsInEveryState(t *testing.T) {
	const creates = 26 // over the limit
	reach := map[State]func(f *fixture, id int64){
		StateReady:         func(*fixture, int64) {},
		StateNeedsApproval: func(*fixture, int64) {},
		StateApproved:      func(f *fixture, id int64) { f.must(f.plans.Approve(t.Context(), id, "boss", "ok")) },
		StateApplying: func(f *fixture, id int64) {
			_, err := f.plans.Start(t.Context(), id)
			f.must(err)
		},
		StateRejected: func(f *fixture, id int64) { f.must(f.plans.Reject(t.Context(), id, "boss", "")) },
		StateExpired:  func(f *fixture, _ int64) { f.importStudents() },
	}
	reach[StatePartial] = func(f *fixture, id int64) {
		reach[StateApplying](f, id)
		f.must(f.plans.Finish(t.Context(), id, false))
	}
	reach[StateApplied] = func(f *fixture, id int64) {
		reach[StateApplying](f, id)
		f.must(f.plans.Finish(t.Context(), id, true))
	}
	actions := map[string]struct {
		do   func(f *fixture, id int64) error
		to   State
		from []State
	}{
		"approve": {func(f *fixture, id int64) error { return f.plans.Approve(t.Context(), id, "boss", "ok") },
			StateApproved, []State{StateNeedsApproval}},
		"reject": {func(f *fixture, id int64) error { return f.plans.Reject(t.Context(), id, "boss", "no") },
			StateRejected, []State{StateReady, StateNeedsApproval, StateApproved}},
		"start": {func(f *fixture, id int64) error { _, err := f.plans.Start(t.Context(), id); return err },
			StateApplying, []State{StateReady, StateApproved, StateApplying, StatePartial}},
		"finish": {func(f *fixture, id int64) error { return f.plans.Finish(t.Context(), id, true) },
			StateApplied, []State{StateApplying}},
	}
	for state, get := range reach {
		for name, action := range actions {
			t.Run(string(state)+" "+name, func(t *testing.T) {
				f := newFixture(t)
				f.t = t
				n := 1
				if state == StateNeedsApproval || state == StateApproved {
					n = creates
				}
				id := f.create(n)
				get(f, id)
				if got := f.state(id); got != state {
					t.Fatalf("the plan is %s, want %s", got, state)
				}
				events := f.events()
				err := action.do(f, id)
				want := state
				if slices.Contains(action.from, state) {
					want = action.to
					if err != nil {
						t.Error(err)
					}
				} else {
					if !errors.Is(err, ErrWrongState) && !errors.Is(err, ErrExpired) {
						t.Errorf("not refused: %v", err)
					}
					if after := f.events(); !slices.Equal(after, events) {
						t.Errorf("refused, but the log has %q", after)
					}
				}
				if got := f.state(id); got != want {
					t.Errorf("the plan is %s now, want %s", got, want)
				}
			})
		}
	}
}

func TestDecisionsAreRecorded(t *testing.T) {
	f := newFixture(t)
	id := f.create(26)
	if err := f.plans.Approve(t.Context(), id, "boss", "  "); err == nil {
		t.Error("approved without a reason")
	}
	if err := f.plans.Approve(t.Context(), id, "", "ok"); err == nil {
		t.Error("approved by nobody")
	}
	f.now = f.now.Add(time.Hour)
	f.must(f.plans.Approve(t.Context(), id, "boss", "new school"))
	p, err := f.plans.Get(t.Context(), id)
	f.must(err)
	if p.ApprovedBy != "boss" || p.ApprovalReason != "new school" || !p.ApprovedAt.Equal(f.now) || len(p.Limits) != 1 || p.Limits[0].Count != 26 {
		t.Errorf("got %+v, limits %+v", p.Plan, p.Limits)
	}
	f.must(f.plans.Reject(t.Context(), id, "other", "too soon"))
	want := []string{
		"approve_plan 1 boss new school started", "approve_plan 1 boss new school ok",
		"reject_plan 1 other too soon started", "reject_plan 1 other too soon ok",
	}
	if got := f.events(); !slices.Equal(got, want) {
		t.Errorf("the log has %q", got)
	}
	if _, err := audit.Verify(t.Context(), &f.db.View, f.keys, nil); err != nil {
		t.Error(err)
	}
}

func TestExpiry(t *testing.T) {
	later := func(d time.Duration) func(*fixture) { return func(f *fixture) { f.now = f.now.Add(d) } }
	for name, tt := range map[string]struct {
		change func(*fixture)
		why    string // empty if the plan can still be used
	}{
		"just before 24 hours": {later(24*time.Hour - time.Millisecond), ""},
		"at 24 hours":          {later(24 * time.Hour), "24 hours"},
		"clock turned back":    {later(-time.Minute), "clock"},
		"newer import":         {func(f *fixture) { f.importStudents() }, "newer import"},
		"settings":             {func(f *fixture) { f.open(settingsText + "limits: {max_disable_percent: 3}\n") }, "settings"},
		"comment in settings":  {func(f *fixture) { f.open("# note\n" + settingsText) }, ""},
	} {
		// A plan that needs approval, one that has it, and one that was cut off.
		for _, state := range []State{StateNeedsApproval, StateApproved, StateApplying, StatePartial} {
			t.Run(name+" "+string(state), func(t *testing.T) {
				f := newFixture(t)
				id := f.create(26)
				use := func() error { _, err := f.plans.Start(t.Context(), id); return err }
				if state == StateNeedsApproval {
					use = func() error { return f.plans.Approve(t.Context(), id, "boss", "ok") }
				} else {
					f.must(f.plans.Approve(t.Context(), id, "boss", "ok"))
				}
				if state.started() {
					f.must(use())
				}
				if state == StatePartial {
					f.must(f.plans.Finish(t.Context(), id, false))
				}
				before := f.now
				tt.change(f)
				if tt.why == "" {
					f.must(use())
					return
				}
				if got := f.state(id); got != StateExpired {
					t.Errorf("it is shown as %s", got)
				}
				if err := use(); !errors.Is(err, ErrExpired) || !strings.Contains(err.Error(), tt.why) {
					t.Errorf("got %v, want %q", err, tt.why)
				}
				// It stays expired, even if the settings or the clock go back.
				f.now = before
				f.open(settingsText)
				if err := use(); !errors.Is(err, ErrExpired) {
					t.Errorf("it could be used again: %v", err)
				}
			})
		}
	}
}

// A run that takes long can still record its end.
func TestFinishAfterExpiry(t *testing.T) {
	f := newFixture(t)
	id := f.create(1)
	_, err := f.plans.Start(t.Context(), id)
	f.must(err)
	f.now = f.now.Add(25 * time.Hour)
	f.must(f.plans.Finish(t.Context(), id, true))
	if got := f.state(id); got != StateApplied {
		t.Errorf("the plan is %s", got)
	}
}

func TestEditedPlans(t *testing.T) {
	edits := map[string]string{
		"approve it":      "UPDATE plans SET state = 'approved', approved_by = 'boss', approved_at = created_at, approval_reason = 'ok'",
		"add a change":    "INSERT INTO plan_changes SELECT plan_id, 999, 'x', target, kind, student_number, target_id, before_values, after_values, base_version, reason FROM plan_changes WHERE position = 2",
		"remove a change": "DELETE FROM plan_changes WHERE position = 2",
		"swap changes":    "UPDATE plan_changes SET position = CASE position WHEN 2 THEN -3 ELSE -2 END WHERE position IN (2, 3); UPDATE plan_changes SET position = -position WHERE position < 0",
		"renumber it":     "PRAGMA foreign_keys = 0; UPDATE plans SET id = 7; UPDATE plan_changes SET plan_id = 7",
	}
	// Every column, so that one added later can't be forgotten.
	f := newFixture(t)
	db, err := sql.Open("sqlite", f.path)
	f.must(err)
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `
		SELECT 'plans', name, type FROM pragma_table_info('plans') WHERE name <> 'id'
		UNION ALL SELECT 'plan_changes', name, type FROM pragma_table_info('plan_changes') WHERE name <> 'plan_id'`)
	f.must(err)
	columns := 0
	for rows.Next() {
		var table, column, kind string
		f.must(rows.Scan(&table, &column, &kind))
		value := map[string]string{"INTEGER": column + " + 100", "TEXT": column + " || ' '", "BLOB": "x'00'"}[kind]
		where := ""
		if table == "plan_changes" {
			where = " WHERE position = 2"
		}
		edits[table+"."+column] = fmt.Sprintf("PRAGMA foreign_keys = 0; UPDATE %s SET %s = %s%s", table, column, value, where)
		columns++
	}
	f.must(rows.Err())
	if columns < 25 {
		t.Fatalf("only %d columns found", columns)
	}
	for name, query := range edits {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			id := f.create(26)
			if name != "approve it" {
				f.must(f.plans.Approve(t.Context(), id, "boss", "ok"))
			}
			events := len(f.events())
			f.edit(query)
			if name == "renumber it" {
				id = 7
			}
			wanted := ErrEdited
			if name == "plans.key_id" {
				wanted = ErrOtherKey
			}
			_, startErr := f.plans.Start(t.Context(), id)
			_, getErr := f.plans.Get(t.Context(), id)
			for what, err := range map[string]error{
				"start": startErr, "show": getErr, "finish": f.plans.Finish(t.Context(), id, true),
				"approve": f.plans.Approve(t.Context(), id, "boss", "ok"), "reject": f.plans.Reject(t.Context(), id, "boss", ""),
			} {
				if !errors.Is(err, wanted) {
					t.Errorf("%s: got %v, want %v", what, err, wanted)
				}
			}
			if len(f.events()) != events {
				t.Error("the log has a decision about an edited plan")
			}
			// A new plan must not rely on the edited one.
			if next := f.create(26); next == id {
				t.Error("the edited plan was kept")
			}
			list, err := f.plans.List(t.Context())
			f.must(err)
			if inChanges := strings.Contains(query, "plan_changes"); !inChanges && !errors.Is(list[len(list)-1].Problem, wanted) && !errors.Is(list[0].Problem, wanted) {
				t.Errorf("the list shows no problem: %+v", list)
			}
		})
	}
}

func TestSchoolYear(t *testing.T) {
	f := newFixture(t)
	in := f.newPlan(1)
	in.SchoolYear = 2027
	created, err := f.plans.Create(t.Context(), in)
	f.must(err)
	p, err := f.plans.Get(t.Context(), created.ID)
	f.must(err)
	if p.SchoolYear != 2027 {
		t.Errorf("school year %d, want 2027", p.SchoolYear)
	}
	// The same changes in another year can have other passwords.
	in = f.newPlan(1)
	in.SchoolYear = 2028
	if created, err = f.plans.Create(t.Context(), in); err != nil || created.Kept {
		t.Errorf("another school year: %+v, %v", created, err)
	}
	for _, query := range []string{"UPDATE plans SET school_year = 2029 WHERE id = 2", "UPDATE plans SET school_year = 0 WHERE id = 2"} {
		f.edit(query)
		if _, err := f.plans.Start(t.Context(), 2); !errors.Is(err, ErrEdited) {
			t.Errorf("%s: %v, want ErrEdited", query, err)
		}
	}
}

func TestChangesCannotMoveBetweenPlans(t *testing.T) {
	f := newFixture(t)
	first := f.create(1)
	second := f.create(2)
	f.edit(fmt.Sprintf("DELETE FROM plan_changes WHERE plan_id = %d; UPDATE plan_changes SET plan_id = %d WHERE plan_id = %d", second, second, first))
	if _, err := f.plans.Start(t.Context(), second); !errors.Is(err, ErrEdited) {
		t.Errorf("got %v, want ErrEdited", err)
	}
}

func TestOnePlanAtATime(t *testing.T) {
	f := newFixture(t)
	first := f.create(26)
	f.must(f.plans.Approve(t.Context(), first, "boss", "ok"))

	f.now = f.now.Add(time.Hour)
	again := f.newPlan(26)
	for i := range again.Usernames {
		again.Usernames[i].Unsaved = false // as a second look finds them
	}
	created, err := f.plans.Create(t.Context(), again)
	f.must(err)
	if created.ID != first || !created.Kept || created.Replaced != nil || f.state(first) != StateApproved {
		t.Errorf("the same plan again: %+v", created)
	}

	// The school year is saved, but a year that was given for no reason makes no
	// difference.
	year := f.newPlan(26)
	year.SchoolYear = 2027
	created, err = f.plans.Create(t.Context(), year)
	f.must(err)
	if created.ID != first {
		t.Errorf("the same plan with a school year: %+v", created)
	}

	created, err = f.plans.Create(t.Context(), f.newPlan(27))
	f.must(err)
	if created.ID != 2 || created.Kept || !slices.Equal(created.Replaced, []int64{first}) {
		t.Errorf("another plan: %+v", created)
	}
	if err := f.plans.Reject(t.Context(), first, "boss", ""); !errors.Is(err, ErrExpired) || !strings.Contains(err.Error(), "plan 2 replaced it") {
		t.Errorf("the replaced plan: %v", err)
	}

	// The same changes, but the plan is too old to keep.
	f.now = f.now.Add(24 * time.Hour)
	if third := f.create(27); third != 3 || f.state(2) != StateExpired {
		t.Errorf("after a day, the plan is %d", third)
	}

	// A plan that started is not kept, because some of it may be done.
	f.must(f.plans.Approve(t.Context(), 3, "boss", "ok"))
	_, err = f.plans.Start(t.Context(), 3)
	f.must(err)
	if fourth := f.create(27); fourth != 4 {
		t.Errorf("the plan after one that was cut off is %d", fourth)
	}

	// With nothing to change, there is no plan, and the last one is out of date.
	created, err = f.plans.Create(t.Context(), f.newPlan(0))
	f.must(err)
	if created.ID != 0 || !slices.Equal(created.Replaced, []int64{4}) || f.state(4) != StateExpired {
		t.Errorf("nothing to change: %+v", created)
	}
}

// A plan with the same changes is kept only if enough time is left to use it.
func TestPlanWithLittleTimeLeftIsReplaced(t *testing.T) {
	for _, tt := range []struct {
		name     string
		creates  int // more than 25 need approval
		approved bool
		left     time.Duration
		kept     bool
	}{
		{"waiting, 12 hours", 26, false, 12 * time.Hour, true},
		{"waiting, just under 12 hours", 26, false, 12*time.Hour - time.Millisecond, false},
		{"ready, 12 hours", 1, false, 12 * time.Hour, true},
		{"ready, just under 12 hours", 1, false, 12*time.Hour - time.Millisecond, false},
		{"waiting, no time", 26, false, 0, false},
		{"approved, no time", 26, true, 0, false},
		{"approved, 4 hours", 26, true, 4 * time.Hour, true},
		{"approved, just under 4 hours", 26, true, 4*time.Hour - time.Millisecond, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			first := f.create(tt.creates)
			made := f.now
			if tt.approved {
				f.must(f.plans.Approve(t.Context(), first, "boss", "ok"))
			}
			f.now = made.Add(Lifetime - tt.left)
			created, err := f.plans.Create(t.Context(), f.newPlan(tt.creates))
			f.must(err)
			if tt.kept {
				if created.ID != first || !created.Kept || created.Aged != 0 {
					t.Errorf("got %+v, want the same plan", created)
				}
				// It gets no more time.
				f.now = made.Add(Lifetime)
				if f.state(first) != StateExpired {
					t.Error("a kept plan can be used after 24 hours")
				}
				return
			}
			if created.ID == first || created.Kept || created.Aged != first || !slices.Equal(created.Replaced, []int64{first}) ||
				slices.Contains(created.Approved, first) != tt.approved {
				t.Errorf("got %+v, want another plan", created)
			}
			if f.state(first) != StateExpired {
				t.Error("the old plan can still be used")
			}
			p, err := f.plans.Get(t.Context(), created.ID)
			f.must(err)
			if p.ApprovedBy != "" || p.State == StateApproved || p.State != created.State {
				t.Errorf("the new plan is %s, approved by %q", p.State, p.ApprovedBy)
			}
			f.now = f.now.Add(Lifetime - time.Millisecond)
			if !f.state(created.ID).Open() {
				t.Error("the new plan doesn't have 24 hours")
			}
		})
	}
}

// Create names each approved plan that it replaces, for whatever reason.
func TestReplacedApprovalsAreNamed(t *testing.T) {
	for name, change := range map[string]func(*fixture) int{
		"other changes":     func(*fixture) int { return 27 },
		"nothing to change": func(*fixture) int { return 0 },
		"newer import":      func(f *fixture) int { f.importStudents(); return 26 },
		"cut off":           func(f *fixture) int { _, err := f.plans.Start(f.t.Context(), 1); f.must(err); return 26 },
		"settings":          func(f *fixture) int { f.open(settingsText + "limits: {max_disable_percent: 3}\n"); return 26 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.must(f.plans.Approve(t.Context(), f.create(26), "boss", "ok"))
			created, err := f.plans.Create(t.Context(), f.newPlan(change(f)))
			f.must(err)
			if !slices.Equal(created.Approved, []int64{1}) || created.Kept || created.Aged != 0 {
				t.Errorf("got %+v", created)
			}
		})
	}
}

func TestGroupsAreKeptOnceARunHappened(t *testing.T) {
	f := newFixture(t)
	groups := func() []string {
		names, err := f.db.EarlierGroups(t.Context())
		f.must(err)
		return names
	}
	mistake := f.newPlan(1)
	mistake.Groups = []string{"staff"}
	created, err := f.plans.Create(t.Context(), mistake)
	f.must(err)
	f.must(f.plans.Reject(t.Context(), created.ID, "boss", "wrong group"))
	if got := groups(); got != nil {
		t.Errorf("a rejected plan left %q", got)
	}
	id := f.create(2)
	for range 2 {
		_, err = f.plans.Start(t.Context(), id)
		f.must(err)
	}
	none := f.newPlan(0)
	none.Groups = []string{"students-100", "students-300"}
	_, err = f.plans.Create(t.Context(), none)
	f.must(err)
	if got := groups(); !slices.Equal(got, []string{"students-100", "students-300"}) {
		t.Errorf("got %q", got)
	}
}

func TestCreateSavesAllOrNothing(t *testing.T) {
	f := newFixture(t)
	first := f.create(1)
	// s3 goes to someone else after the plan was made.
	in := f.newPlan(3)
	f.must(f.db.ReserveUsernames(t.Context(), []store.Reservation{{Username: "S3", StudentNumber: "9", First: "Ana", Last: "Ek", ReservedAt: start}}))
	if _, err := f.plans.Create(t.Context(), in); !errors.Is(err, store.ErrUsernameTaken) {
		t.Fatalf("got %v, want ErrUsernameTaken", err)
	}
	usernames, err := f.db.ReservedUsernames(t.Context())
	f.must(err)
	list, err := f.plans.List(t.Context())
	f.must(err)
	if len(usernames) != 2 || len(list) != 1 || f.state(first) != StateReady {
		t.Errorf("usernames %+v, plans %+v", usernames, list)
	}
}

func TestCreateRefusesWrongInput(t *testing.T) {
	f := newFixture(t)
	for name, change := range map[string]func(*NewPlan){
		"no person":        func(in *NewPlan) { in.Person = "" },
		"no import":        func(in *NewPlan) { in.ImportID = 0 },
		"older import":     func(*NewPlan) { f.importStudents() },
		"no username":      func(in *NewPlan) { in.Usernames = nil },
		"another username": func(in *NewPlan) { in.Usernames[0].Username.Username = "other" },
	} {
		in := f.newPlan(1)
		change(&in)
		if _, err := f.plans.Create(t.Context(), in); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	if _, err := changeRows([]plan.Step{{Change: core.Change{Password: core.NewSecret("hunter2")}}}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a password in a plan: %v", err)
	}
	list, err := f.plans.List(t.Context())
	f.must(err)
	if len(list) != 0 {
		t.Errorf("plans %+v", list)
	}
}

func TestLostKey(t *testing.T) {
	f := newFixture(t)
	reader := func() *Reader {
		r, err := NewReader(&f.db.View, f.keys, f.settings, func() time.Time { return f.now })
		f.must(err)
		return r
	}
	id := f.create(26)
	f.must(f.plans.Approve(t.Context(), id, "boss", "ok"))
	f.must(os.Remove(filepath.Join(f.folder, "audit-key")))
	if _, err := reader().List(t.Context()); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("list without the key: %v", err)
	}
	if _, err := reader().Get(t.Context(), id); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("show without the key: %v", err)
	}
	if _, err := Open(t.Context(), f.db, f.keys, f.settings, time.Now); err == nil {
		t.Error("opened for writing without the key")
	}

	f.must(audit.NewKey(t.Context(), f.db, f.keys, time.Now, "tech", "lost"))
	f.open(settingsText)
	if _, err := f.plans.Start(t.Context(), id); !errors.Is(err, ErrOtherKey) {
		t.Errorf("start with a new key: %v", err)
	}
	if next := f.create(26); next == id {
		t.Error("a plan that can't be checked was kept")
	}
}

func TestReaderBeforeTheFirstPlan(t *testing.T) {
	f := newFixture(t)
	f.must(os.Remove(filepath.Join(f.folder, "audit-key")))
	r, err := NewReader(&f.db.View, f.keys, f.settings, time.Now)
	f.must(err)
	if list, err := r.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("got %v, %v", list, err)
	}
	if _, err := r.Get(t.Context(), 1); !errors.Is(err, store.ErrNoPlan) {
		t.Errorf("got %v, want ErrNoPlan", err)
	}
}

// A plan is tied to the server that its accounts were read from.
func TestServers(t *testing.T) {
	f := newFixture(t)
	names := map[config.Target]string{config.TargetGoogle: "google"}
	last := func() string {
		t.Helper()
		servers, err := f.plans.LastServers(t.Context(), names)
		f.must(err)
		return servers[config.TargetGoogle]
	}
	f.create(1)
	if got := last(); got != "" {
		t.Errorf("got %q from a plan without a server", got)
	}
	save := func(server string) int64 {
		t.Helper()
		in := f.newPlan(1)
		in.Servers = map[config.Target]string{config.TargetGoogle: server}
		created, err := f.plans.Create(t.Context(), in)
		f.must(err)
		return created.ID
	}
	first := save("dc1")
	if again := save("dc1"); again != first {
		t.Error("the same plan was saved twice")
	}
	second := save("dc2")
	if second == first {
		t.Error("a plan for another server is not the same plan")
	}
	p, err := f.plans.Get(t.Context(), second)
	f.must(err)
	if p.Servers[config.TargetGoogle] != "dc2" || last() != "dc2" {
		t.Errorf("servers %v, last %q", p.Servers, last())
	}
	names[config.TargetGoogle] = "another domain"
	if got := last(); got != "" {
		t.Errorf("got %q for another domain", got)
	}
	names[config.TargetGoogle] = "google"
	f.edit(fmt.Sprintf(`UPDATE plans SET servers = '{"google":"dc3"}' WHERE id = %d`, second))
	if got := last(); got != "dc1" {
		t.Errorf("got %q after an edit, want the plan before it", got)
	}
}
