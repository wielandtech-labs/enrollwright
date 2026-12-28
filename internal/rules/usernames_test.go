// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"encoding/csv"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	firstTemplate  = "{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}"
	middleTemplate = "{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}"
	numberTemplate = "s{{ .StudentNumber }}"
)

func student(number, first, middle, last string) core.Student {
	return core.Student{
		StudentNumber: number, Status: core.StatusActive,
		First: first, Middle: middle, Last: last, GradYear: 2030,
	}
}

// input describes a district with the example templates and empty directories.
func input(students ...core.Student) UsernameInput {
	return UsernameInput{
		Settings: config.Username{
			Templates:    []string{firstTemplate, middleTemplate},
			OnCollision:  config.CollisionAppendNumber,
			OnNameChange: config.NameChangeKeep,
		},
		Targets:  []config.Target{config.TargetAD, config.TargetGoogle},
		Students: students,
		Accounts: map[config.Target][]core.Account{config.TargetAD: nil, config.TargetGoogle: nil},
	}
}

func mustAssign(t *testing.T, in UsernameInput) ([]AssignedUsername, []ReviewItem) {
	t.Helper()
	assigned, review, err := AssignUsernames(in)
	if err != nil {
		t.Fatal(err)
	}
	return assigned, review
}

// save does what saving a plan will do.
func save(in *UsernameInput, assigned []AssignedUsername) {
	for _, a := range assigned {
		if a.Unsaved {
			in.Saved = append(in.Saved, a.Username)
		}
	}
}

// check compares usernames, given as "number=username", and the kinds of
// review items, given as "number:kind".
func check(t *testing.T, in UsernameInput, usernames, reviews []string) {
	t.Helper()
	assigned, review := mustAssign(t, in)
	var gotNames, gotReviews []string
	for _, a := range assigned {
		gotNames = append(gotNames, a.StudentNumber+"="+a.Username.Username)
	}
	for _, r := range review {
		gotReviews = append(gotReviews, r.StudentNumber+":"+string(r.Kind))
	}
	if !slices.Equal(gotNames, usernames) {
		t.Errorf("usernames = %q, want %q", gotNames, usernames)
	}
	if !slices.Equal(gotReviews, reviews) {
		t.Errorf("reviews = %q, want %q (%+v)", gotReviews, reviews, review)
	}
}

func Test500StudentsWithOneName(t *testing.T) {
	var students []core.Student
	for i := range 500 {
		students = append(students, student(fmt.Sprintf("%06d", i+1), "Alex", "", "Smith"))
	}
	for _, template := range []string{firstTemplate, "{{ .First | slug }}.{{ .Last | slug }}.of.somewhere"} {
		in := input(students...)
		in.Settings.Templates = []string{template}
		assigned, review := mustAssign(t, in)
		if len(assigned) != 500 || len(review) != 0 {
			t.Fatalf("%d usernames and %d review items, want 500 and 0", len(assigned), len(review))
		}
		seen := map[string]bool{}
		for _, a := range assigned {
			name := a.Username.Username
			if key := core.FoldCase(name); seen[key] {
				t.Errorf("%q was given out twice", name)
			} else {
				seen[key] = true
			}
			if err := checkUsername(name); err != nil || len(name) > MaxUsername {
				t.Errorf("%q is not valid: %v", name, err)
			}
		}
	}
}

func TestDepartedStudentsUsernameIsNotReused(t *testing.T) {
	in := input(student("2", "Alex", "", "Smith"))
	// Student 1 is in neither the export nor any directory.
	in.Saved = []Username{{"1", "30ASmith", "Alex", "Smith"}}
	check(t, in, []string{"2=30asmith2"}, nil)
}

func TestTemplateChangeKeepsUsernames(t *testing.T) {
	in := input(student("1", "Alex", "James", "Smith"), student("2", "Alex", "Jo", "Smith"))
	assigned, _ := mustAssign(t, in)
	save(&in, assigned)
	in.Settings.Templates = []string{numberTemplate}
	in.Students = append(in.Students, student("3", "Mei", "", "Li"))
	in.Students[0].GradYear = 2031 // nor does a change of class
	check(t, in, []string{"1=30asmith", "2=30ajsmith", "3=s3"}, nil)
	if again, _ := mustAssign(t, in); again[0].Unsaved || again[1].Unsaved || !again[2].Unsaved {
		t.Errorf("only student 3 should be unsaved: %+v", again)
	}
}

