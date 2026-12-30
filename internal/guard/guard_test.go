// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

const (
	google = config.TargetGoogle
	ad     = config.TargetAD
)

func number(i int) string { return fmt.Sprintf("%05d", i) }

// input returns n active students, each with an active account in Google, and an
// empty plan.
func input(t *testing.T, n int) Input {
	t.Helper()
	in := Input{ManagedOUs: [][]string{{"Students"}}, MaxDisablePercent: 2, Scanned: map[config.Target]bool{google: true}}
	var accounts []core.Account
	for i := range n {
		in.Students = append(in.Students, number(i))
		accounts = append(accounts, core.Account{
			TargetID: "id-" + number(i), StudentNumber: number(i), Enabled: true, Placement: "/Students/300", Version: "1",
		})
	}
	in.Existing = map[config.Target]plan.Existing{google: {Accounts: accounts}}
	return in
}

// step returns a change with everything that its kind needs. The placement is
// used only by the kinds that set one.
func step(target config.Target, kind core.ChangeKind, i int, placement string) plan.Step {
	c := core.Change{Kind: kind, StudentNumber: number(i), TargetID: "id-" + number(i)}
	switch kind {
	case core.ChangeCreateOU:
		c.TargetID, c.StudentNumber = "", ""
		c.After = map[string]string{core.KeyPlacement: placement}
	case core.ChangeCreate:
		c.TargetID = ""
		c.After = map[string]string{
			core.KeyStudentNumber: number(i), core.KeyUsername: "user" + number(i), core.KeyEnabled: "true", core.KeyPlacement: placement,
		}
	case core.ChangeMove:
		c.After = map[string]string{core.KeyPlacement: placement}
	case core.ChangeAddGroup:
		c.After = map[string]string{core.KeyGroup: "new"}
	case core.ChangeRemoveGroup:
		c.Before = map[string]string{core.KeyGroup: "old"}
	case core.ChangeEnable:
		c.After = map[string]string{core.KeyEnabled: "true"}
	case core.ChangeDisable:
		c.After = map[string]string{core.KeyEnabled: "false"}
	}
	return plan.Step{Target: target, Change: c}
}

// add puts n changes in the plan, for students numbered from first.
func (in *Input) add(target config.Target, kind core.ChangeKind, first, n int, placement string) {
	for i := range n {
		in.Plan.Steps = append(in.Plan.Steps, step(target, kind, first+i, placement))
		if !slices.Contains(in.Students, number(first+i)) {
			in.Students = append(in.Students, number(first+i))
		}
	}
}

