// SPDX-License-Identifier: AGPL-3.0-or-later

package rehearse

import (
	"fmt"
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
	entra  = config.TargetEntra
)

var settings = &config.Settings{
	Targets:   []config.Target{config.TargetAD, entra, google},
	Fields:    map[string]string{core.FieldTitle: "x"},
	Placement: config.Placement{ManagedOUs: [][]string{{"Students"}}},
}

func account(id, number string, edit func(*core.Account)) core.Account {
	a := core.Account{
		TargetID: id, StudentNumber: number, Username: "u" + number, Email: "u" + number + "@example.org", Enabled: true,
		Placement: "/Students/9", Groups: []string{"nine"}, Fields: map[string]string{core.FieldTitle: "Grade 9", "note": "not ours"},
	}
	if edit != nil {
		edit(&a)
	}
	return a
}

func step(kind core.ChangeKind, id, number string, before, after map[string]string) plan.Step {
	return plan.Step{Target: google, Change: core.Change{Kind: kind, TargetID: id, StudentNumber: number, Before: before, After: after}}
}

type values = map[string]string

// compare returns each difference as "result change student account", and the same as
// "same change". Before and now are what Google held.
func compare(t *testing.T, before, now []core.Account, edit func(*Input)) []string {
	t.Helper()
	in := Input{
		Settings: settings, Targets: []config.Target{google}, Students: map[string]core.Student{},
		Now: map[config.Target]plan.Existing{google: {Accounts: now, OUs: []string{"/Students/9"}}}, Before: map[config.Target]plan.Snapshot{},
	}
	for i := 1; i < 5; i++ {
		in.Students[fmt.Sprint(i)] = core.Student{StudentNumber: fmt.Sprint(i), School: "300"}
	}
	snapshot, err := plan.TakeSnapshot(settings, google, before, []string{"1", "2", "3", "4"})
	if err != nil {
		t.Fatal(err)
	}
	in.Before[google] = snapshot
	if edit != nil {
		edit(&in)
	}
	found, err := Compare(in)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	counted := 0
	for key, counts := range found.Counts {
		for result, n := range counts {
			if result == Same {
				got = append(got, "same "+key.Change)
			} else {
				counted += n
			}
		}
	}
	if counted != len(found.Differences) {
		t.Errorf("%d differences are counted, but there are %d", counted, len(found.Differences))
	}
	for _, d := range found.Differences {
		got = append(got, strings.TrimSpace(fmt.Sprintf("%s %s %s %s", d.Result, d.Change, d.StudentNumber, d.TargetID)))
	}
	slices.Sort(got)
	return got
}