func TestSameInputGivesSameUsernames(t *testing.T) {
	in := input()
	for i := range 40 {
		in.Students = append(in.Students, student(fmt.Sprint(i), "Alex", []string{"", "Jo"}[i%2], []string{"Smith", "李"}[i%5/4]))
	}
	in.Accounts[config.TargetGoogle] = []core.Account{{Username: "30asmith"}, {Username: "30asmith3"}}
	assigned, review := mustAssign(t, in)
	slices.Reverse(in.Students) // the order of the export doesn't matter
	before := slices.Clone(in.Students)
	againAssigned, againReview := mustAssign(t, in)
	if !reflect.DeepEqual(assigned, againAssigned) || !reflect.DeepEqual(review, againReview) {
		t.Error("a second run gave a different result")
	}
	if !reflect.DeepEqual(before, in.Students) {
		t.Error("the input was changed")
	}
	// Once saved, a third run has nothing new to save.
	save(&in, assigned)
	third, _ := mustAssign(t, in)
	if slices.ContainsFunc(third, func(a AssignedUsername) bool { return a.Unsaved }) || len(third) != len(assigned) {
		t.Error("saved usernames were not kept")
	}
}

func TestNameWithoutUsableLetters(t *testing.T) {
	in := input(student("1", "明", "", "李"), student("2", "Mei", "", "李"), student("3", "Mei", "", "Li"))
	check(t, in, []string{"3=30mli"}, []string{"1:no_username", "2:no_username"})
	_, review := mustAssign(t, in)
	if want := "template 1: .First has no letter from a to z"; !strings.Contains(review[0].Detail, want) {
		t.Errorf("detail = %q, want it to contain %q", review[0].Detail, want)
	}
	for _, r := range review {
		if strings.ContainsAny(r.Detail, "明李") || strings.Contains(r.Detail, "Mei") {
			t.Errorf("the detail contains a name: %q", r.Detail)
		}
	}
	in.Settings.Templates = append(in.Settings.Templates, numberTemplate)
	check(t, in, []string{"1=s1", "2=s2", "3=30mli"}, nil)
}

func TestNamesTakenInAnyTarget(t *testing.T) {
	for name, account := range map[string]core.Account{
		"username":       {Username: "30ASMITH", Privileged: true},
		"alias":          {Username: "x", Aliases: []string{"30asmith"}, Privileged: true},
		"alias address":  {Username: "x", Aliases: []string{"30ASmith@staff.example.org"}, Privileged: true},
		"email":          {Username: "x", Email: "30asmith@example.org", Privileged: true},
		"Entra sign-in":  {Username: "30asmith@example.org", Privileged: true},
		"linked account": {Username: "30asmith", StudentNumber: "99"},
	} {
		for _, target := range []config.Target{config.TargetAD, config.TargetGoogle} {
			t.Run(name+" in "+string(target), func(t *testing.T) {
				in := input(student("1", "Alex", "", "Smith"))
				in.Accounts[target] = []core.Account{account}
				check(t, in, []string{"1=30asmith2"}, nil)
			})
		}
	}
}

func TestUnlinkedAccountMayBeTheStudents(t *testing.T) {
	in := input(student("1", "Alex", "Jo", "Smith"))
	in.Accounts[config.TargetGoogle] = []core.Account{{Username: "30asmith"}}
	check(t, in, []string{"1=30ajsmith"}, []string{"1:account_may_exist"})
	// Their account can also have the second choice.
	in.Accounts[config.TargetAD] = []core.Account{{Username: "30ajsmith"}}
	in.Saved = []Username{{"99", "30asmith", "Alex", "Smith"}}
	check(t, in, []string{"1=30asmith2"}, []string{"1:account_may_exist"})
}

