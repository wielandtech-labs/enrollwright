// SPDX-License-Identifier: AGPL-3.0-or-later

package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

const districtSettings = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [active_directory, google]
google: {customer_id: C0test, group_domain: students.example.org}
username:
  templates:
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}'
    - 's{{ .StudentNumber }}'
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}, North/Grade {{ .Grade }}', managed_ous: [/Students]}
groups:
  - name: 'students-{{ .School }}'
  - name: 'grade-{{ .Grade }}'
fields: {department: '{{ .School }}'}
`

// withOUs adds OUs to a flat file, with the rules that the connector suite
// sets: no OU without its parent, and no account in an OU that doesn't exist.
type withOUs struct {
	*file.Directory
	target config.Target
	ous    []string
}

func (d *withOUs) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: append(d.Directory.Capabilities().Changes, core.ChangeCreateOU)}
}

func (d *withOUs) ListOUs(context.Context) ([]string, error) { return slices.Clone(d.ous), nil }

func (d *withOUs) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	placement := c.After[core.KeyPlacement]
	if c.Kind != core.ChangeCreateOU {
		if placement != "" && !slices.Contains(d.ous, placement) {
			return core.Result{}, fmt.Errorf("there is no OU %q", placement)
		}
		return d.Directory.Apply(ctx, c)
	}
	parent := ""
	parts := rules.SplitPlacement(d.target, placement)
	for _, part := range parts[:len(parts)-1] {
		parent = rules.JoinPlacement(d.target, parent, part)
	}
	if parent != "" && !slices.Contains(d.ous, parent) {
		return core.Result{}, fmt.Errorf("there is no parent for OU %q", placement)
	}
	if slices.Contains(d.ous, placement) {
		return core.Result{}, fmt.Errorf("OU %q was planned although it exists", placement)
	}
	d.ous = append(d.ous, placement)
	return core.Result{}, nil
}

// simulation runs a district against directories, the way a real run would.
type simulation struct {
	settings *config.Settings
	dirs     map[config.Target]core.Connector
	saved    []rules.Username
	groups   []string        // every name the settings ever gave
	disabled map[string]bool // by Enrollwright, by target and student number
	chess    map[string]bool // accounts that a technician put in that group
}

func accountKey(target config.Target, number string) string { return string(target) + " " + number }

func newSimulation(t *testing.T) *simulation {
	t.Helper()
	settings, err := config.Parse("test.yaml", []byte(districtSettings))
	if err != nil {
		t.Fatal(err)
	}
	s := &simulation{settings: settings, dirs: map[config.Target]core.Connector{}, disabled: map[string]bool{}, chess: map[string]bool{}}
	for _, target := range settings.Targets {
		path := filepath.Join(t.TempDir(), "accounts.csv")
		const header = "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash\n" +
			"staff-1,,itadmin,itadmin@example.org,true,/Staff,,true,\n"
		if err := os.WriteFile(path, []byte(header), 0o600); err != nil {
			t.Fatal(err)
		}
		dir, err := file.Open(string(target), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dir.Close() })
		s.dirs[target] = dir
	}
	// Google is a plain file. AD can create OUs.
	ad := s.dirs[config.TargetAD].(*file.Directory)
	s.dirs[config.TargetAD] = &withOUs{Directory: ad, target: config.TargetAD, ous: []string{"OU=Students"}}
	return s
}

func (s *simulation) input(t *testing.T, students []core.Student, day time.Time) (Input, []rules.AssignedUsername) {
	t.Helper()
	in := Input{Targets: s.settings.Targets, Existing: map[config.Target]Existing{}, Enable: map[config.Target][]string{}}
	accounts := rules.AccountInput{
		Settings: s.settings, Today: day, SchoolYearEnd: 2027,
		SavedUsernames: s.saved, Accounts: map[config.Target][]core.Account{},
	}
	for target, dir := range s.dirs {
		list, err := dir.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		existing := Existing{Accounts: list, Capabilities: dir.Capabilities()}
		if lister, ok := dir.(core.OULister); ok {
			if existing.OUs, err = lister.ListOUs(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		in.Existing[target], accounts.Accounts[target] = existing, list
	}
	for _, student := range students {
		in.Students = append(in.Students, student.StudentNumber)
		switch student.Status {
		case core.StatusActive:
			accounts.Enable = append(accounts.Enable, student)
			for _, target := range in.Targets {
				if s.disabled[accountKey(target, student.StudentNumber)] {
					in.Enable[target] = append(in.Enable[target], student.StudentNumber)
				}
			}
		case core.StatusInactive:
			accounts.Disable = append(accounts.Disable, student.StudentNumber)
		}
	}
	names, err := rules.GroupNames(s.settings, students, s.saved, day, 2027)
	if err != nil {
		t.Fatal(err)
	}
	s.groups = append(s.groups, names...)
	in.Groups = s.groups
	result, err := rules.DesiredAccounts(accounts)
	if err != nil {
		t.Fatal(err)
	}
	in.Desired, in.Review = result.Accounts, result.Review
	return in, result.Usernames
}

// apply carries out a plan, fills in passwords, and passes versions along, as
// package plan says.
func (s *simulation) apply(t *testing.T, p Plan) {
	t.Helper()
	type key struct{ target, number string }
	results := map[key]core.Result{}
	for _, step := range p.Steps {
		c := step.Change
		k := key{string(step.Target), c.StudentNumber}
		if last, ok := results[k]; ok {
			c.TargetID, c.BaseVersion = last.TargetID, last.Version
		}
		switch c.Kind {
		case core.ChangeCreate:
			c.Password = core.NewSecret("first-" + c.StudentNumber)
		case core.ChangeSetPassword:
			c.Password = core.NewSecret("second-" + c.StudentNumber)
		}
		result, err := s.dirs[step.Target].Apply(t.Context(), c)
		if err != nil {
			t.Fatalf("%s for %q: %v", c.Kind, c.StudentNumber, err)
		}
		if c.Kind != core.ChangeCreateOU {
			results[k] = result
		}
		if c.Kind == core.ChangeDisable || c.Kind == core.ChangeEnable {
			s.disabled[accountKey(step.Target, c.StudentNumber)] = c.Kind == core.ChangeDisable
		}
	}
}

// disturb makes edits that a technician might. It returns the accounts that
// were turned off, which must stay off.
func (s *simulation) disturb(t *testing.T, rng *rand.Rand) map[string]bool {
	t.Helper()
	off := map[string]bool{}
	for _, target := range s.settings.Targets {
		dir := s.dirs[target]
		list, err := dir.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.StudentNumber == "" || !a.Enabled || rng.IntN(5) > 0 {
				continue
			}
			c := core.Change{StudentNumber: a.StudentNumber, TargetID: a.TargetID, BaseVersion: a.Version}
			switch rng.IntN(6) {
			case 0:
				c.Kind, c.After = core.ChangeMove, map[string]string{core.KeyPlacement: "OU=Students"}
			case 1:
				c.Kind, c.After = core.ChangeUpdate, map[string]string{core.FieldKey(core.FieldLastName): "Wrong"}
			case 2:
				c.Kind, c.After = core.ChangeUpdate, map[string]string{core.FieldKey(core.FieldOffice): "Desk 4"}
			case 3:
				c.Kind, c.After = core.ChangeAddGroup, map[string]string{core.KeyGroup: "chess"}
				s.chess[accountKey(target, a.StudentNumber)] = true
			case 4:
				c.Kind, c.After = core.ChangeAddGroup, map[string]string{core.KeyGroup: "grade-K"}
			case 5:
				c.Kind, c.After = core.ChangeDisable, map[string]string{core.KeyEnabled: "false"}
				off[accountKey(target, a.StudentNumber)] = true
			}
			if _, err := dir.Apply(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}
	}
	return off
}

// checkMatches makes sure that an empty plan means the accounts are right.
func (s *simulation) checkMatches(t *testing.T, in Input, off map[string]bool) {
	t.Helper()
	for _, want := range in.Desired {
		var have []core.Account
		for _, a := range in.Existing[config.Target(want.Target)].Accounts {
			if a.StudentNumber == want.StudentNumber {
				have = append(have, a)
			}
		}
		if len(have) != 1 {
			t.Fatalf("student number %q has %d accounts in %s", want.StudentNumber, len(have), want.Target)
		}
		a := have[0]
		key := accountKey(config.Target(want.Target), want.StudentNumber)
		if s.chess[key] && !slices.Contains(a.Groups, "chess") {
			t.Errorf("student number %q was taken out of a group that is not in the settings", want.StudentNumber)
		}
		if off[key] {
			if a.Enabled {
				t.Errorf("student number %q was turned on again", want.StudentNumber)
			}
			continue
		}
		if a.Enabled != want.Enabled || a.Email != want.Email || a.Placement != want.Placement || a.Username != want.Username {
			t.Errorf("student number %q in %s: got %+v, want %+v", want.StudentNumber, want.Target, a, want)
		}
		for name, value := range want.Fields {
			if a.Fields[name] != value {
				t.Errorf("student number %q in %s: %s is %q, want %q", want.StudentNumber, want.Target, name, a.Fields[name], value)
			}
		}
		groups := slices.DeleteFunc(slices.Clone(a.Groups), func(g string) bool { return g == "chess" })
		if want.Enabled && !slices.Equal(slices.Sorted(slices.Values(groups)), slices.Sorted(slices.Values(want.Groups))) {
			t.Errorf("student number %q in %s: groups %q, want %q", want.StudentNumber, want.Target, a.Groups, want.Groups)
		}
	}
}

// Applying a plan and planning again must give an empty plan. Several generated
// districts go through a school year, while a technician edits accounts.
func TestSecondPlanIsEmpty(t *testing.T) {
	days := []time.Time{
		time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2027, time.January, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2027, time.May, 20, 0, 0, 0, 0, time.UTC),
		time.Date(2027, time.July, 8, 0, 0, 0, 0, time.UTC), // everyone moves up
	}
	for seed := range uint64(4) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 1))
			s := newSimulation(t)
			timeline, err := devdata.Timeline(devdata.MinStudents+int(seed)*10, seed)
			if err != nil {
				t.Fatal(err)
			}
			off := map[string]bool{}
			seen := map[core.ChangeKind]bool{}
			for day, students := range timeline {
				if !slices.ContainsFunc(days, day.Equal) {
					continue
				}
				for id := range s.disturb(t, rng) {
					off[id] = true
				}
				in, usernames := s.input(t, students, day)
				p := mustMake(t, in)
				if len(p.Steps) == 0 {
					t.Fatalf("%s: nothing to do, so the test shows nothing", day.Format(time.DateOnly))
				}
				for _, step := range p.Steps {
					seen[step.Change.Kind] = true
				}
				s.apply(t, p)
				for _, u := range usernames {
					if u.Unsaved {
						s.saved = append(s.saved, u.Username)
					}
				}

				again, _ := s.input(t, students, day)
				if left := mustMake(t, again); len(left.Steps) > 0 {
					t.Fatalf("%s: the second plan has %d changes, the first of them %+v", day.Format(time.DateOnly), len(left.Steps), left.Steps[0])
				}
				s.checkMatches(t, again, off)
			}
			for _, kind := range []core.ChangeKind{
				core.ChangeCreateOU, core.ChangeCreate, core.ChangeUpdate, core.ChangeMove,
				core.ChangeAddGroup, core.ChangeRemoveGroup, core.ChangeDisable,
			} {
				if !seen[kind] {
					t.Errorf("no plan had a %s", kind)
				}
			}
		})
	}
}

// A student who leaves and returns gets the same account back, with a new
// password.
func TestReturningStudent(t *testing.T) {
	s := newSimulation(t)
	students, err := devdata.Students(devdata.MinStudents, 1)
	if err != nil {
		t.Fatal(err)
	}
	students = slices.DeleteFunc(students, func(st core.Student) bool { return st.Status != core.StatusActive })[:3]
	day := time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC)
	for i, status := range []core.Status{core.StatusActive, core.StatusInactive, core.StatusActive} {
		students[0].Status = status
		in, usernames := s.input(t, students, day)
		if i == 2 {
			in.SetPassword = map[config.Target][]string{}
			for _, target := range in.Targets {
				in.SetPassword[target] = []string{students[0].StudentNumber}
			}
		}
		p := mustMake(t, in)
		if i > 0 {
			var kinds []core.ChangeKind
			for _, step := range p.Steps {
				kinds = append(kinds, step.Change.Kind)
			}
			want := [][]core.ChangeKind{
				{core.ChangeDisable, core.ChangeDisable, core.ChangeRemoveGroup, core.ChangeRemoveGroup, core.ChangeRemoveGroup, core.ChangeRemoveGroup},
				{core.ChangeAddGroup, core.ChangeAddGroup, core.ChangeAddGroup, core.ChangeAddGroup, core.ChangeSetPassword, core.ChangeSetPassword, core.ChangeEnable, core.ChangeEnable},
			}[i-1]
			if !slices.Equal(kinds, want) {
				t.Fatalf("run %d: %q, want %q", i, kinds, want)
			}
		}
		s.apply(t, p)
		if i == 0 {
			for _, u := range usernames {
				s.saved = append(s.saved, u.Username)
			}
		}
		again, _ := s.input(t, students, day)
		if left := mustMake(t, again); len(left.Steps) > 0 {
			t.Fatalf("run %d: %q is left over", i, summary(left))
		}
		s.checkMatches(t, again, nil)
		for target, dir := range s.dirs {
			checker := dir.(interface {
				CheckPassword(context.Context, string, core.Secret) (bool, error)
			})
			password := core.NewSecret([]string{"first-", "first-", "second-"}[i] + students[0].StudentNumber)
			if ok, err := checker.CheckPassword(t.Context(), "file-"+students[0].StudentNumber, password); err != nil || !ok {
				t.Errorf("run %d: wrong password in %s (%v)", i, target, err)
			}
		}
	}
}

// The order in which students and accounts are read makes no difference.
func TestSameInputSamePlan(t *testing.T) {
	s := newSimulation(t)
	students, err := devdata.Students(300, 7)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC)
	in, _ := s.input(t, students, day)
	// Half of the accounts exist and are wrong in some way.
	for i, want := range in.Desired {
		if i%2 == 0 {
			existing := in.Existing[config.Target(want.Target)]
			existing.Accounts = append(existing.Accounts, core.Account{
				TargetID: want.StudentNumber, StudentNumber: want.StudentNumber, Username: want.Username,
				Enabled: i%4 == 0, Groups: []string{"students-300", "students-100", "students-200", "chess"}, Version: "1",
			})
			in.Existing[config.Target(want.Target)] = existing
		}
	}
	// One student has two accounts in each target.
	for target, existing := range in.Existing {
		for _, id := range []string{"twin-1", "twin-2"} {
			existing.Accounts = append(existing.Accounts, core.Account{TargetID: id, StudentNumber: in.Students[0], Enabled: true})
		}
		in.Existing[target] = existing
	}
	// One target has some of the groups, and one of them in two spellings.
	setGroups(in, config.TargetGoogle, []string{"grade-1", "Grade-1", "GRADE-2", "students-100", "chess", "staff"})
	made := mustMake(t, in)
	if !slices.ContainsFunc(made.Review, func(r rules.ReviewItem) bool { return r.Kind == ReviewMissingGroup }) {
		t.Fatal("no group is missing, so the test shows less")
	}
	first, err := json.Marshal(made)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(1, 1))
	for range 20 {
		shuffle(rng, in.Desired)
		shuffle(rng, in.Students)
		shuffle(rng, in.Groups)
		for _, existing := range in.Existing {
			shuffle(rng, existing.Accounts)
			shuffle(rng, existing.OUs)
			shuffle(rng, existing.Groups)
			for _, a := range existing.Accounts {
				shuffle(rng, a.Groups)
			}
		}
		again, err := json.Marshal(mustMake(t, in))
		if err != nil {
			t.Fatal(err)
		}
		if string(first) != string(again) {
			t.Fatal("the same input gave two different plans")
		}
	}
}

func shuffle[T any](rng *rand.Rand, list []T) {
	rng.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
}

func TestTenThousandStudents(t *testing.T) {
	const limit = 10 * time.Second
	s := newSimulation(t)
	students, err := devdata.Students(10_000, 1)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC)
	start := time.Now()
	in, _ := s.input(t, students, day)
	p := mustMake(t, in)
	if took := time.Since(start); took > limit {
		t.Errorf("creating every account took %s to plan", took)
	} else {
		t.Logf("%d creates and groups planned in %s", len(p.Steps), took)
	}

	// Every account exists and has to move.
	for _, want := range in.Desired {
		existing := in.Existing[config.Target(want.Target)]
		existing.Accounts = append(existing.Accounts, core.Account{
			TargetID: want.StudentNumber, StudentNumber: want.StudentNumber, Username: want.Username,
			Enabled: true, Groups: []string{"grade-K"}, Version: "1",
		})
		in.Existing[config.Target(want.Target)] = existing
	}
	start = time.Now()
	p = mustMake(t, in)
	if took := time.Since(start); took > limit {
		t.Errorf("changing every account took %s to plan", took)
	} else {
		t.Logf("%d changes planned in %s", len(p.Steps), took)
	}
}