func TestCompareExistingAccount(t *testing.T) {
	move := step(core.ChangeMove, "a", "1", values{core.KeyPlacement: "/Students/9"}, values{core.KeyPlacement: "/Students/10"})
	update := step(core.ChangeUpdate, "a", "1",
		values{"email": "u1@example.org", "field.title": "Grade 9"}, values{"email": "new@example.org", "field.title": "Grade 10"})
	disable := step(core.ChangeDisable, "a", "1", values{core.KeyEnabled: "true"}, values{core.KeyEnabled: "false"})
	leave := step(core.ChangeRemoveGroup, "a", "1", values{core.KeyGroup: "nine"}, nil)
	join := step(core.ChangeAddGroup, "a", "1", nil, values{core.KeyGroup: "ten"})
	tests := []struct {
		name  string
		steps []plan.Step
		edit  func(*core.Account)
		want  []string
	}{
		{"nothing planned or done", nil, nil, nil},
		{"moved, with other letter case", []plan.Step{move}, func(a *core.Account) { a.Placement = "/students/10" }, []string{"same move"}},
		{"moved elsewhere", []plan.Step{move}, func(a *core.Account) { a.Placement = "/Students/11" }, []string{"differs move 1 a"}},
		{"not moved", []plan.Step{move}, nil, []string{"not_done move 1 a"}},
		{"moved without a plan", nil, func(a *core.Account) { a.Placement = "/Students/11" }, []string{"extra move 1 a"}},
		{"half an update", []plan.Step{update}, func(a *core.Account) { a.Email = "NEW@example.org" }, []string{"not_done update 1 a"}},
		{"another update", []plan.Step{update}, func(a *core.Account) { a.Fields[core.FieldTitle] = "Tenth" }, []string{"differs update 1 a"}},
		{"whole update", []plan.Step{update}, func(a *core.Account) { a.Email, a.Fields[core.FieldTitle] = "new@example.org", "Grade 10" }, []string{"same update"}},
		{"update without a plan", nil, func(a *core.Account) { a.Email, a.Fields[core.FieldTitle] = "", "" }, []string{"extra update 1 a"}},
		{"field of somebody else", nil, func(a *core.Account) { a.Fields["note"] = "changed" }, nil},
		{"disabled", []plan.Step{disable, leave}, func(a *core.Account) { a.Enabled, a.Groups = false, nil }, []string{"same disable", "same remove_group"}},
		{"groups", []plan.Step{leave, join}, func(a *core.Account) { a.Groups = []string{"nine", "TEN", "club"} },
			[]string{"extra add_group 1 a", "not_done remove_group 1 a", "same add_group"}},
		{"left a group without a plan", nil, func(a *core.Account) { a.Groups = nil }, []string{"extra remove_group 1 a"}},
		{"renamed", nil, func(a *core.Account) { a.Username = "other" }, []string{"extra username 1 a"}},
		{"number removed", nil, func(a *core.Account) { a.StudentNumber = "" }, []string{"extra link 1 a"}},
		{"another account", []plan.Step{move}, func(a *core.Account) { a.TargetID = "b" }, []string{"differs move 1 a", "extra create 1 b"}},
		{"another account without a plan", nil, func(a *core.Account) { a.TargetID = "b" }, []string{"extra create 1 b", "extra delete 1 a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compare(t, []core.Account{account("a", "1", nil)}, []core.Account{account("a", "1", tt.edit)}, func(in *Input) { in.Steps = tt.steps })
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCompareNewAccount(t *testing.T) {
	steps := []plan.Step{
		{Target: google, Change: core.Change{Kind: core.ChangeCreateOU, After: values{core.KeyPlacement: "/Students/10"}}},
		step(core.ChangeCreate, "", "1", nil, values{
			core.KeyStudentNumber: "1", core.KeyUsername: "u1", core.KeyEmail: "u1@example.org", core.KeyEnabled: "true",
			core.KeyPlacement: "/Students/9", core.KeyMustChangePassword: "true", "field.title": "Grade 9",
		}),
		step(core.ChangeAddGroup, "", "1", nil, values{core.KeyGroup: "nine"}),
	}
	match := func(id, number string, sign rules.Sign) rules.Match {
		return rules.Match{Pair: rules.Pair{Target: google, TargetID: id, StudentNumber: number}, Sign: sign}
	}
	noNumber := func(a *core.Account) { a.StudentNumber, a.Username, a.Email = "", "chosen", "chosen@example.org" }
	tests := []struct {
		name    string
		now     []core.Account
		matches []rules.Match
		want    []string
	}{
		{"as planned", []core.Account{account("a", "1", nil)}, nil, []string{"same add_group", "same create"}},
		{"none", nil, nil, []string{"not_done add_group 1", "not_done create 1"}},
		{"another username", []core.Account{account("a", "1", func(a *core.Account) { a.Username, a.Email = "chosen", "chosen@example.org" })}, nil,
			[]string{"differs username 1 a", "same add_group", "same create"}},
		{"only the name fits", []core.Account{account("a", "1", noNumber)}, []rules.Match{match("a", "1", rules.SignName)},
			[]string{"differs link 1 a", "differs username 1 a", "same add_group", "same create"}},
		{"the number is in another place", []core.Account{account("a", "1", noNumber)}, []rules.Match{match("a", "1", rules.SignNumber)},
			[]string{"differs link 1 a", "differs username 1 a", "same add_group", "same create"}},
		{"two accounts fit", []core.Account{account("a", "1", noNumber), account("b", "1", noNumber)},
			[]rules.Match{match("a", "1", rules.SignName), match("b", "1", rules.SignName)},
			[]string{"extra create  a", "extra create  b", "not_done add_group 1", "not_done create 1"}},
		{"two students fit", []core.Account{account("a", "1", noNumber)}, []rules.Match{match("a", "1", rules.SignName), match("a", "2", rules.SignName)},
			[]string{"extra create  a", "not_done add_group 1", "not_done create 1"}},
		{"two with the number", []core.Account{account("a", "1", nil), account("b", "1", nil)}, nil,
			[]string{"differs create 1", "not_done add_group 1"}},
		{"everything else is different", []core.Account{account("a", "1", func(a *core.Account) {
			a.Enabled, a.Placement, a.Groups, a.Email = false, "/Students/11", []string{"club"}, "x@example.org"
		})}, nil, []string{"differs enable 1 a", "differs move 1 a", "differs update 1 a", "extra add_group 1 a", "not_done add_group 1 a", "same create"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compare(t, nil, tt.now, func(in *Input) { in.Steps, in.Matches = steps, tt.matches })
			want := slices.Sorted(slices.Values(append(tt.want, "not_done create_ou")))
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestCompareOtherAccounts(t *testing.T) {
	staff := account("s", "", func(a *core.Account) { a.Placement = "/Staff" })
	got := compare(t, []core.Account{staff}, []core.Account{staff, account("t", "", func(a *core.Account) { a.Placement = "/Staff" })}, nil)
	if len(got) != 0 {
		t.Errorf("accounts of staff: got %q", got)
	}
	got = compare(t, []core.Account{staff}, []core.Account{account("s", "2", nil)}, nil)
	if want := []string{"extra move 2 s"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	// AD brings its changes to Entra, where they must not be reported again.
	synced := func(a *core.Account) { a.ReadOnly = true }
	inEntra := func(in *Input) {
		in.Targets = []config.Target{entra}
		snapshot, err := plan.TakeSnapshot(settings, entra, []core.Account{account("a", "1", synced)}, []string{"1"})
		if err != nil {
			t.Fatal(err)
		}
		in.Before = map[config.Target]plan.Snapshot{entra: snapshot}
		in.Now[entra] = plan.Existing{Accounts: []core.Account{account("b", "2", synced)}}
	}
	if got := compare(t, nil, nil, inEntra); len(got) != 0 {
		t.Errorf("synced accounts: got %q", got)
	}
}

func TestCompareSaysWhatItCannotSee(t *testing.T) {
	in := Input{
		Settings: settings, Targets: []config.Target{google}, Now: map[config.Target]plan.Existing{google: {Accounts: []core.Account{account("a", "1", nil)}}},
		Steps:    []plan.Step{step(core.ChangeSetPassword, "a", "1", nil, nil)},
		Students: map[string]core.Student{"1": {}},
	}
	found, err := Compare(in)
	if err != nil {
		t.Fatal(err)
	}
	if found.Passwords != 1 || !slices.Equal(found.NoExtra, []config.Target{google}) || len(found.Differences) != 0 {
		t.Errorf("got %+v", found)
	}
	in.Before = map[config.Target]plan.Snapshot{google: {}}
	in.Now[google].Accounts[0].Enabled = false
	in.Review = []rules.ReviewItem{{StudentNumber: "1", Kind: "rollover_retained"}, {StudentNumber: "1", Kind: plan.ReviewDuplicateAccounts}}
	in.Steps = nil
	if found, err = Compare(in); err != nil {
		t.Fatal(err)
	}
	if len(found.Differences) != 1 || !strings.Contains(found.Differences[0].Note, "duplicate_accounts") {
		t.Errorf("the note doesn't say why the plan left the student out: %+v", found.Differences)
	}
	delete(in.Now, google)
	if _, err := Compare(in); err == nil {
		t.Error("a target that was not read was compared")
	}
}