func TestStudentsWhoHaveAUsername(t *testing.T) {
	saved := func(number, name string) Username { return Username{number, name, "Alex", "Smith"} }
	linked := func(number, name string) core.Account { return core.Account{StudentNumber: number, Username: name} }
	tests := []struct {
		name       string
		saved      []Username
		ad, google []core.Account
		usernames  []string
		reviews    []string
	}{
		{"linked account not saved yet", nil, nil, []core.Account{linked("1", "Alex.The.Very.Long.Smith")}, []string{"1=Alex.The.Very.Long.Smith"}, nil},
		{"saved and linked", []Username{saved("1", "old")}, []core.Account{linked("1", "OLD")}, nil, []string{"1=old"}, nil},
		{"linked in one target, unlinked in the other", nil, []core.Account{linked("", "old")}, []core.Account{linked("1", "old")}, []string{"1=old"}, []string{"1:username_in_use"}},
		{"accounts disagree", []Username{saved("1", "a")}, []core.Account{linked("1", "a")}, []core.Account{linked("1", "b")}, nil, []string{"1:usernames_disagree"}},
		{"account was renamed", []Username{saved("1", "a")}, []core.Account{linked("1", "b")}, nil, nil, []string{"1:usernames_disagree"}},
		{"account picks between saved names", []Username{saved("1", "a"), saved("1", "b")}, []core.Account{linked("1", "b")}, nil, []string{"1=b"}, nil},
		{"nothing picks between saved names", []Username{saved("1", "a"), saved("1", "b")}, nil, nil, nil, []string{"1:usernames_disagree"}},
		{"linked name saved for someone else", []Username{saved("9", "a")}, []core.Account{linked("1", "a")}, nil, nil, []string{"1:username_in_use"}},
		{"two students linked to one name", nil, []core.Account{linked("1", "a")}, []core.Account{linked("9", "a")}, nil, []string{"1:username_in_use"}},
		{"saved name on someone else's account", []Username{saved("1", "a")}, nil, []core.Account{linked("9", "a")}, []string{"1=a"}, []string{"1:username_in_use"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := input(student("1", "Alex", "", "Smith"))
			in.Saved = tt.saved
			in.Accounts[config.TargetAD], in.Accounts[config.TargetGoogle] = tt.ad, tt.google
			check(t, in, tt.usernames, tt.reviews)
		})
	}
}

func TestNameChange(t *testing.T) {
	tests := []struct {
		saved       Username
		first, last string
		flagged     bool
	}{
		{Username{"1", "a", "Alex", "Smith"}, "Alex", "Jones", true},
		{Username{"1", "a", "Alex", "Smith"}, "Sasha", "Smith", true},
		{Username{"1", "a", "Alex", "Smith"}, "ALEX", "Smith ", false},
		{Username{"1", "a", "José", "O'Brien"}, "Jose", "OBrien", false},
		{Username{"1", "a", "明", "李"}, "明", "王", true},
		{Username{"1", "a", "", ""}, "Alex", "Smith", false}, // the old name is not known
	}
	for _, tt := range tests {
		in := input(student("1", tt.first, "New", tt.last))
		in.Saved = []Username{tt.saved}
		check(t, in, []string{"1=a"}, nil) // keep

		in.Settings.OnNameChange = config.NameChangeFlag
		var want []string
		if tt.flagged {
			want = []string{"1:name_changed"}
		}
		check(t, in, []string{"1=a"}, want)
	}
}

func TestTemplateResultsThatDoNotFit(t *testing.T) {
	tests := []struct {
		template, first, last string
		want                  string // empty if refused
	}{
		{"{{ .First }}.{{ .Last }}", "Alex", "Smith", "Alex.Smith"},
		{"{{ .First }}.{{ .Last }}", "Alex", "O'Brien", ""},
		{"{{ .First }}.{{ .Last }}", "José", "Smith", ""},
		{"{{ .First }}.{{ .Last }}", "Mary Ann", "Smith", ""},
		{".{{ .Last | slug }}", "Alex", "Smith", ""},
		{"{{ .Last | slug }}.", "Alex", "Smith", ""},
		{"{{ .First | slug }}..{{ .Last | slug }}", "Alex", "Smith", ""},
		{"{{ .Middle | slug }}", "Alex", "Smith", ""},
		{"{{ .Last | slug }}.{{ .First | slug }}", "Alex", "Abcdefghijklmnopqrs", "abcdefghijklmnopqrs"},
		{"{{ .Last | slug }}", "Alex", "Abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrst"},
	}
	for _, tt := range tests {
		in := input(student("1", tt.first, "", tt.last))
		in.Settings.Templates = []string{tt.template}
		if tt.want == "" {
			check(t, in, nil, []string{"1:no_username"})
		} else {
			check(t, in, []string{"1=" + tt.want}, nil)
		}
	}

	noYear := student("1", "Alex", "", "Smith")
	noYear.GradYear = 0
	check(t, input(noYear), nil, []string{"1:no_username"})
}

