// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func matchInput(students []core.Student, accounts ...core.Account) MatchInput {
	return MatchInput{
		Settings: &config.Settings{
			Targets:   []config.Target{config.TargetGoogle},
			Username:  config.Username{Templates: []string{firstTemplate, middleTemplate}},
			Email:     "{{ .Username }}@example.org",
			Placement: config.Placement{OU: "/Students", ManagedOUs: [][]string{{"Students"}}},
		},
		Students: students, Accounts: map[config.Target][]core.Account{config.TargetGoogle: accounts},
	}
}

func named(id, first, last string) core.Account {
	return core.Account{TargetID: id, Username: "u-" + id, Placement: "/Students/300", Fields: map[string]string{
		core.FieldFirstName: first, core.FieldLastName: last,
	}}
}

// found lists each match as "student=account sign", and " conflict" if it is one.
func found(t *testing.T, in MatchInput) []string {
	t.Helper()
	matches, err := MatchAccounts(in)
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for _, m := range matches {
		text := m.StudentNumber + "=" + m.TargetID + " " + string(m.Sign)
		if m.Problem != "" {
			text += " conflict"
		}
		list = append(list, text)
	}
	return list
}

func TestMatches(t *testing.T) {
	account := func(id, username, email string, change ...func(*core.Account)) core.Account {
		a := core.Account{TargetID: id, Username: username, Email: email, Placement: "/Students/300"}
		for _, f := range change {
			f(&a)
		}
		return a
	}
	alex, sam := student("1", "Alex", "Jo", "Smith"), student("2", "Sam", "", "Carter")
	for name, tt := range map[string]struct {
		students []core.Student
		accounts []core.Account
		edit     func(*MatchInput)
		want     []string
	}{
		"expected username": {[]core.Student{alex}, []core.Account{account("a", "30ASmith", "")}, nil, []string{"1=a username"}},
		"second template":   {[]core.Student{alex}, []core.Account{account("a", "30ajsmith", "")}, nil, []string{"1=a username"}},
		"expected email":    {[]core.Student{alex}, []core.Account{account("a", "x", "30asmith@Example.org")}, nil, []string{"1=a email"}},
		"another address": {[]core.Student{alex}, []core.Account{account("a", "x", "x@example.org", func(a *core.Account) {
			a.Aliases = []string{"30asmith@example.org"}
		})}, nil, []string{"1=a email"}},
		"address on another domain":      {[]core.Student{alex}, []core.Account{account("a", "x", "30asmith@old.example.org")}, nil, []string{"1=a username"}},
		"nobody":                         {[]core.Student{alex, sam}, []core.Account{account("a", "x", "x@example.org")}, nil, nil},
		"a numbered username is no sign": {[]core.Student{alex}, []core.Account{account("a", "30asmith2", "")}, nil, nil},

		"saved username": {[]core.Student{alex}, []core.Account{account("a", "old.name", "")},
			func(in *MatchInput) { in.Saved = []Username{{"1", "Old.Name", "Alex", "Smith"}} }, []string{"1=a username"}},
		"username that the student has in another target": {[]core.Student{alex}, []core.Account{account("a", "old.name", "")}, func(in *MatchInput) {
			in.Settings.Targets = append(in.Settings.Targets, config.TargetEntra)
			in.Accounts[config.TargetEntra] = []core.Account{{TargetID: "e", StudentNumber: "1", Username: "old.name", Placement: "/Students"}}
		}, []string{"1=a username"}},
		"email that the student has in another target": {[]core.Student{alex}, []core.Account{account("a", "x", "mail@example.org")}, func(in *MatchInput) {
			in.Settings.Targets = append(in.Settings.Targets, config.TargetEntra)
			in.Accounts[config.TargetEntra] = []core.Account{{TargetID: "e", StudentNumber: "1", Username: "z", Email: "MAIL@example.org", Placement: "/Students"}}
		}, []string{"1=a email"}},

		"student number": {[]core.Student{student("0012", "Alex", "", "Smith")}, []core.Account{account("a", "x", ""), account("b", "y", "")},
			func(in *MatchInput) {
				in.Numbers = map[config.Target]map[string]string{config.TargetGoogle: {"a": "0012", "b": "12"}}
			}, []string{"0012=a student_number"}},
		"student number in the username": {[]core.Student{student("0012", "Alex", "", "Smith")}, []core.Account{account("a", "0012", ""), account("b", "12", "")},
			func(in *MatchInput) {
				in.Settings.NumberFields = map[config.Target]config.NumberField{config.TargetGoogle: config.NumberInUsername}
			}, []string{"0012=a student_number"}},
		"a username of digits is no student number by itself": {[]core.Student{student("0012", "Alex", "", "Smith")}, []core.Account{account("a", "0012", "")}, nil, nil},

		"linked students need nothing": {[]core.Student{alex}, []core.Account{account("a", "30asmith", ""), account("b", "x", "", func(a *core.Account) { a.StudentNumber = "1" })}, nil, nil},
		"students who left":            {[]core.Student{{StudentNumber: "1", Status: core.StatusInactive, First: "Alex", Last: "Smith", GradYear: 2030}}, []core.Account{account("a", "30asmith", "")}, nil, []string{"1=a username"}},

		"two accounts for one student": {[]core.Student{alex}, []core.Account{account("a", "30asmith", ""), account("b", "x", "30ajsmith@example.org")}, nil,
			[]string{"1=a username conflict", "1=b email conflict"}},
		"one account for two students": {[]core.Student{alex, student("3", "Ann", "", "Smith")}, []core.Account{account("a", "30asmith", "")}, nil,
			[]string{"1=a username conflict", "3=a username conflict"}},
		"two signs disagree": {[]core.Student{alex, sam}, []core.Account{account("a", "30asmith", "30scarter@example.org")}, nil,
			[]string{"1=a username conflict", "2=a email conflict"}},
		"a number is surer than a username that could be anyone's": {[]core.Student{alex, sam}, []core.Account{account("a", "30asmith", "")},
			func(in *MatchInput) {
				in.Numbers = map[config.Target]map[string]string{config.TargetGoogle: {"a": "2"}}
			}, []string{"2=a student_number"}},

		"admin":          {[]core.Student{alex}, []core.Account{account("a", "30asmith", "", func(a *core.Account) { a.Privileged = true })}, nil, []string{"1=a username conflict"}},
		"synced":         {[]core.Student{alex}, []core.Account{account("a", "30asmith", "", func(a *core.Account) { a.ReadOnly = true })}, nil, []string{"1=a username conflict"}},
		"staff OU":       {[]core.Student{alex}, []core.Account{account("a", "30asmith", "", func(a *core.Account) { a.Placement = "/Staff" })}, nil, []string{"1=a username conflict"}},
		"unknown number": {[]core.Student{alex}, []core.Account{account("a", "30asmith", "", func(a *core.Account) { a.StudentNumber = "77" })}, nil, []string{"1=a username conflict"}},
		"username saved for someone else": {[]core.Student{alex, sam}, []core.Account{account("a", "30asmith", "")},
			func(in *MatchInput) { in.Saved = []Username{{"9", "30asmith", "Al", "Smith"}} }, []string{"1=a username conflict"}},

		"only the name": {[]core.Student{student("1", "José", "", "O'Brien-Núñez")}, []core.Account{named("a", "Jose", "OBrien Nunez")}, nil, []string{"1=a name conflict"}},
		"preferred name": {[]core.Student{{StudentNumber: "1", First: "Alexander", Preferred: "Alex", Last: "Smith", GradYear: 2030}},
			[]core.Account{named("a", "alex", "smith")}, nil, []string{"1=a name conflict"}},
		"display name": {[]core.Student{alex}, []core.Account{account("a", "x", "", func(a *core.Account) {
			a.Fields = map[string]string{core.FieldDisplayName: "Smith, Alex"}
		})}, nil, []string{"1=a name conflict"}},
		"other alphabets": {[]core.Student{student("1", "明", "", "李")}, []core.Account{named("a", "明", "李"), named("b", "红", "李")}, nil, []string{"1=a name conflict"}},
		"the same name in the staff OU": {[]core.Student{alex}, []core.Account{account("a", "x", "", func(a *core.Account) {
			a.Placement, a.Fields = "/Staff", map[string]string{core.FieldFirstName: "Alex", core.FieldLastName: "Smith"}
		})}, nil, nil},
		"a name is weaker than a username": {[]core.Student{alex, student("3", "Alex", "", "Smith")},
			[]core.Account{named("a", "Alex", "Smith"), account("b", "30ajsmith", "")}, nil, []string{"1=b username", "3=a name conflict"}},

		"rejected": {[]core.Student{alex}, []core.Account{account("a", "30asmith", ""), account("b", "30ajsmith", "")},
			func(in *MatchInput) {
				in.Rejected = map[Pair]bool{{config.TargetGoogle, "a", "1"}: true}
			}, []string{"1=b username"}},
	} {
		t.Run(name, func(t *testing.T) {
			in := matchInput(tt.students, tt.accounts...)
			if tt.edit != nil {
				tt.edit(&in)
			}
			if got := found(t, in); !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSyncedEntraAccountsAreLinkedInAD(t *testing.T) {
	in := matchInput([]core.Student{student("1", "Alex", "", "Smith")})
	synced := core.Account{TargetID: "e", Username: "30asmith", Placement: "/Students", ReadOnly: true}
	in.Settings.Targets = []config.Target{config.TargetEntra}
	in.Accounts = map[config.Target][]core.Account{config.TargetEntra: {synced}}
	if got := found(t, in); !slices.Equal(got, []string{"1=e username conflict"}) {
		t.Errorf("without AD: %q", got)
	}
	in.Settings.Targets = []config.Target{config.TargetAD, config.TargetEntra}
	in.Accounts[config.TargetAD] = []core.Account{{TargetID: "a", Username: "30asmith", Placement: "OU=300,OU=Students"}}
	if got := found(t, in); !slices.Equal(got, []string{"1=a username"}) {
		t.Errorf("with AD: %q", got)
	}
}

// Whatever the accounts look like, a proposal is always one account for one student,
// never goes by the name alone, and doesn't depend on the order of the input.
func TestProposalsAreNeverAmbiguous(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same each time
	pick := func(list ...string) string { return list[random.IntN(len(list))] }
	proposed := 0
	for round := range 3000 {
		var students []core.Student
		for i := range 1 + random.IntN(4) {
			students = append(students, student(fmt.Sprint(i), pick("Alex", "Ann", "Sam"), pick("", "Jo"), pick("Smith", "Lee")))
		}
		var accounts []core.Account
		for i := range 1 + random.IntN(4) {
			name := pick("30asmith", "30ajsmith", "30slee", "x", "30alee")
			accounts = append(accounts, core.Account{
				TargetID: fmt.Sprint(i), Username: name, Email: pick("30asmith", "30alee", "y") + "@example.org",
				StudentNumber: pick("", "", "", "0", "77"), Privileged: random.IntN(8) == 0,
				Placement: pick("/Students", "/Students", "/Staff"),
				Fields:    map[string]string{core.FieldFirstName: pick("Alex", "Sam"), core.FieldLastName: pick("Smith", "Lee")},
			})
		}
		in := matchInput(students, accounts...)
		matches, err := MatchAccounts(in)
		if err != nil {
			t.Fatal(err)
		}
		ofStudent, ofAccount := map[string]int{}, map[string]int{}
		for _, m := range matches {
			ofStudent[m.StudentNumber]++
			ofAccount[m.TargetID]++
		}
		for _, m := range matches {
			a := accounts[slices.IndexFunc(accounts, func(a core.Account) bool { return a.TargetID == m.TargetID })]
			if m.Problem != "" {
				continue
			}
			proposed++
			if ofStudent[m.StudentNumber] != 1 || ofAccount[m.TargetID] != 1 || m.Sign == SignName ||
				a.StudentNumber != "" || a.Privileged || !strings.HasPrefix(a.Placement, "/Students") {
				t.Fatalf("round %d: %+v is proposed\nstudents %+v\naccounts %+v\nall %+v", round, m, students, accounts, matches)
			}
		}
		slices.Reverse(in.Students)
		slices.Reverse(in.Accounts[config.TargetGoogle])
		if again, err := MatchAccounts(in); err != nil || !slices.Equal(again, matches) {
			t.Fatalf("round %d: %+v in another order, %+v before (%v)", round, again, matches, err)
		}
	}
	if proposed < 100 {
		t.Errorf("only %d proposals, so this test shows little", proposed)
	}
}