func check(t *testing.T, in Input) Checked {
	t.Helper()
	c, err := Check(in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPlanLimits(t *testing.T) {
	for _, tt := range []struct {
		kind          core.ChangeKind
		active, count int
		percent       float64
		trips         bool
	}{
		// 2 percent of 1,000 is 20.
		{core.ChangeDisable, 1000, 19, 2, false},
		{core.ChangeDisable, 1000, 20, 2, false},
		{core.ChangeDisable, 1000, 21, 2, true},
		// In a small district, the minimum of 10 counts instead.
		{core.ChangeDisable, 100, 9, 2, false},
		{core.ChangeDisable, 100, 10, 2, false},
		{core.ChangeDisable, 100, 11, 2, true},
		{core.ChangeDisable, 10, 10, 2, false},
		{core.ChangeDisable, 100, 10, 0, false},
		{core.ChangeDisable, 100, 11, 0, true},
		// Where the two meet: 2 percent of 500 is 10, and of 550 it is 11.
		{core.ChangeDisable, 500, 10, 2, false},
		{core.ChangeDisable, 500, 11, 2, true},
		{core.ChangeDisable, 550, 11, 2, false},
		{core.ChangeDisable, 550, 12, 2, true},
		{core.ChangeDisable, 1000, 250, 25, false},
		{core.ChangeDisable, 1000, 251, 25, true},

		// 10 percent of 1,000 is 100.
		{core.ChangeCreate, 1000, 99, 2, false},
		{core.ChangeCreate, 1000, 100, 2, false},
		{core.ChangeCreate, 1000, 101, 2, true},
		{core.ChangeCreate, 100, 24, 2, false},
		{core.ChangeCreate, 100, 25, 2, false},
		{core.ChangeCreate, 100, 26, 2, true},
		// No active accounts, so there is nothing to take a percentage of.
		{core.ChangeCreate, 0, 0, 2, false},
		{core.ChangeCreate, 0, 25, 2, false},
		{core.ChangeCreate, 0, 26, 2, true},

		// The same for accounts that are turned on.
		{core.ChangeEnable, 1000, 100, 2, false},
		{core.ChangeEnable, 1000, 101, 2, true},
		{core.ChangeEnable, 100, 25, 2, false},
		{core.ChangeEnable, 100, 26, 2, true},

		// And for accounts that are moved.
		{core.ChangeMove, 1000, 99, 2, false},
		{core.ChangeMove, 1000, 100, 2, false},
		{core.ChangeMove, 1000, 101, 2, true},
		{core.ChangeMove, 100, 25, 2, false},
		{core.ChangeMove, 100, 26, 2, true},
		{core.ChangeMove, 25, 25, 2, false},
	} {
		in := input(t, tt.active)
		in.MaxDisablePercent = tt.percent
		first := 0
		if tt.kind == core.ChangeCreate || tt.kind == core.ChangeEnable {
			first = 50_000
		}
		if tt.kind == core.ChangeEnable {
			existing := in.Existing[google]
			for i := range tt.count {
				existing.Accounts = append(existing.Accounts, core.Account{
					TargetID: "id-" + number(first+i), StudentNumber: number(first + i), Placement: "/Students/300", Version: "1",
				})
			}
			in.Existing[google] = existing
		}
		in.add(google, tt.kind, first, tt.count, "/Students/300")
		c := check(t, in)
		if c.NeedsApproval() != tt.trips || len(c.Trips()) > 1 {
			t.Errorf("%s %d of %d at %v%%: trips %v, want %v", tt.kind, tt.count, tt.active, tt.percent, c.Trips(), tt.trips)
		}
		if len(c.Steps()) != tt.count || len(c.Review()) != 0 {
			t.Errorf("%s %d: %d steps are left, and %v", tt.kind, tt.count, len(c.Steps()), c.Review())
		}
	}
}

func TestTripText(t *testing.T) {
	in := input(t, 100)
	in.add(google, core.ChangeDisable, 0, 11, "")
	in.add(google, core.ChangeCreate, 500, 26, "/Students/300")
	in.add(google, core.ChangeMove, 20, 26, "/Students/400")
	var got []string
	for _, trip := range check(t, in).Trips() {
		got = append(got, trip.String())
	}
	want := []string{
		"google: 11 accounts to disable, which is over the limit of 2% of 100 active accounts",
		"google: 26 accounts to create, which is over the limit of 10% of 100 active accounts",
		"google: 26 accounts to move, which is over the limit of 10% of 100 active accounts",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// The planner never disables an account that is off, but a check must not divide
// by zero if it is given such a plan.
func TestDisablesWithoutActiveAccounts(t *testing.T) {
	in := input(t, 11)
	for i := range in.Existing[google].Accounts {
		in.Existing[google].Accounts[i].Enabled = false
	}
	in.add(google, core.ChangeDisable, 0, 11, "")
	if trips := check(t, in).Trips(); len(trips) != 1 || trips[0].Active != 0 {
		t.Errorf("trips = %v, want one of 0 active accounts", trips)
	}
}

// A second target with no changes, or many accounts, doesn't hide a bad one.
func TestLimitsAreForEachTarget(t *testing.T) {
	in := input(t, 100)
	var others []core.Account
	for i := range 5000 {
		in.Students = append(in.Students, number(i+100))
		others = append(others, core.Account{TargetID: "id-" + number(i), StudentNumber: number(i), Enabled: true, Placement: "OU=Students"})
	}
	in.Existing[ad] = plan.Existing{Accounts: others}
	in.add(ad, core.ChangeDisable, 0, 11, "")
	if c := check(t, in); c.NeedsApproval() {
		t.Errorf("trips = %v", c.Trips())
	}
	in.add(google, core.ChangeDisable, 0, 11, "")
	if trips := check(t, in).Trips(); len(trips) != 1 || trips[0].Target != google || trips[0].Count != 11 || trips[0].Active != 100 {
		t.Errorf("trips = %v, want only google", trips)
	}
}

// One target over the limit on moves makes the whole plan wait.
func TestMovesAreCountedForEachTarget(t *testing.T) {
	in := input(t, 1000)
	var others []core.Account
	for i := range 100 {
		others = append(others, core.Account{TargetID: "id-" + number(i), StudentNumber: number(i), Enabled: true, Placement: "OU=Students"})
	}
	in.Existing[ad] = plan.Existing{Accounts: others}
	in.add(google, core.ChangeMove, 0, 26, "/Students/400")
	in.add(ad, core.ChangeMove, 0, 25, "OU=400,OU=Students")
	if c := check(t, in); c.NeedsApproval() {
		t.Errorf("trips = %v", c.Trips())
	}
	in.add(ad, core.ChangeMove, 25, 1, "OU=400,OU=Students")
	c := check(t, in)
	if trips := c.Trips(); len(trips) != 1 || trips[0].Target != ad || trips[0].Kind != core.ChangeMove || trips[0].Count != 26 {
		t.Errorf("trips = %v, want only the moves in AD", trips)
	}
	if !c.NeedsApproval() || len(c.Steps()) != 52 {
		t.Errorf("%d steps, needs approval: %v", len(c.Steps()), c.NeedsApproval())
	}
}

// The move to the holding OU belongs to a disable, which has its own limit.
func TestMovesOfDisabledAccounts(t *testing.T) {
	const holding = "/Students/Disabled"
	turnOff := func(in Input, n int) {
		for i := range n {
			in.Existing[google].Accounts[i].Enabled = false
		}
	}
	for _, tt := range []struct {
		name  string
		setUp func(in *Input)
		want  []core.ChangeKind
	}{
		{"disabled by the plan", func(in *Input) {
			in.MaxDisablePercent = 25 // so that this limit doesn't trip
			in.add(google, core.ChangeDisable, 0, 200, "")
			in.add(google, core.ChangeMove, 0, 200, holding)
		}, nil},
		{"disabled by the plan, next to moves at the limit", func(in *Input) {
			in.add(google, core.ChangeDisable, 0, 20, "")
			in.add(google, core.ChangeMove, 0, 120, holding)
		}, nil},
		{"disabled by the plan, next to moves over the limit", func(in *Input) {
			in.add(google, core.ChangeDisable, 0, 20, "")
			in.add(google, core.ChangeMove, 0, 121, holding)
		}, []core.ChangeKind{core.ChangeMove}},
		{"disabled before a run was cut off", func(in *Input) {
			turnOff(*in, 200)
			in.add(google, core.ChangeMove, 0, 200, holding)
		}, nil},
		{"turned on again", func(in *Input) {
			turnOff(*in, 101)
			in.add(google, core.ChangeMove, 0, 101, "/Students/400")
			in.add(google, core.ChangeEnable, 0, 101, "")
		}, []core.ChangeKind{core.ChangeEnable, core.ChangeMove}},
		{"disabled in another target", func(in *Input) {
			in.MaxDisablePercent = 25
			in.Existing[ad] = plan.Existing{Accounts: slices.Clone(in.Existing[google].Accounts)}
			for i := range in.Existing[ad].Accounts {
				in.Existing[ad].Accounts[i].Placement = "OU=Students"
			}
			in.add(ad, core.ChangeDisable, 0, 101, "")
			in.add(google, core.ChangeMove, 0, 101, "/Students/400")
		}, []core.ChangeKind{core.ChangeMove}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := input(t, 1000)
			tt.setUp(&in)
			c := check(t, in)
			var got []core.ChangeKind
			for _, trip := range c.Trips() {
				got = append(got, trip.Kind)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("trips = %v, want %v", c.Trips(), tt.want)
			}
			if len(c.Steps()) != len(in.Plan.Steps) {
				t.Errorf("%d of %d steps are left", len(c.Steps()), len(in.Plan.Steps))
			}
		})
	}
}

// Only moves are left out for a rollover, which always needs approval.
func TestRolloverMoves(t *testing.T) {
	in := input(t, 1000)
	in.Rollover = true
	in.add(google, core.ChangeMove, 0, 1000, "/Students/400")
	if c := check(t, in); c.NeedsApproval() || len(c.Steps()) != 1000 {
		t.Errorf("%d steps, trips = %v", len(c.Steps()), c.Trips())
	}
	in.add(google, core.ChangeDisable, 0, 21, "")
	if trips := check(t, in).Trips(); len(trips) != 1 || trips[0].Kind != core.ChangeDisable {
		t.Errorf("trips = %v, want only the disables", trips)
	}
	// It turns off no refusal.
	in.Plan.Steps = nil
	in.add(google, core.ChangeMove, 0, 1, "/Staff")
	if c := check(t, in); len(c.Steps()) != 0 || len(c.Review()) != 1 || c.Review()[0].Kind != ReviewOutsideManagedOUs {
		t.Errorf("steps %v, review %v", c.Steps(), c.Review())
	}
}

// Accounts that Enrollwright can't touch would raise the limit.
func TestOnlyStudentAccountsCountAsActive(t *testing.T) {
	in := input(t, 100)
	existing := in.Existing[google]
	for i := range 5000 {
		a := core.Account{TargetID: "staff-" + number(i), Enabled: true, Placement: "/Students", StudentNumber: number(0)}
		switch i % 5 {
		case 0:
			a.StudentNumber = ""
		case 1:
			a.StudentNumber = "unknown"
		case 2:
			a.Placement = "/Staff"
		case 3:
			a.Privileged = true
		case 4:
			a.ReadOnly = true
		}
		existing.Accounts = append(existing.Accounts, a)
	}
	in.Existing[google] = existing
	in.add(google, core.ChangeDisable, 1, 11, "")
	if trips := check(t, in).Trips(); len(trips) != 1 || trips[0].Active != 100 {
		t.Errorf("trips = %v, want one of 100 active accounts", trips)
	}
}

func TestRefusals(t *testing.T) {
	every := []core.ChangeKind{
		core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup,
		core.ChangeSetPassword, core.ChangeEnable, core.ChangeDisable,
	}
	for _, tt := range []struct {
		name string
		edit func(*core.Account)
		kind rules.ReviewKind
		why  string
	}{
		{"admin", func(a *core.Account) { a.Privileged = true }, plan.ReviewProtectedAccount, "admin role"},
		{"managed elsewhere", func(a *core.Account) { a.ReadOnly = true }, plan.ReviewProtectedAccount, "another system"},
		{"not linked", func(a *core.Account) { a.StudentNumber = "" }, ReviewNotLinked, "no student number"},
		{"linked to another student", func(a *core.Account) { a.StudentNumber = number(2) }, ReviewNotLinked, "another student number"},
		{"linked to nobody", func(a *core.Account) { a.StudentNumber = "x" }, ReviewNotLinked, "never imported"},
		{"gone", func(a *core.Account) { a.TargetID = "other" }, ReviewNotLinked, "no longer exists"},
		{"staff OU", func(a *core.Account) { a.Placement = "/Staff" }, ReviewOutsideManagedOUs, "outside"},
		{"OU with a longer name", func(a *core.Account) { a.Placement = "/Students2/300" }, ReviewOutsideManagedOUs, "outside"},
		{"same name further down", func(a *core.Account) { a.Placement = "/Staff/Students" }, ReviewOutsideManagedOUs, "outside"},
		{"top level", func(a *core.Account) { a.Placement = "/" }, ReviewOutsideManagedOUs, "outside"},
		{"no OU", func(a *core.Account) { a.Placement = "" }, ReviewOutsideManagedOUs, "outside"},
	} {
		for _, kind := range every {
			in := input(t, 2)
			in.Students = append(in.Students, number(2))
			tt.edit(&in.Existing[google].Accounts[0])
			in.add(google, kind, 0, 1, "/Students/200")
			in.add(google, kind, 1, 1, "/Students/200")
			c := check(t, in)
			if steps := c.Steps(); len(steps) != 1 || steps[0].Change.StudentNumber != number(1) {
				t.Errorf("%s, %s: the steps left are %+v", tt.name, kind, steps)
			}
			review := c.Review()
			if len(review) != 1 || review[0].Kind != tt.kind || review[0].StudentNumber != number(0) || !strings.Contains(review[0].Detail, tt.why) {
				t.Errorf("%s, %s: review = %+v, want %s: %s", tt.name, kind, review, tt.kind, tt.why)
			}
		}
	}
}

func TestManagedOUsIgnoreLetterCaseAndIncludeThemselves(t *testing.T) {
	in := input(t, 2)
	in.Existing[google].Accounts[0].Placement = "/STUDENTS"
	in.Existing[ad] = plan.Existing{Accounts: []core.Account{
		{TargetID: "id-" + number(0), StudentNumber: number(0), Placement: `ou=Grade 9,OU=A\, B,OU=students`},
		{TargetID: "id-" + number(1), StudentNumber: number(1), Placement: `OU=A\,OU=Students`}, // one OU, with a comma in its name
	}}
	in.add(google, core.ChangeUpdate, 0, 1, "")
	in.add(ad, core.ChangeUpdate, 0, 2, "")
	c := check(t, in)
	if len(c.Steps()) != 2 || len(c.Review()) != 1 || c.Review()[0].StudentNumber != number(1) {
		t.Errorf("steps %+v, review %+v", c.Steps(), c.Review())
	}
}

func TestNewAccounts(t *testing.T) {
	in := input(t, 0)
	in.add(google, core.ChangeCreateOU, 0, 1, "/Students")
	in.add(google, core.ChangeCreate, 0, 1, "/Students")
	in.add(google, core.ChangeCreate, 1, 1, "/Staff")
	in.add(google, core.ChangeCreate, 2, 1, "/Students")
	in.Students = []string{number(0), number(1), number(3)} // 2 was never imported
	for i := range 4 {
		s := step(google, core.ChangeAddGroup, i, "")
		s.Change.TargetID = "" // the account is new, except that 3 has no create
		in.Plan.Steps = append(in.Plan.Steps, s)
	}
	c := check(t, in)
	var left []string
	for _, s := range c.Steps() {
		left = append(left, string(s.Change.Kind)+" "+s.Change.StudentNumber)
	}
	if want := []string{"create_ou ", "create 00000", "add_group 00000"}; !slices.Equal(left, want) {
		t.Errorf("left = %q, want %q", left, want)
	}
	var kinds []rules.ReviewKind
	for _, item := range c.Review() {
		kinds = append(kinds, item.Kind)
	}
	if want := []rules.ReviewKind{ReviewOutsideManagedOUs, ReviewNotLinked, ReviewNotLinked}; !slices.Equal(kinds, want) {
		t.Errorf("review = %+v", c.Review())
	}
}

// If one change to an account is refused, the others are too, and so are new
// OUs that nobody else needs.
func TestRefusedMove(t *testing.T) {
	in := input(t, 3)
	in.add(google, core.ChangeCreateOU, 0, 1, "/Students/New")
	in.add(google, core.ChangeCreateOU, 0, 1, "/Students/New/A")
	in.add(google, core.ChangeCreateOU, 0, 1, "/Students/New/B")
	in.add(google, core.ChangeCreateOU, 0, 1, "/Alumni")
	in.add(google, core.ChangeUpdate, 0, 3, "")
	in.add(google, core.ChangeMove, 0, 1, "/Students/New/A")
	in.add(google, core.ChangeMove, 1, 1, "/Alumni")
	in.add(google, core.ChangeMove, 2, 1, "/students/new/b")
	in.Existing[google].Accounts[0].Privileged = true
	c := check(t, in)
	var left []string
	for _, s := range c.Steps() {
		left = append(left, fmt.Sprint(s.Change.Kind, " ", s.Change.StudentNumber, s.Change.After[core.KeyPlacement]))
	}
	if want := []string{"create_ou /Students/New", "create_ou /Students/New/B", "update 00002", "move 00002/students/new/b"}; !slices.Equal(left, want) {
		t.Errorf("left = %q\nwant   %q", left, want)
	}
	if len(c.Review()) != 3 {
		t.Errorf("review = %+v, want both students and /Alumni", c.Review())
	}
}

// The parent of a managed OU is not managed, so it can't be created.
func TestParentOfManagedOUIsMissing(t *testing.T) {
	in := input(t, 0)
	in.ManagedOUs = [][]string{{"District", "Students"}}
	in.add(google, core.ChangeCreateOU, 0, 1, "/District")
	in.add(google, core.ChangeCreateOU, 0, 1, "/District/Students")
	in.add(google, core.ChangeCreate, 0, 1, "/District/Students")
	c := check(t, in)
	if len(c.Steps()) != 0 || len(c.Review()) != 2 || !strings.Contains(c.Review()[0].Detail, `"/District"`) {
		t.Errorf("steps %+v, review %+v", c.Steps(), c.Review())
	}
}

// Refused changes are never made, so they don't count toward a limit.
func TestRefusedChangesDoNotCount(t *testing.T) {
	in := input(t, 11)
	in.Existing[google].Accounts[0].Privileged = true
	in.add(google, core.ChangeDisable, 0, 11, "")
	if c := check(t, in); c.NeedsApproval() || len(c.Steps()) != 10 {
		t.Errorf("trips %v with %d steps", c.Trips(), len(c.Steps()))
	}
}

// Whatever the settings are, the refusals stay. A new field in Input or Limits
// has to be looked at here.
func TestNoSettingTurnsOffARefusal(t *testing.T) {
	names := func(v any) []string {
		var list []string
		for i := range reflect.TypeOf(v).NumField() {
			list = append(list, reflect.TypeOf(v).Field(i).Name)
		}
		return list
	}
	if got := names(Input{}); !slices.Equal(got, []string{"Plan", "Existing", "Students", "Started", "Scanned", "Undecided", "Rollover", "ManagedOUs", "MaxDisablePercent"}) {
		t.Errorf("Input has %q: make sure that none of them can turn off a refusal, then update this test", got)
	}
	if got := names(config.Limits{}); !slices.Equal(got, []string{"MaxDisablePercent", "MaxImportDropPercent", "StopAfterFailures"}) {
		t.Errorf("Limits has %q: make sure that none of them can turn off a refusal, then update this test", got)
	}

	for _, percent := range []float64{0, 2, config.MaxLimitPercent} {
		in := input(t, 3)
		in.MaxDisablePercent = percent
		in.Existing[google].Accounts[0].Privileged = true
		in.Existing[google].Accounts[1].Placement = "/Staff"
		in.Existing[google].Accounts[2].StudentNumber = ""
		in.add(google, core.ChangeDisable, 0, 3, "")
		if c := check(t, in); len(c.Steps()) != 0 || len(c.Review()) != 3 {
			t.Errorf("at %v%%: steps %+v", percent, c.Steps())
		}
	}
	// The top level would make every account managed.
	for _, managed := range [][][]string{nil, {}, {{}}, {{""}}, {{"Students"}, {}}, {{" "}}} {
		in := input(t, 1)
		in.ManagedOUs = managed
		if _, err := Check(in); err == nil {
			t.Errorf("managed OUs %q were accepted", managed)
		}
	}
}

// An account that appeared after the plan was made must not get a twin.
func TestDuplicateAccounts(t *testing.T) {
	in := input(t, 3)
	existing := in.Existing[google]
	existing.Accounts = append(existing.Accounts, core.Account{TargetID: "twin", StudentNumber: number(1), Placement: "/Staff"})
	in.Existing[google] = existing
	in.add(google, core.ChangeCreate, 0, 1, "/Students")
	in.add(google, core.ChangeDisable, 1, 2, "")
	c := check(t, in)
	if len(c.Steps()) != 1 || c.Steps()[0].Change.StudentNumber != number(2) || len(c.Review()) != 2 ||
		c.Review()[0].Kind != plan.ReviewDuplicateAccounts || c.Review()[1].Kind != plan.ReviewDuplicateAccounts {
		t.Errorf("steps %+v, review %+v", c.Steps(), c.Review())
	}
}

// A create is repeated only if the account is exactly what it would make.
func TestCreateWhoseResultWasLost(t *testing.T) {
	for name, tt := range map[string]struct {
		edit func(*core.Account)
		kind rules.ReviewKind // empty if the create may be repeated
	}{
		"the same":       {func(*core.Account) {}, ""},
		"a later group":  {func(a *core.Account) { a.Groups = []string{"x"} }, ""},
		"another field":  {func(a *core.Account) { a.Fields["title"] = "x" }, ""},
		"username":       {func(a *core.Account) { a.Username = "x" }, plan.ReviewDuplicateAccounts},
		"email":          {func(a *core.Account) { a.Email = "x" }, plan.ReviewDuplicateAccounts},
		"status":         {func(a *core.Account) { a.Enabled = false }, plan.ReviewDuplicateAccounts},
		"OU":             {func(a *core.Account) { a.Placement = "/Students/200" }, plan.ReviewDuplicateAccounts},
		"field":          {func(a *core.Account) { a.Fields = nil }, plan.ReviewDuplicateAccounts},
		"an admin":       {func(a *core.Account) { a.Privileged = true }, plan.ReviewProtectedAccount},
		"managed by AD":  {func(a *core.Account) { a.ReadOnly = true }, plan.ReviewProtectedAccount},
		"student number": {func(a *core.Account) { a.StudentNumber = "" }, ""}, // unlinked, so the connector decides
	} {
		in := input(t, 1)
		in.add(google, core.ChangeCreate, 1, 1, "/Students/300")
		after := in.Plan.Steps[0].Change.After
		after[core.KeyEmail], after["field.first_name"] = "a@example.org", "Mei"
		after[core.KeyMustChangePassword] = "true" // which an account can't show
		in.Plan.Steps = append(in.Plan.Steps, step(google, core.ChangeAddGroup, 1, ""))
		in.Plan.Steps[1].Change.TargetID = ""
		a := core.Account{
			TargetID: "new", StudentNumber: number(1), Username: "user" + number(1), Email: "a@example.org", Enabled: true,
			Placement: "/students/300", Fields: map[string]string{"first_name": "Mei"},
		}
		tt.edit(&a)
		existing := in.Existing[google]
		existing.Accounts = append(existing.Accounts, a)
		in.Existing[google] = existing
		c := check(t, in)
		if tt.kind == "" {
			if len(c.Steps()) != 2 || len(c.Review()) != 0 {
				t.Errorf("%s: %d steps left, review %+v", name, len(c.Steps()), c.Review())
			}
		} else if len(c.Steps()) != 0 || len(c.Review()) != 1 || c.Review()[0].Kind != tt.kind {
			t.Errorf("%s: %d steps left, review %+v, want %s", name, len(c.Steps()), c.Review(), tt.kind)
		}
	}
}

// A create that was cut off halfway leaves an account that is still off. Only the
// plan that sent the create may finish it, and only if all else is the same.
func TestCreateThatWasCutOff(t *testing.T) {
	for name, tt := range map[string]struct {
		started map[config.Target][]string
		edit    func(*core.Account)
		want    bool
	}{
		"started by this plan": {map[config.Target][]string{google: {number(1)}}, func(*core.Account) {}, true},
		"not started":          {nil, func(*core.Account) {}, false},
		"another student":      {map[config.Target][]string{google: {number(2)}}, func(*core.Account) {}, false},
		"another target":       {map[config.Target][]string{config.TargetAD: {number(1)}}, func(*core.Account) {}, false},
		"another username":     {map[config.Target][]string{google: {number(1)}}, func(a *core.Account) { a.Username = "x" }, false},
		"another OU":           {map[config.Target][]string{google: {number(1)}}, func(a *core.Account) { a.Placement = "/Staff" }, false},
		"now an admin":         {map[config.Target][]string{google: {number(1)}}, func(a *core.Account) { a.Privileged = true }, false},
	} {
		in := input(t, 1)
		in.Started = tt.started
		in.add(google, core.ChangeCreate, 1, 1, "/Students/300")
		a := core.Account{TargetID: "new", StudentNumber: number(1), Username: "user" + number(1), Placement: "/Students/300"}
		tt.edit(&a)
		existing := in.Existing[google]
		existing.Accounts = append(existing.Accounts, a)
		in.Existing[google] = existing
		if c := check(t, in); (len(c.Steps()) == 1) != tt.want {
			t.Errorf("%s: %d steps left, review %+v", name, len(c.Steps()), c.Review())
		}
	}
}

var everyKind = []core.ChangeKind{
	core.ChangeCreateOU, core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup,
	core.ChangeRemoveGroup, core.ChangeSetPassword, core.ChangeEnable, core.ChangeDisable,
}

// checkEdited checks a plan of one change, after an edit.
func checkEdited(t *testing.T, kind core.ChangeKind, edit func(*core.Change)) error {
	t.Helper()
	in := input(t, 1)
	first := 0
	if kind == core.ChangeCreate {
		first = 1
	}
	in.add(google, kind, first, 1, "/Students/300")
	c := &in.Plan.Steps[0].Change
	if c.After == nil {
		c.After = map[string]string{}
	}
	edit(c)
	_, err := Check(in)
	return err
}

// Otherwise an update could turn accounts off without counting as a disable, or
// give an account to another student.
func TestValuesThatEachKindMaySet(t *testing.T) {
	own := map[core.ChangeKind][]string{
		core.ChangeCreateOU:    {core.KeyPlacement},
		core.ChangeCreate:      {core.KeyStudentNumber, core.KeyUsername, core.KeyEnabled, core.KeyPlacement, core.KeyEmail, core.KeyMustChangePassword, "field.first_name", "field.office"},
		core.ChangeUpdate:      {core.KeyEmail, "field.first_name", "field.office"},
		core.ChangeMove:        {core.KeyPlacement},
		core.ChangeAddGroup:    {core.KeyGroup},
		core.ChangeRemoveGroup: {},
		core.ChangeSetPassword: {core.KeyMustChangePassword},
		core.ChangeEnable:      {core.KeyEnabled},
		core.ChangeDisable:     {core.KeyEnabled},
	}
	good := map[string]string{core.KeyStudentNumber: number(1), core.KeyPlacement: "/Students/300", core.KeyMustChangePassword: "true"}
	for _, kind := range everyKind {
		for _, key := range []string{
			core.KeyStudentNumber, core.KeyUsername, core.KeyEmail, core.KeyEnabled, core.KeyPlacement, core.KeyGroup,
			core.KeyMustChangePassword, "field.first_name", "field.office", "field.is_admin", "field.", "first_name", "aliases", "privileged", "",
		} {
			err := checkEdited(t, kind, func(c *core.Change) {
				if c.After[key] == "" {
					c.After[key] = good[key]
				}
				if c.After[key] == "" {
					c.After[key] = "secret value"
				}
			})
			if want := slices.Contains(own[kind], key); (err == nil) != want {
				t.Errorf("%s that sets %q: %v, want it allowed: %v", kind, key, err, want)
			}
			if err != nil && strings.Contains(err.Error(), "secret value") {
				t.Errorf("%s: the error repeats the value: %v", kind, err)
			}
		}
	}
}

func TestValuesThatAreWrong(t *testing.T) {
	set := func(key, value string) func(*core.Change) {
		return func(c *core.Change) { c.After[key] = value }
	}
	for _, tt := range []struct {
		name string
		kind core.ChangeKind
		edit func(*core.Change)
		ok   bool
	}{
		{"create, off", core.ChangeCreate, set(core.KeyEnabled, "false"), true},
		{"create, no status", core.ChangeCreate, set(core.KeyEnabled, ""), false},
		{"create, odd status", core.ChangeCreate, set(core.KeyEnabled, "True"), false},
		{"create, no username", core.ChangeCreate, set(core.KeyUsername, ""), false},
		{"create, no OU", core.ChangeCreate, set(core.KeyPlacement, ""), false},
		{"create, no student number", core.ChangeCreate, func(c *core.Change) { delete(c.After, core.KeyStudentNumber) }, false},
		{"create for another student", core.ChangeCreate, set(core.KeyStudentNumber, number(0)), false},
		{"create of an account that exists", core.ChangeCreate, func(c *core.Change) { c.TargetID = "id-" + number(0) }, false},
		{"enable that disables", core.ChangeEnable, set(core.KeyEnabled, "false"), false},
		{"enable without a status", core.ChangeEnable, func(c *core.Change) { c.After = nil }, false},
		{"disable that enables", core.ChangeDisable, set(core.KeyEnabled, "true"), false},
		{"disable, odd status", core.ChangeDisable, set(core.KeyEnabled, "False"), false},
		{"move to nowhere", core.ChangeMove, set(core.KeyPlacement, ""), false},
		{"add to no group", core.ChangeAddGroup, set(core.KeyGroup, ""), false},
		{"remove from no group", core.ChangeRemoveGroup, func(c *core.Change) { c.Before = nil }, false},
		{"update that clears a field", core.ChangeUpdate, set("field.office", ""), true},
		{"password that need not be changed", core.ChangeSetPassword, set(core.KeyMustChangePassword, "false"), false},
		{"create, no answer about the password", core.ChangeCreate, set(core.KeyMustChangePassword, ""), false},
		{"OU for a student", core.ChangeCreateOU, func(c *core.Change) { c.StudentNumber = number(0) }, false},
		{"OU for an account", core.ChangeCreateOU, func(c *core.Change) { c.TargetID = "id-" + number(0) }, false},
	} {
		if err := checkEdited(t, tt.kind, tt.edit); (err == nil) != tt.ok {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestPasswordsOnlyWhereTheyBelong(t *testing.T) {
	const password = "correct-horse-42"
	for _, kind := range everyKind {
		err := checkEdited(t, kind, func(c *core.Change) { c.Password = core.NewSecret(password) })
		if want := kind == core.ChangeCreate || kind == core.ChangeSetPassword; (err == nil) != want {
			t.Errorf("%s with a password: %v, want it allowed: %v", kind, err, want)
		}
		if err != nil && strings.Contains(err.Error(), password) {
			t.Errorf("%s: the error has the password in it", kind)
		}
	}
}

func TestWrongInput(t *testing.T) {
	for name, edit := range map[string]func(*Input){
		"target without accounts": func(in *Input) { in.add(ad, core.ChangeUpdate, 0, 1, "") },
		"unknown kind":            func(in *Input) { in.add(google, "delete", 0, 1, "") },
		"account without an ID":   func(in *Input) { in.Existing[google].Accounts[0].TargetID = "" },
		"two accounts, one ID":    func(in *Input) { in.Existing[google].Accounts[0].TargetID = "id-" + number(1) },
	} {
		in := input(t, 2)
		edit(&in)
		if c, err := Check(in); err == nil || len(c.Steps()) != 0 {
			t.Errorf("%s: no error, and steps %v", name, c.Steps())
		}
	}
}

// The second check uses the directory as it is when the plan is applied.
func TestCheckAgainBeforeApplying(t *testing.T) {
	in := input(t, 1000)
	in.add(google, core.ChangeDisable, 0, 20, "")
	first := check(t, in)
	if first.NeedsApproval() || len(first.Steps()) != 20 {
		t.Fatalf("first check: %v", first.Trips())
	}

	in.Plan = plan.Plan{Steps: first.Steps(), Review: first.Review()}
	if again := check(t, in); !reflect.DeepEqual(again, first) {
		t.Error("a second check of the same directory gives something else")
	}
	in.Existing[google].Accounts[3].Privileged = true
	for i := 500; i < 1000; i++ {
		in.Existing[google].Accounts[i].Enabled = false
	}
	again := check(t, in)
	if len(again.Steps()) != 19 || len(again.Review()) != 1 {
		t.Errorf("%d steps, review %v; want the new admin left out", len(again.Steps()), again.Review())
	}
	if !again.NeedsApproval() {
		t.Error("19 of 499 active accounts need no approval")
	}
}

// Every kind of change that the planner makes gets through a check, with the
// values that the planner gives it.
func TestPlannedChangesAreAllowed(t *testing.T) {
	in := input(t, 4)
	accounts := in.Existing[google].Accounts[1:] // student 0 has no account yet
	accounts[0].Groups = []string{"old"}
	accounts[1].Enabled = false
	for i := range accounts {
		accounts[i].Username = "user" + accounts[i].StudentNumber
	}
	in.Existing[google] = plan.Existing{
		Accounts: accounts, OUs: []string{"/Students", "/Students/300"}, Capabilities: core.Capabilities{Changes: everyKind},
	}
	compare := plan.Input{
		Targets: []config.Target{google}, Existing: in.Existing, Students: in.Students, Groups: []string{"old"},
		Enable: map[config.Target][]string{google: {number(2)}}, SetPassword: map[config.Target][]string{google: {number(2)}},
	}
	for i := range 4 {
		compare.Desired = append(compare.Desired, core.DesiredAccount{
			Target: string(google), StudentNumber: number(i), Username: "user" + number(i), Email: number(i) + "@students.example.org",
			Fields:  map[string]string{core.FieldFirstName: "Alex", core.FieldOffice: "300"},
			Enabled: i != 3, Placement: "/Students/400", Groups: []string{"new"},
		})
	}
	var err error
	if in.Plan, err = plan.Make(compare); err != nil {
		t.Fatal(err)
	}
	for _, kind := range everyKind {
		if !slices.ContainsFunc(in.Plan.Steps, func(s plan.Step) bool { return s.Change.Kind == kind }) {
			t.Errorf("the plan has no %s, so the test shows nothing about it", kind)
		}
	}
	if c := check(t, in); !reflect.DeepEqual(c.Steps(), in.Plan.Steps) || len(c.Review()) != 0 {
		t.Errorf("steps %+v\nwant  %+v\nreview %+v", c.Steps(), in.Plan.Steps, c.Review())
	}
}

// If half the students were lost and nothing stopped the import, the plan still
// waits for a person.
func TestHalfTheStudentsMissing(t *testing.T) {
	for _, size := range []int{22, 100, 1000, 10_000} {
		in := input(t, size)
		existing := in.Existing[google]
		existing.Capabilities.Changes = []core.ChangeKind{core.ChangeDisable}
		in.Existing[google] = existing
		compare := plan.Input{Targets: []config.Target{google}, Existing: in.Existing, Students: in.Students}
		for i, a := range existing.Accounts {
			compare.Desired = append(compare.Desired, core.DesiredAccount{
				Target: string(google), StudentNumber: a.StudentNumber, Placement: a.Placement, Enabled: i%2 == 0,
			})
		}
		var err error
		if in.Plan, err = plan.Make(compare); err != nil {
			t.Fatal(err)
		}
		in.MaxDisablePercent = config.MaxLimitPercent
		if c := check(t, in); len(c.Steps()) != size/2 || !c.NeedsApproval() {
			t.Errorf("%d students: %d steps, trips %v", size, len(c.Steps()), c.Trips())
		}
	}
}