func TestExtraFieldInAUsername(t *testing.T) {
	alex := student("1", "Alex", "", "Smith")
	alex.Extra = map[string]string{"badge": "B7"}
	in := input(alex)
	in.Settings.Templates = []string{"{{ .Extra.badge | slug }}"}
	in.Extra = []string{"badge"}
	assigned, review := mustAssign(t, in)
	if len(assigned) != 1 || assigned[0].Username.Username != "b7" || len(review) != 0 {
		t.Errorf("got %+v and %+v, want b7", assigned, review)
	}
}

func TestBadInput(t *testing.T) {
	alex := student("1", "Alex", "", "Smith")
	tests := map[string]func(*UsernameInput){
		"are missing":         func(in *UsernameInput) { delete(in.Accounts, config.TargetGoogle) },
		"no targets":          func(in *UsernameInput) { in.Targets = nil },
		"no username":         func(in *UsernameInput) { in.Settings.Templates = nil },
		"username template 1": func(in *UsernameInput) { in.Settings.Templates = []string{"{{ .Nope }}"} },
		"appears twice":       func(in *UsernameInput) { in.Students = append(in.Students, alex) },
		"no student number":   func(in *UsernameInput) { in.Students = append(in.Students, core.Student{}) },
		"incomplete":          func(in *UsernameInput) { in.Saved = []Username{{StudentNumber: "1"}} },
		"same saved username": func(in *UsernameInput) {
			in.Saved = []Username{{StudentNumber: "1", Username: "a"}, {StudentNumber: "2", Username: "A"}}
		},
	}
	for want, change := range tests {
		in := input(alex)
		change(&in)
		assigned, _, err := AssignUsernames(in)
		if err == nil || !strings.Contains(err.Error(), want) || assigned != nil {
			t.Errorf("got %v and error %v, want an error with %q", assigned, err, want)
		}
	}
}

// The usernames in testdata/README.md.
func TestSampleDistrict(t *testing.T) {
	in := input()
	names := map[string]string{}
	for _, export := range []struct {
		file string
		year int
	}{{"01-spring", 2027}, {"02-transfers", 2027}, {"03-after-rollover", 2028}} {
		in.Students = readSample(t, export.file, export.year)
		assigned, review := mustAssign(t, in)
		if len(review) != 0 {
			t.Errorf("%s: review items %+v", export.file, review)
		}
		save(&in, assigned)
		for _, a := range assigned {
			names[a.StudentNumber] = a.Username.Username
		}
	}
	for number, want := range map[string]string{
		"001001": "30asmith", "001002": "30ajsmith", "001013": "30asmith2", "001003": "31jobriennune",
	} {
		if names[number] != want {
			t.Errorf("student %s has username %q, want %q", number, names[number], want)
		}
	}
}

// readSample returns the active students in one of the sample exports.
func readSample(t *testing.T, name string, schoolYearEnd int) []core.Student {
	t.Helper()
	file, err := os.Open("../../testdata/powerschool/" + name + ".csv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var students []core.Student
	for _, row := range rows[1:] {
		if row[1] != "0" {
			continue
		}
		text := row[5]
		if text == "0" {
			text = "K" // PowerSchool's number for kindergarten
		}
		grade, err := core.ParseGrade(text)
		if err != nil {
			t.Fatal(err)
		}
		year, err := core.GradYear(grade, schoolYearEnd)
		if err != nil {
			t.Fatal(err)
		}
		s := student(row[0], row[2], row[3], row[4])
		s.Grade, s.School, s.GradYear = grade, row[6], year
		students = append(students, s)
	}
	return students
}
