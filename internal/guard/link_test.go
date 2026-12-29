// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

func TestLinks(t *testing.T) {
	account := func(edit func(*core.Account)) core.Account {
		a := core.Account{TargetID: "a", Username: "u", Placement: "/Students/300", Version: "7"}
		if edit != nil {
			edit(&a)
		}
		return a
	}
	for name, tt := range map[string]struct {
		accounts []core.Account
		student  string
		want     rules.ReviewKind // empty if it is allowed
	}{
		"allowed":         {[]core.Account{account(nil)}, "1", ""},
		"gone":            {nil, "1", ReviewNotLinked},
		"admin":           {[]core.Account{account(func(a *core.Account) { a.Privileged = true })}, "1", plan.ReviewProtectedAccount},
		"synced":          {[]core.Account{account(func(a *core.Account) { a.ReadOnly = true })}, "1", plan.ReviewProtectedAccount},
		"staff OU":        {[]core.Account{account(func(a *core.Account) { a.Placement = "/Staff" })}, "1", ReviewOutsideManagedOUs},
		"no OU":           {[]core.Account{account(func(a *core.Account) { a.Placement = "" })}, "1", ReviewOutsideManagedOUs},
		"similar OU":      {[]core.Account{account(func(a *core.Account) { a.Placement = "/Students2" })}, "1", ReviewOutsideManagedOUs},
		"someone else's":  {[]core.Account{account(func(a *core.Account) { a.StudentNumber = "2" })}, "1", ReviewNotLinked},
		"already theirs":  {[]core.Account{account(func(a *core.Account) { a.StudentNumber = "1" })}, "1", ReviewNotLinked},
		"unknown student": {[]core.Account{account(nil)}, "3", ReviewNotLinked},
		"second account":  {[]core.Account{account(nil), {TargetID: "b", StudentNumber: "1", Placement: "/Staff"}}, "1", plan.ReviewDuplicateAccounts},
	} {
		t.Run(name, func(t *testing.T) {
			links, err := NewLinks(LinkInput{
				Existing: map[config.Target]plan.Existing{google: {Accounts: tt.accounts}}, Students: []string{"1", "2"}, ManagedOUs: [][]string{{"Students"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			link := Link{ID: "x", Target: google, TargetID: "a", StudentNumber: tt.student, Reason: "test"}
			checked, err := links.Check(link)
			if tt.want != "" {
				if refusal, ok := errors.AsType[Refusal](err); !ok || refusal.Kind != tt.want || checked.Step().Change.Kind != "" {
					t.Errorf("got %+v, %v, want %s", checked, err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c := checked.Step().Change
			if c.Kind != core.ChangeUpdate || c.TargetID != "a" || c.StudentNumber != "1" || c.BaseVersion != "7" ||
				!maps.Equal(c.After, map[string]string{core.KeyStudentNumber: "1"}) || !maps.Equal(c.Before, map[string]string{core.KeyStudentNumber: ""}) {
				t.Errorf("the change is %+v", c)
			}
			if _, err := links.Check(link); err == nil {
				t.Error("the same account was linked twice")
			}
		})
	}
}

func TestOneLinkForEachStudent(t *testing.T) {
	links, err := NewLinks(LinkInput{Students: []string{"1"}, ManagedOUs: [][]string{{"Students"}}, Existing: map[config.Target]plan.Existing{
		google: {Accounts: []core.Account{{TargetID: "a", Placement: "/Students"}, {TargetID: "b", Placement: "/Students"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := links.Check(Link{"1", google, "a", "1", "test"}); err != nil {
		t.Error(err)
	}
	if _, err := links.Check(Link{"2", google, "b", "1", "test"}); err == nil {
		t.Error("one student got two accounts")
	}
}

// A plan never links accounts, whatever it says.
func TestPlansCanNotLink(t *testing.T) {
	in := input(t, 1)
	in.Plan.Steps = []plan.Step{{Target: google, Change: core.Change{
		Kind: core.ChangeUpdate, TargetID: "id-" + number(0), StudentNumber: number(0), After: map[string]string{core.KeyStudentNumber: number(0)},
	}}}
	if _, err := Check(in); err == nil {
		t.Error("a plan could set a student number")
	}
}

func TestNewAccountsWaitForAScan(t *testing.T) {
	const entra = config.TargetEntra
	newInput := func() Input {
		in := input(t, 1)
		in.Existing[entra] = plan.Existing{}
		for _, target := range []config.Target{google, entra} {
			for n := 5; n <= 7; n++ {
				in.add(target, core.ChangeCreate, n, 1, "/Students/300")
				in.add(target, core.ChangeAddGroup, n, 1, "")
			}
		}
		for i := range in.Plan.Steps {
			in.Plan.Steps[i].Change.TargetID = "" // they are new
		}
		in.add(google, core.ChangeDisable, 0, 1, "")
		return in
	}
	count := func(c Checked, target config.Target, kind core.ChangeKind) (n int) {
		for _, s := range c.Steps() {
			if s.Target == target && s.Change.Kind == kind {
				n++
			}
		}
		return n
	}

	c := check(t, newInput()) // only Google was scanned
	if count(c, google, core.ChangeCreate) != 3 || count(c, entra, core.ChangeCreate)+count(c, entra, core.ChangeAddGroup) != 0 || count(c, google, core.ChangeDisable) != 1 {
		t.Errorf("steps %+v", c.Steps())
	}
	if r := c.Review(); len(r) != 1 || r[0].Kind != ReviewScanNeeded || r[0].StudentNumber != "" || !strings.HasPrefix(r[0].Detail, "new accounts in entra are refused (3 ") {
		t.Errorf("review %+v", r)
	}

	in := newInput()
	in.Scanned = nil
	if c := check(t, in); count(c, google, core.ChangeCreate) != 0 || count(c, google, core.ChangeDisable) != 1 {
		t.Errorf("without any scan: %+v", c.Steps())
	}

	in = newInput()
	in.Scanned[entra] = true
	in.Undecided = map[string]string{number(6): "it may be theirs"}
	c = check(t, in)
	if count(c, google, core.ChangeCreate) != 2 || count(c, entra, core.ChangeCreate) != 2 {
		t.Errorf("an undecided student gets no account anywhere: %+v", c.Steps())
	}
	if r := c.Review(); len(r) != 2 || r[0].Kind != rules.ReviewAccountMayExist || r[0].StudentNumber != number(6) {
		t.Errorf("review %+v", r)
	}
}
