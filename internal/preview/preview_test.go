// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"
	"encoding/csv"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const settingsText = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [active_directory]
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students/300, /Students/Zed]}
groups: [{name: 'students-{{ .School }}'}]
`

// directory is a Reader with OUs and groups, as AD has.
type directory struct {
	accounts    []core.Account
	ous, groups []string
	listErr     error
}

func (*directory) Name() string { return "test AD" }

func (*directory) Capabilities() core.Capabilities { return core.Capabilities{Changes: kinds} }

func (d *directory) List(context.Context) ([]core.Account, error) { return d.accounts, d.listErr }

func (*directory) Get(context.Context, string) (core.Account, error) {
	return core.Account{}, core.ErrNotFound
}

// FindStudent is never used here: a preview or plan has to see every account.
func (*directory) FindStudent(context.Context, string) ([]core.Account, error) {
	panic("only one student's accounts were read")
}

func (d *directory) ListOUs(context.Context) ([]string, error) { return d.ous, nil }

func (d *directory) ListGroups(context.Context) ([]string, error) { return d.groups, nil }

var today = time.Date(2027, time.March, 1, 12, 0, 0, 0, time.UTC)

// newInput saves each list of students as one import.
func newInput(t *testing.T, settings string, dir *directory, imports ...[]core.Student) Input {
	t.Helper()
	parsed, err := config.Parse("test.yaml", []byte(settings))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.SaveAdoptScan(t.Context(), func(int64) (store.AdoptScan, error) {
		return store.AdoptScan{Person: "tester", FinishedAt: today, Targets: map[string]string{dir.Name(): "active_directory"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, students := range imports {
		if _, err := db.SaveImport(t.Context(), store.Import{Source: "a.csv", FileHash: "x", MappingHash: "y", ImportedAt: today}, students); err != nil {
			t.Fatal(err)
		}
	}
	return Input{Settings: parsed, Students: &db.View, Readers: map[config.Target]core.Reader{config.TargetAD: dir}, Today: today}
}

func mustReport(t *testing.T, in Input, showNames bool) Report {
	t.Helper()
	p, err := Make(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.Report(showNames)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func student(t *testing.T, number, last, school string) core.Student {
	t.Helper()
	grade, err := core.ParseGrade("9")
	if err != nil {
		t.Fatal(err)
	}
	return core.Student{StudentNumber: number, Status: core.StatusActive, First: "Mei", Last: last, Grade: grade, School: school}
}

func reviewKinds(r Report) []rules.ReviewKind {
	var found []rules.ReviewKind
	for _, v := range r.Review {
		found = append(found, v.Kind)
	}
	return found
}

func TestOUsAndGroups(t *testing.T) {
	dir := &directory{ous: []string{"OU=Students"}}
	r := mustReport(t, newInput(t, settingsText, dir, []core.Student{student(t, "1", "Li", "300")}), false)
	var made []core.ChangeKind
	for _, c := range r.Changes {
		made = append(made, c.Kind)
	}
	if !slices.Equal(made, []core.ChangeKind{core.ChangeCreateOU, core.ChangeCreate}) {
		t.Errorf("changes %q: the OU is missing, and so is the group", made)
	}
	if !slices.Equal(reviewKinds(r), []rules.ReviewKind{plan.ReviewMissingGroup}) || !strings.Contains(r.Review[0].Detail, "students-300") {
		t.Errorf("review items %+v", r.Review)
	}
	var text strings.Builder
	if err := r.WriteText(&text, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "test AD  -       1") { // the OU has no school
		t.Errorf("no line for the new OU:\n%s", text.String())
	}
}

// If a template can put a name in an OU or a group, those are hidden too.
func TestNamesInTemplates(t *testing.T) {
	settings := strings.NewReplacer("/Students/{{ .School }}", "/Students/{{ .Last }}", "students-{{ .School }}", "{{ .Last }}-family").Replace(settingsText)
	// Zed's OU can be created, and Quill's can't.
	dir := &directory{ous: []string{"OU=Students"}, groups: []string{"other"}}
	in := newInput(t, settings, dir, []core.Student{student(t, "1", "Zed", "300"), student(t, "2", "Quill", "300")})
	for _, showNames := range []bool{false, true} {
		r := mustReport(t, in, showNames)
		for _, kind := range []rules.ReviewKind{plan.ReviewMissingGroup, guard.ReviewOutsideManagedOUs} {
			if !slices.Contains(reviewKinds(r), kind) {
				t.Fatalf("no %s item, so the test shows less", kind)
			}
		}
		var out strings.Builder
		if err := errors.Join(r.WriteText(&out, true), r.WriteCSV(&out), r.WriteJSON(&out)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Zed", "Quill", "Mei", "s1@", "s2@"} {
			has := strings.Contains(out.String(), name)
			if has && !showNames || !has && showNames && name != "s2@" { // Quill gets no account
				t.Errorf("names shown: %t; the output has %q: %t", showNames, name, has)
			}
		}
	}
}

func TestCSVFormulas(t *testing.T) {
	var students []core.Student
	for _, number := range []string{"=1+1", "+1", "-1", "@A1"} {
		students = append(students, student(t, number, "Li", "=cmd()"))
	}
	students[0].First = "=HYPERLINK(1)"
	settings := strings.Replace(settingsText, "'s{{ .StudentNumber }}'", "'s{{ .StudentNumber | slug }}'", 1)
	r := mustReport(t, newInput(t, settings, &directory{ous: []string{"OU=Students"}}, students), true)
	var out strings.Builder
	if err := r.WriteCSV(&out); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(out.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		for _, cell := range row {
			if cell != "" && strings.ContainsAny(cell[:1], "=+-@\t\r\n") {
				t.Errorf("the cell %q could run as a formula", cell)
			}
		}
	}
	for _, want := range []string{"'=1+1", "'+1", "'-1", "'@A1", "'=cmd()", "'=HYPERLINK(1) Li"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %s in\n%s", want, out.String())
		}
	}
}

func TestStudentsWhoLeft(t *testing.T) {
	account := func(number string) core.Account {
		return core.Account{TargetID: "id" + number, StudentNumber: number, Username: "s" + number, Email: "s" + number + "@students.example.org",
			Enabled: true, Placement: "OU=300,OU=Students", Version: "1"}
	}
	dir := &directory{ous: []string{"OU=Students", "OU=300,OU=Students"}, groups: []string{"students-300"}}
	for _, number := range []string{"1", "2", "3", "4", "7", "8", "9"} {
		dir.accounts = append(dir.accounts, account(number))
	}
	dir.accounts[4].Privileged = true
	dir.accounts[5].Placement = "OU=Staff"
	dir.accounts[6].Enabled = false
	first := []core.Student{student(t, "1", "Li", "300"), student(t, "2", "Li", "300"), student(t, "3", "Li", "300"), student(t, "4", "Li", "300"), student(t, "5", "Li", "300")}
	for _, number := range []string{"6", "7", "8", "9"} {
		first = append(first, student(t, number, "Li", "300"))
	}
	second := slices.Clone(first[1:]) // student 1 is missing
	june := time.Date(2027, time.June, 4, 0, 0, 0, 0, time.UTC)
	for i, reason := range []string{"T1", guard.ExitGraduated} {
		second[i].Status, second[i].ExitReason = core.StatusInactive, reason
	}
	second[0].School = "999999"            // must not move the account
	second[1].ExitDate = &june             // waits
	second[3].Status = core.StatusInactive // has no account, so there is nothing to do
	// These also graduated, but have no account that Enrollwright would disable.
	for i := 4; i < len(second); i++ {
		second[i].Status, second[i].ExitReason, second[i].ExitDate = core.StatusInactive, guard.ExitGraduated, &june
	}
	r := mustReport(t, newInput(t, settingsText, dir, first, second), false)
	touched := map[string][]core.ChangeKind{}
	for _, c := range r.Changes {
		touched[c.Number] = append(touched[c.Number], c.Kind)
	}
	if !slices.Equal(touched["2"], []core.ChangeKind{core.ChangeDisable}) || touched["1"] != nil || touched["3"] != nil || touched["5"] != nil {
		t.Errorf("changes %v", touched)
	}
	if len(r.Missing) != 1 || r.Missing[0].Number != "1" || len(r.Waiting) != 1 || r.Waiting[0].Number != "3" || r.Waiting[0].Due != "2027-08-03" {
		t.Errorf("missing %+v, waiting %+v", r.Missing, r.Waiting)
	}
}

// A student is taken out of a group that only a former student's record still
// gives, former students are taken out of theirs, and the district's own limit counts.
func TestFormerGroupsAndLimits(t *testing.T) {
	dir := &directory{ous: []string{"OU=Students", "OU=300,OU=Students"}, groups: []string{"students-300", "students-100"}}
	var first []core.Student
	for i := range 100 {
		number := strconv.Itoa(1000 + i)
		first = append(first, student(t, number, "Li", "300"))
		dir.accounts = append(dir.accounts, core.Account{TargetID: "id" + number, StudentNumber: number, Username: "s" + number,
			Enabled: true, Placement: "OU=300,OU=Students", Groups: []string{"students-300", "chess"}, Version: "1"})
	}
	dir.accounts[0].Groups = []string{"students-300", "students-100", "chess"}
	first[1].School = "100"
	for i := 1; i <= 11; i++ {
		first[i].Status = core.StatusInactive
	}
	wantRemoved := []string{"1000 students-100"}
	for i := 1; i <= 11; i++ {
		wantRemoved = append(wantRemoved, strconv.Itoa(1000+i)+" students-300")
	}
	for percent, want := range map[string]Status{"2": StatusNeedsApproval, "25": StatusReady} {
		r := mustReport(t, newInput(t, settingsText+"limits: {max_disable_percent: "+percent+"}\n", dir, first), false)
		if r.Status != want {
			t.Errorf("%s%%: %s, want %s", percent, r.Status, want)
		}
		var removed []string
		for _, c := range r.Changes {
			if c.Kind == core.ChangeRemoveGroup {
				removed = append(removed, c.Number+" "+c.Before[core.KeyGroup])
			}
		}
		if !slices.Equal(removed, wantRemoved) {
			t.Errorf("removed from groups: %q", removed)
		}
	}
}

func TestMakeErrors(t *testing.T) {
	students := []core.Student{student(t, "1", "Li", "300")}
	if _, err := Make(t.Context(), newInput(t, settingsText, &directory{ous: []string{}})); !errors.Is(err, ErrNoStudents) {
		t.Errorf("no import: %v", err)
	}
	broken := errors.New("the directory is down")
	if _, err := Make(t.Context(), newInput(t, settingsText, &directory{listErr: broken}, students)); !errors.Is(err, broken) {
		t.Errorf("no list: %v", err)
	}
	if _, err := Make(t.Context(), newInput(t, settingsText, &directory{}, students)); err == nil {
		t.Error("a directory that can't say which OUs it has was accepted")
	}
	in := newInput(t, settingsText, &directory{ous: []string{}}, students)
	in.Readers = nil
	if _, err := Make(t.Context(), in); err == nil {
		t.Error("a missing target was accepted")
	}
}

// strict is a directory with groups that only a rule there may change.
type strict struct {
	*directory
	asked []string
}

func (s *strict) CheckGroups(_ context.Context, names []string) (map[string]string, error) {
	s.asked = names
	return map[string]string{names[0]: "it is a dynamic group", "place": "it does not exist"}, nil
}

func TestGroupsThatMustNotChange(t *testing.T) {
	students := []core.Student{student(t, "1", "Zed", "300"), student(t, "2", "Zed", "300")}
	for _, hidden := range []bool{false, true} {
		settings, name := settingsText, "students-300"
		if hidden {
			settings, name = strings.Replace(settings, "students-{{ .School }}", "{{ .Last }}-family", 1), "Zed-family"
		}
		dir := &strict{directory: &directory{ous: []string{}}}
		in := newInput(t, settings, dir.directory, students)
		in.Readers[config.TargetAD] = dir
		_, err := Make(t.Context(), in)
		if !errors.Is(err, ErrGroups) || !strings.Contains(err.Error(), "it is a dynamic group") || !strings.Contains(err.Error(), `"place" in test AD`) {
			t.Fatalf("got %v", err)
		}
		if !slices.Equal(dir.asked, []string{name}) {
			t.Errorf("asked about %q", dir.asked)
		}
		if strings.Contains(err.Error(), name) == hidden {
			t.Errorf("hidden is %t: %v", hidden, err)
		}
	}
}

// Nothing in the last import gives school 500's group any more.
func TestGroupsOfEarlierRuns(t *testing.T) {
	settings := strings.Replace(settingsText, "groups: [", "groups: [{name: 'class-{{ .Username }}'}, ", 1)
	dir := &directory{ous: []string{"OU=300,OU=Students"}, groups: []string{"students-300", "students-500", "chess"}}
	dir.accounts = []core.Account{{TargetID: "id1", StudentNumber: "1", Username: "s1", Enabled: true, Placement: "OU=300,OU=Students",
		Groups: []string{"students-300", "students-500", "chess"}, Version: "1"}}
	parsed, err := config.Parse("test.yaml", []byte(settings))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.SaveImport(t.Context(), store.Import{ImportedAt: today}, []core.Student{student(t, "1", "Li", "300"), student(t, "2", "Li", "300")}); err != nil {
		t.Fatal(err)
	}
	in := Input{Settings: parsed, Students: &db.View, Readers: map[config.Target]core.Reader{config.TargetAD: dir}, Today: today}
	removed := func() (names []string) {
		p, err := Make(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		// The names of proposed usernames count too.
		if want := []string{"class-s1", "class-s2", "students-300"}; !slices.Equal(p.Groups, want) {
			t.Errorf("the settings give %q, want %q", p.Groups, want)
		}
		for _, step := range p.Checked.Steps() {
			if step.Change.Kind == core.ChangeRemoveGroup {
				names = append(names, step.Change.Before[core.KeyGroup])
			}
		}
		return names
	}
	if got := removed(); got != nil {
		t.Errorf("removed from %q before any run", got)
	}
	if err := db.UpdatePlans(t.Context(), nil, []string{"students-500"}); err != nil {
		t.Fatal(err)
	}
	if got := removed(); !slices.Equal(got, []string{"students-500"}) {
		t.Errorf("removed from %q", got)
	}
}
