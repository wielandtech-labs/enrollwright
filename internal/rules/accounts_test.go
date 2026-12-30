// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const gradeOU = "/Students/{{ .School }}/Grade {{ .Grade }}"

// district returns settings for one or more targets, such as "google".
func district(t *testing.T, mode, ou, targets, more string) *config.Settings {
	t.Helper()
	text := fmt.Sprintf(`district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
  extra: {homeroom: g}
targets: [%s]
google: {customer_id: C0test, group_domain: students.example.org}
allow_ad_and_entra: true
username:
  templates: ['%s', '%s']
placement: {mode: %s, ou: '%s', managed_ous: [/Students]}
groups:
  - name: 'students-{{ .School }}'
  - name: '{{ if .Extra.homeroom }}homeroom-{{ .Extra.homeroom }}{{ end }}'
%s
`, targets, firstTemplate, middleTemplate, mode, ou, more)
	if !strings.Contains(more, "email:") {
		text += "email: '{{ .Username }}@students.example.org'\n"
	}
	if strings.Contains(targets, "entra") {
		text += "file_targets: {entra: a.csv}\n"
	}
	settings, err := config.Parse("test.yaml", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func december() time.Time { return time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC) }

// accountInput gives every target an empty list of accounts.
func accountInput(settings *config.Settings, students ...core.Student) AccountInput {
	in := AccountInput{Settings: settings, Today: december(), Enable: students, Accounts: map[config.Target][]core.Account{}}
	for _, target := range settings.Targets {
		in.Accounts[target] = nil
	}
	return in
}

func pupil(number, first, last string) core.Student {
	s := student(number, first, "", last)
	s.School = "300"
	s.Grade, _ = core.ParseGrade("9")
	s.GradYear = 0
	s.Extra = map[string]string{"homeroom": ""}
	return s
}

func mustAccounts(t *testing.T, in AccountInput) AccountResult {
	t.Helper()
	result, err := DesiredAccounts(in)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// expect compares accounts, given as "number target email", and review items,
// given as "number:kind".
func expect(t *testing.T, got AccountResult, accounts, reviews []string) {
	t.Helper()
	var gotAccounts, gotReviews []string
	for _, a := range got.Accounts {
		gotAccounts = append(gotAccounts, a.StudentNumber+" "+a.Target+" "+a.Email)
	}
	for _, r := range got.Review {
		gotReviews = append(gotReviews, r.StudentNumber+":"+string(r.Kind))
	}
	if !slices.Equal(gotAccounts, accounts) {
		t.Errorf("accounts = %q\nwant %q", gotAccounts, accounts)
	}
	if !slices.Equal(gotReviews, reviews) {
		t.Errorf("reviews = %q, want %q (%+v)", gotReviews, reviews, got.Review)
	}
}

func TestGolden(t *testing.T) {
	ous := map[string]string{"grade": gradeOU, "cohort": "/Students/{{ .School }}/Class of {{ .GradYear }}"}
	schools := map[string]string{"100": `Elm + Oak, "Lower"`, "200": `#2 O'Hara; <North>`, "300": "300"}
	for mode, ou := range ous {
		for _, target := range []config.Target{config.TargetAD, config.TargetEntra, config.TargetGoogle} {
			name := mode + "-" + string(target)
			t.Run(name, func(t *testing.T) {
				students := readSample(t, "01-spring", 2027)
				for i := range students {
					s := &students[i]
					s.School = schools[s.School]
					s.GradYear = 0 // worked out from the date
					s.Extra = map[string]string{"homeroom": ""}
				}
				students[2].Preferred = "Pepe"
				students[3].Extra["homeroom"] = "12B"
				settings := district(t, mode, ou, string(target), "fields: {department: '{{ .School }}', office: '{{ .Extra.homeroom }}'}")
				result := mustAccounts(t, accountInput(settings, students...))
				if len(result.Accounts) != len(students) || len(result.Review) != 0 {
					t.Errorf("%d accounts for %d students, review %+v", len(result.Accounts), len(students), result.Review)
				}
				var b strings.Builder
				enc := json.NewEncoder(&b)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				if err := enc.Encode(result.Accounts); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join("testdata", name+".golden.json")
				if *update {
					if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if b.String() != strings.ReplaceAll(string(want), "\r\n", "\n") {
					t.Errorf("result differs from %s; check it, then run go test -update:\n%s", path, b.String())
				}
			})
		}
	}
}

func TestPlacement(t *testing.T) {
	long := strings.Repeat("é", 64)
	tests := []struct {
		school            string
		wantAD, wantPaths string // empty for an error
	}{
		{"300", `OU=300,OU=Students`, "/Students/300"},
		{"A,OU=Admins", `OU=A\,OU\=Admins,OU=Students`, "/Students/A,OU=Admins"},
		{"A/../Staff", `OU=A/../Staff,OU=Students`, ""},
		{"A+B", `OU=A\+B,OU=Students`, "/Students/A+B"},
		{`"A" 'B'`, `OU=\"A\" 'B',OU=Students`, `/Students/"A" 'B'`},
		{`A\,B`, `OU=A\\\,B,OU=Students`, `/Students/A\,B`},
		{`#1; <2>#`, `OU=\#1\; \<2\>#,OU=Students`, `/Students/#1; <2>#`},
		{long, "OU=" + long + ",OU=Students", "/Students/" + long},
		{long + "x", "", "/Students/" + long + "x"},
		{" A", "", ""},
		{"A ", "", ""},
		{"", "", ""},
	}
	for _, tt := range tests {
		for target, want := range map[config.Target]string{
			config.TargetAD: tt.wantAD, config.TargetEntra: tt.wantPaths, config.TargetGoogle: tt.wantPaths,
		} {
			got, err := Placement(target, []string{"Students", tt.school})
			if got != want || (err != nil) != (want == "") {
				t.Errorf("Placement(%s, %q) = %q, %v; want %q", target, tt.school, got, err, want)
			}
		}
	}
	if _, err := Placement(config.TargetAD, nil); err == nil {
		t.Error("no OU was accepted")
	}
	if _, err := Placement("okta", []string{"A"}); err == nil {
		t.Error("an unknown target was accepted")
	}
}

// Reading the LDAP name back must give the same OUs, whatever a school is
// called. Google and Entra must either keep the number of OUs or refuse.
func FuzzSchoolNameCannotChangeOUs(f *testing.F) {
	for _, s := range []string{"300", `a,b`, "a/b", "a+b", `"a"`, `\`, `a\,OU=b`, "#a", "=", "/", "a\x00b", "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, school string) {
		names := []string{"Students", school, "Grade 9"}
		if ad, err := Placement(config.TargetAD, names); err == nil {
			var got []string
			part, escaped := "", false
			for _, r := range ad + "," {
				switch {
				case escaped:
					part, escaped = part+string(r), false
				case r == '\\':
					escaped = true
				case r == ',':
					got, part = append(got, strings.TrimPrefix(part, "OU=")), ""
				case strings.ContainsRune(`+"<>;`, r):
					t.Fatalf("%q is not escaped in %q", r, ad)
				default:
					part += string(r)
				}
			}
			slices.Reverse(got)
			if want := []string{"Students", string([]rune(school)), "Grade 9"}; !slices.Equal(got, want) {
				t.Errorf("%q reads back as %q, want %q", ad, got, want)
			}
		}
		if path, err := Placement(config.TargetGoogle, names); err == nil && strings.Count(path, "/") != 3 {
			t.Errorf("path %q does not have three OUs", path)
		}
	})
}

func TestSlashInSchoolName(t *testing.T) {
	s := pupil("1", "Alex", "Smith")
	s.School = "A/B"
	settings := district(t, "grade", gradeOU, "active_directory, google", "")
	in := accountInput(settings, s)
	// A new student waits for both targets.
	result := mustAccounts(t, in)
	expect(t, result, nil, []string{"1:template_failed"})
	if len(result.Usernames) != 0 {
		t.Errorf("a username is proposed for nobody: %+v", result.Usernames)
	}
	// An account that exists in AD is still kept up to date.
	in.Accounts[config.TargetAD] = []core.Account{{StudentNumber: "1", Username: "30asmith", Email: "a@example.org"}}
	expect(t, mustAccounts(t, in), []string{"1 active_directory a@example.org"}, []string{"1:template_failed"})
}

func TestSharedEmailHoldsBackOnlyThoseStudents(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "email: '{{ .First | slug }}.{{ .Last | slug }}@example.org'")
	a, b, c := pupil("1", "Alex", "Smith"), pupil("2", "ALEX", "Smith"), pupil("3", "Mei", "Li")
	in := accountInput(settings, a, b, c)
	result := mustAccounts(t, in)
	mei := []string{"3 active_directory mei.li@example.org", "3 google mei.li@example.org"}
	expect(t, result, mei, []string{"1:email_in_use", "2:email_in_use"})
	for _, r := range result.Review {
		if !strings.Contains(r.Detail, `"1"`) || !strings.Contains(r.Detail, `"2"`) {
			t.Errorf("%q does not name both student numbers", r.Detail)
		}
		if strings.Contains(strings.ToLower(r.Detail), "smith") {
			t.Errorf("%q has a name in it", r.Detail)
		}
	}

	// Whoever has the address keeps it, here in a target of their own.
	in.Accounts[config.TargetGoogle] = []core.Account{{StudentNumber: "2", Username: "30asmith", Email: "Alex.Smith@example.org"}}
	in.Accounts[config.TargetAD] = []core.Account{{StudentNumber: "1", Username: "s1"}}
	expect(t, mustAccounts(t, in),
		append([]string{"2 active_directory Alex.Smith@example.org", "2 google Alex.Smith@example.org"}, mei...),
		[]string{"1:email_in_use", "1:email_in_use", "2:email_in_use"})
}

func TestOneEmailForEveryoneStaysReadable(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "email: 'all@example.org'")
	in := accountInput(settings)
	for i := range 200 {
		in.Enable = append(in.Enable, pupil(fmt.Sprintf("%04d", i), "Alex", "Smith"))
	}
	result := mustAccounts(t, in)
	if len(result.Accounts) != 0 || len(result.Review) != 200 {
		t.Fatalf("%d accounts and %d review items, want 0 and 200", len(result.Accounts), len(result.Review))
	}
	if want := `student numbers "0000" and "0001" get the same email address, and so do 198 more`; result.Review[0].Detail != want {
		t.Errorf("got  %s\nwant %s", result.Review[0].Detail, want)
	}
}

func TestEmailOnAnotherAccount(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "email: '{{ .First | slug }}@example.org'")
	in := accountInput(settings, pupil("1", "Alex", "Smith"))
	for _, other := range []core.Account{
		{Username: "x", Email: "ALEX@example.org"},
		{Username: "x", Aliases: []string{"alex@example.org"}},
		{Username: "x", Email: "alex@example.org", StudentNumber: "9"},
	} {
		in.Accounts[config.TargetGoogle] = []core.Account{other}
		result := mustAccounts(t, in)
		expect(t, result, nil, []string{"1:email_in_use"})
		if want := `"` + other.StudentNumber + `"`; other.StudentNumber != "" && !strings.Contains(result.Review[0].Detail, want) {
			t.Errorf("%q does not name %s", result.Review[0].Detail, want)
		}
	}
}

func TestExistingEmailIsKeptAndCopied(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "")
	in := accountInput(settings, pupil("1", "Alex", "Smith"))
	in.Accounts[config.TargetGoogle] = []core.Account{{StudentNumber: "1", Username: "old", Email: "old@old.example.org"}}
	expect(t, mustAccounts(t, in), []string{"1 active_directory old@old.example.org", "1 google old@old.example.org"}, nil)

	settings = district(t, "grade", gradeOU, "active_directory, entra, google", "")
	in = accountInput(settings, pupil("1", "Alex", "Smith"))
	in.Accounts[config.TargetAD] = []core.Account{{StudentNumber: "1", Username: "old", Email: "a@example.org"}}
	in.Accounts[config.TargetEntra] = []core.Account{{StudentNumber: "1", Username: "old", Email: "b@example.org"}}
	expect(t, mustAccounts(t, in), []string{"1 active_directory a@example.org", "1 entra b@example.org"}, []string{"1:emails_disagree"})
}

func TestEntraPlacementGroups(t *testing.T) {
	settings := district(t, "grade", gradeOU, "entra, google", "")
	settings.Entra = &config.Entra{}
	placements := func(student core.Student) []string {
		var got []string
		for _, a := range mustAccounts(t, accountInput(settings, student)).Accounts {
			got = append(got, a.Placement)
		}
		return got
	}
	s := pupil("1", "Alex", "Smith")
	s.School = "High"
	if got := placements(s); !slices.Equal(got, []string{"/Students", "/Students/High/Grade 9"}) {
		t.Errorf("without placement groups: %q", got)
	}
	settings.Entra.PlacementGroups = []config.PlacementGroup{{OU: []string{"Students", "High"}, Group: "high"}}
	if got := placements(s); !slices.Equal(got, []string{"/Students/High", "/Students/High/Grade 9"}) {
		t.Errorf("with a group for the school: %q", got)
	}
	in := accountInput(settings, s)
	in.Hold = true
	in.Accounts[config.TargetEntra] = []core.Account{{StudentNumber: "1", Username: "30asmith", Placement: "/Students/Middle"}}
	if got := mustAccounts(t, in).Accounts; len(got) != 2 || got[0].Placement != "/Students/Middle" || got[1].Placement != "/Students/High/Grade 9" {
		t.Errorf("while grade changes wait: %+v", got)
	}
	s.School = "A/B" // held back, as in Google, although the path isn't used
	if got := placements(s); got != nil {
		t.Errorf("a slash in a name: %q", got)
	}
}

func TestUsernameTakenInOneTarget(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "")
	in := accountInput(settings, pupil("1", "Alex", "Smith"))
	in.Accounts[config.TargetAD] = []core.Account{{StudentNumber: "1", Username: "30asmith"}}
	in.Accounts[config.TargetGoogle] = []core.Account{{Username: "30asmith"}}
	expect(t, mustAccounts(t, in), []string{"1 active_directory 30asmith@students.example.org"}, []string{"1:username_in_use"})
}

func TestTwoAccountsInOneTarget(t *testing.T) {
	in := accountInput(district(t, "grade", gradeOU, "google", ""), pupil("1", "Alex", "Smith"))
	in.Accounts[config.TargetGoogle] = []core.Account{{StudentNumber: "1", Username: "a"}, {StudentNumber: "1", Username: "b"}}
	expect(t, mustAccounts(t, in), nil, []string{"1:usernames_disagree"})
	in.Accounts[config.TargetGoogle][1].Username = "" // not something AssignUsernames sees
	expect(t, mustAccounts(t, in), nil, nil)
	in.Enable, in.Disable = nil, []string{"1"}
	expect(t, mustAccounts(t, in), nil, nil)
}

func TestADAndEntraTogether(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, entra, google", "")
	tests := []struct {
		name      string
		ad, entra []core.Account
		want      []string // targets
		review    []string
	}{
		{"new", nil, nil, []string{"active_directory", "google"}, nil},
		{"only AD", []core.Account{{}}, nil, []string{"active_directory", "google"}, nil},
		{"only Entra", nil, []core.Account{{}}, []string{"entra", "google"}, nil},
		{"both", []core.Account{{}}, []core.Account{{}}, []string{"active_directory", "entra", "google"}, nil},
		{"synced", []core.Account{{}}, []core.Account{{ReadOnly: true}}, []string{"active_directory", "google"}, nil},
		{"synced, not linked in AD", nil, []core.Account{{ReadOnly: true}}, []string{"google"}, []string{"1:account_may_exist"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := accountInput(settings, pupil("1", "Alex", "Smith"))
			in.Accounts[config.TargetAD], in.Accounts[config.TargetEntra] = tt.ad, tt.entra
			for _, accounts := range in.Accounts {
				for i := range accounts {
					accounts[i].StudentNumber, accounts[i].Username = "1", "30asmith"
				}
			}
			var want []string
			for _, target := range tt.want {
				want = append(want, "1 "+target+" 30asmith@students.example.org")
			}
			expect(t, mustAccounts(t, in), want, tt.review)
		})
	}
}

func TestDisable(t *testing.T) {
	in := accountInput(district(t, "grade", gradeOU, "active_directory, google", ""))
	in.Accounts[config.TargetGoogle] = []core.Account{{
		StudentNumber: "1", Username: "a", Email: "a@example.org", Enabled: true, Placement: "/Old",
		Groups: []string{"band"}, Fields: map[string]string{"title": "x"},
	}}
	in.Disable = []string{"2", "1"} // student 2 has no account
	want := []core.DesiredAccount{{
		Target: "google", StudentNumber: "1", Username: "a", Email: "a@example.org", Placement: "/Old", Groups: []string{"band"},
	}}
	if got := mustAccounts(t, in); !reflect.DeepEqual(got.Accounts, want) || len(got.Review) != 0 {
		t.Errorf("got %+v", got)
	}

	in.Settings.Lifecycle.HoldingOU = []string{"Students", "Disabled"}
	in.Settings.Targets = []config.Target{config.TargetAD, config.TargetEntra, config.TargetGoogle}
	in.Settings.Entra = &config.Entra{PlacementGroups: []config.PlacementGroup{{OU: []string{"Students", "Disabled"}, Group: "off"}}}
	in.Accounts[config.TargetAD] = []core.Account{{StudentNumber: "1", Username: "a", Placement: "OU=Old"}}
	in.Accounts[config.TargetEntra] = []core.Account{{StudentNumber: "1", Username: "a", Placement: "/Old"}}
	var placements []string
	for _, a := range mustAccounts(t, in).Accounts {
		placements = append(placements, a.Placement)
	}
	if !slices.Equal(placements, []string{"OU=Disabled,OU=Students", "/Students/Disabled", "/Students/Disabled"}) {
		t.Errorf("with a holding OU: %q", placements)
	}
	in.Settings.Entra.PlacementGroups = nil // so the OU has no group that stands for it
	if got := mustAccounts(t, in).Accounts[1].Placement; got != "/Students" {
		t.Errorf("without a group in Entra: %q", got)
	}

	for _, disable := range [][]string{{""}, {"1", "1"}, {"3"}} {
		in.Disable = disable
		in.Enable = []core.Student{pupil("3", "Mei", "Li")}
		if _, err := DesiredAccounts(in); err == nil {
			t.Errorf("disable %q was accepted", disable)
		}
	}
}

func TestTemplateProblems(t *testing.T) {
	settings := district(t, "grade", "/{{ .Extra.homeroom }}", "google", "fields: {title: '{{ .Extra.homeroom }}'}")
	blank, control := pupil("1", "Alex", "Smith"), pupil("2", "Mei", "Li")
	control.Extra["homeroom"] = "Secret\n"
	result := mustAccounts(t, accountInput(settings, blank, control))
	expect(t, result, nil, []string{"1:template_failed", "2:template_failed"})
	for i, keys := range [][]string{{"placement.ou"}, {"placement.ou", "groups[1]", "fields.title"}} {
		detail := result.Review[i].Detail
		for _, key := range keys {
			if !strings.Contains(detail, key+": ") {
				t.Errorf("%q does not name %s", detail, key)
			}
		}
		if strings.Contains(detail, "Secret") {
			t.Errorf("%q repeats the value", detail)
		}
	}

	for _, email := range []string{"{{ .Username }}", "a b@example.org", "é@example.org", ".a@example.org", "a@b@example.org", "a@example", strings.Repeat("a", 65) + "@example.org"} {
		settings := district(t, "grade", gradeOU, "google", "email: '"+email+"'")
		expect(t, mustAccounts(t, accountInput(settings, blank)), nil, []string{"1:template_failed"})
	}
}

func TestExtraFieldInUsername(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "")
	settings.Username.Templates = []string{"{{ .Extra.homeroom }}{{ .Last | slug }}"}
	s := pupil("1", "Alex", "Smith")
	s.Extra["homeroom"] = "12b"
	expect(t, mustAccounts(t, accountInput(settings, s)), []string{"1 google 12bsmith@students.example.org"}, nil)
}

func TestSchoolYearEnd(t *testing.T) {
	tests := []struct {
		at     string // UTC
		opens  config.MonthDay
		closes config.MonthDay
		want   int // zero if not certain
	}{
		{"2027-01-01T12:00:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 2027},
		{"2027-06-01T03:59:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 2027}, // still May 31 in Detroit
		{"2027-06-01T04:00:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 0},
		{"2027-09-01T03:59:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 0},
		{"2027-09-01T04:00:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 2028},
		{"2027-12-31T12:00:00Z", config.MonthDay{Month: 7, Day: 1}, config.MonthDay{Month: 8, Day: 31}, 2028},
		{"2027-05-14T12:00:00Z", config.MonthDay{Month: 5, Day: 15}, config.MonthDay{Month: 8, Day: 31}, 2027},
		{"2027-05-15T12:00:00Z", config.MonthDay{Month: 5, Day: 15}, config.MonthDay{Month: 8, Day: 31}, 0},
	}
	settings := district(t, "grade", gradeOU, "google", "")
	for _, tt := range tests {
		at, err := time.Parse(time.RFC3339, tt.at)
		if err != nil {
			t.Fatal(err)
		}
		settings.Rollover = config.Rollover{Opens: tt.opens, Closes: tt.closes}
		if got, ok := SchoolYearEnd(at, settings); got != tt.want || ok != (tt.want != 0) {
			t.Errorf("SchoolYearEnd(%s) = %d, %t; want %d", tt.at, got, ok, tt.want)
		}
	}
}

func TestSummerHoldsBackOnlyWhoNeedsAYear(t *testing.T) {
	july := time.Date(2027, time.July, 8, 12, 0, 0, 0, time.UTC)
	cohortOU := "/Class of {{ .GradYear }}"
	withYear := pupil("1", "Alex", "Smith")
	withYear.GradYear = 2031
	existing := []core.Account{{StudentNumber: "1", Username: "30asmith", Email: "a@example.org"}}
	yearEmail := "email: '{{ .GradYear }}{{ .Username }}@example.org'"
	tests := []struct {
		name     string
		settings *config.Settings
		student  core.Student
		accounts []core.Account
		saved    []Username
		yearEnd  int
		waits    bool
	}{
		{"new student", district(t, "grade", gradeOU, "google", ""), pupil("1", "Alex", "Smith"), nil, nil, 0, true},
		{"told the year", district(t, "grade", gradeOU, "google", ""), pupil("1", "Alex", "Smith"), nil, nil, 2028, false},
		{"year from the SIS", district(t, "cohort", cohortOU, "google", ""), withYear, nil, nil, 0, false},
		{"existing account", district(t, "grade", gradeOU, "google", ""), pupil("1", "Alex", "Smith"), existing, nil, 0, false},
		{"saved username", district(t, "grade", gradeOU, "google", ""), pupil("1", "Alex", "Smith"), nil, []Username{{StudentNumber: "1", Username: "x"}}, 0, false},
		{"new email", district(t, "grade", gradeOU, "google", yearEmail), pupil("1", "Alex", "Smith"), nil, []Username{{StudentNumber: "1", Username: "x"}}, 0, true},
		{"existing email", district(t, "grade", gradeOU, "google", yearEmail), pupil("1", "Alex", "Smith"), existing, nil, 0, false},
		{"cohort OU", district(t, "cohort", cohortOU, "google", ""), pupil("1", "Alex", "Smith"), existing, nil, 0, true},
		{"field", district(t, "grade", gradeOU, "google", "fields: {title: '{{ .GradYear }}'}"), pupil("1", "Alex", "Smith"), existing, nil, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := accountInput(tt.settings, tt.student)
			in.Today, in.SchoolYearEnd, in.SavedUsernames = july, tt.yearEnd, tt.saved
			in.Accounts[config.TargetGoogle] = tt.accounts
			result, err := DesiredAccounts(in)
			if err != nil {
				t.Fatal(err)
			}
			if tt.waits {
				expect(t, result, nil, []string{"1:grad_year_unknown"})
				if len(result.Usernames) != 0 || result.NeedSchoolYear != 1 {
					t.Errorf("usernames %+v, %d students need the school year", result.Usernames, result.NeedSchoolYear)
				}
			} else if len(result.Accounts) != 1 || len(result.Review) != 0 || result.NeedSchoolYear != 0 {
				t.Errorf("got %+v", result)
			}
			if in.Enable[0].GradYear != tt.student.GradYear {
				t.Error("the caller's student was changed")
			}
		})
	}
}

// The others get what they would get without the student who waits.
func TestStudentWithoutYearHoldsUpNobody(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "")
	known := pupil("2", "Mei", "Li")
	known.GradYear = 2031
	in := accountInput(settings, pupil("1", "Alex", "Smith"), known)
	in.Today = time.Date(2027, time.June, 8, 12, 0, 0, 0, time.UTC)
	in.Accounts[config.TargetGoogle] = []core.Account{{TargetID: "a", StudentNumber: "3", Username: "x", Email: "x@example.org", Enabled: true}}
	in.Disable = []string{"3"}
	result := mustAccounts(t, in)
	if len(result.Accounts) != 2 || result.Accounts[0].StudentNumber != "2" || !result.Accounts[0].Enabled ||
		result.Accounts[1].StudentNumber != "3" || result.Accounts[1].Enabled {
		t.Errorf("accounts: %+v", result.Accounts)
	}
	if len(result.Review) != 1 || result.Review[0].StudentNumber != "1" || !strings.Contains(result.Review[0].Detail, "--school-year") {
		t.Errorf("review: %+v", result.Review)
	}
}

func TestAccountOrderDoesNotDependOnInput(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "")
	in := accountInput(settings, readSample(t, "01-spring", 2027)...)
	for i := range in.Enable {
		in.Enable[i].Extra = map[string]string{"homeroom": ""}
	}
	first := mustAccounts(t, in)
	slices.Reverse(in.Enable)
	if again := mustAccounts(t, in); !reflect.DeepEqual(first, again) {
		t.Error("the order of the students changed the result")
	}
}

func TestGroupNames(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "")
	settings.Groups = append(settings.Groups,
		config.Group{Name: "class-{{ .GradYear }}"}, config.Group{Name: "club-{{ .Username }}"})
	left := pupil("2", "Sam", "Fox") // a student who left still counts
	left.Status, left.School, left.Extra["homeroom"] = core.StatusInactive, "400", "12B"
	students := []core.Student{pupil("1", "Alex", "Smith"), left}
	saved := []Username{{StudentNumber: "1", Username: "30asmith"}}

	want := []string{"class-2030", "club-30asmith", "homeroom-12B", "students-300", "students-400"}
	got, err := GroupNames(settings, students, saved, december(), 0)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
	// In summer the year isn't known. The other names still are.
	july := time.Date(2027, time.July, 10, 12, 0, 0, 0, time.UTC)
	got, err = GroupNames(settings, students, saved, july, 0)
	if err != nil || !slices.Equal(got, want[1:]) {
		t.Errorf("in summer: got %q, %v, want %q", got, err, want[1:])
	}
}

func TestSplitAndJoinPlacement(t *testing.T) {
	names := []string{"Students", `A/B, "North" \ + #1`, "Grade 9"}
	for _, target := range []config.Target{config.TargetAD, config.TargetGoogle, config.TargetEntra} {
		if target != config.TargetAD {
			names[1] = `A, B\`
		}
		full, err := Placement(target, names)
		if err != nil {
			t.Fatal(err)
		}
		parts := SplitPlacement(target, full)
		if len(parts) != len(names) {
			t.Fatalf("%s: %q splits into %q", target, full, parts)
		}
		path := ""
		for i, part := range parts {
			path = JoinPlacement(target, path, part)
			if want, _ := Placement(target, names[:i+1]); path != want {
				t.Errorf("%s: level %d is %q, want %q", target, i+1, path, want)
			}
		}
	}
}

func TestCreateOff(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google, active_directory", "")
	in := accountInput(settings, pupil("1", "Ann", "Lee"))
	known, unknown, both := pupil("2", "Ann", "Lee"), pupil("3", "Bo", "Ray"), pupil("4", "Cy", "Fox")
	known.GradYear, both.GradYear = 2030, 2030
	in.CreateOff = []core.Student{known, unknown, both}
	in.Accounts[config.TargetGoogle] = []core.Account{
		{TargetID: "x", StudentNumber: "4", Username: "30cfox", Email: "30cfox@students.example.org", Enabled: true},
	}
	got := mustAccounts(t, in)
	expect(t, got, []string{
		"1 google 30alee@students.example.org", "1 active_directory 30alee@students.example.org",
		"2 google 30alee2@students.example.org", "2 active_directory 30alee2@students.example.org",
		"4 active_directory 30cfox@students.example.org", // the one in Google stays as it is
	}, []string{"3:grad_year_unknown"})
	for _, a := range got.Accounts {
		if a.Enabled != (a.StudentNumber == "1") {
			t.Errorf("%s in %s: enabled is %t", a.StudentNumber, a.Target, a.Enabled)
		}
	}
	if len(got.Usernames) != 3 {
		t.Errorf("usernames to save: %+v", got.Usernames)
	}

	in.SavedUsernames = []Username{{StudentNumber: "3", Username: "s3"}} // so the year is not needed
	if got = mustAccounts(t, in); len(got.Review) != 0 {
		t.Errorf("with a saved username: %+v", got.Review)
	}
}

func TestHold(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "fields: {department: 'Grade {{ .Grade }}', title: '{{ .Last }}'}")
	s := pupil("1", "Alex", "Smith")
	s.Extra = map[string]string{"homeroom": "7"}
	in := accountInput(settings, s)
	in.Hold = true
	google := core.Account{
		TargetID: "g", StudentNumber: "1", Username: "30asmith", Email: "30asmith@students.example.org", Enabled: true,
		Placement: "/Students/old/Grade 1", Groups: []string{"students-old", "staff-made"},
	}
	in.Accounts[config.TargetGoogle] = []core.Account{google}

	accounts := mustAccounts(t, in).Accounts
	if len(accounts) != 2 {
		t.Fatalf("%d accounts, want 2", len(accounts))
	}
	// The account in AD is new, so it gets everything.
	created, kept := accounts[0], accounts[1]
	if created.Target != "active_directory" || !strings.Contains(created.Placement, "Grade "+s.Grade.String()) ||
		!slices.Equal(created.Groups, []string{"students-" + s.School, "homeroom-7"}) || created.Fields["department"] != "Grade "+s.Grade.String() {
		t.Errorf("the new account: %+v", created)
	}
	_, hasDepartment := kept.Fields["department"]
	if kept.Placement != google.Placement || !slices.Equal(kept.Groups, []string{"homeroom-7"}) || hasDepartment || kept.Fields["title"] != "Smith" {
		t.Errorf("the account that exists: %+v", kept)
	}

	// An account that is turned on again has values from when the student left.
	in.TurnOn = map[config.Target][]string{config.TargetGoogle: {"1"}}
	in.Accounts[config.TargetGoogle][0].Enabled = false
	back := mustAccounts(t, in).Accounts[1]
	if back.Placement == google.Placement || !slices.Equal(back.Groups, created.Groups) || back.Fields["department"] != created.Fields["department"] {
		t.Errorf("the account that is turned on: %+v", back)
	}

	// Names that no template gives any more could be last year's, so they are kept.
	names, err := HeldGroups(settings, []core.Student{s}, nil, in.Today, 2027, []string{"students-old", "homeroom-7", "Students-" + s.School})
	if err != nil || !slices.Equal(names, []string{"students-old", "Students-" + s.School}) {
		t.Errorf("held groups %q, %v", names, err)
	}
}

// An account that is gone isn't replaced, and the others go on as usual.
func TestGone(t *testing.T) {
	in := accountInput(district(t, "grade", gradeOU, "active_directory, google", ""), pupil("1", "Alex", "Smith"), pupil("2", "Mei", "Li"))
	in.SavedUsernames = []Username{{StudentNumber: "1", Username: "30asmith"}}
	in.Accounts[config.TargetAD] = []core.Account{{TargetID: "a", StudentNumber: "1", Username: "30asmith", Email: "30asmith@students.example.org", Enabled: true}}
	in.Gone = map[config.Target]map[string]string{config.TargetGoogle: {"1": "g"}}
	want := []string{
		"1 active_directory 30asmith@students.example.org",
		"2 active_directory 30mli@students.example.org", "2 google 30mli@students.example.org",
	}
	got := mustAccounts(t, in)
	expect(t, got, want, []string{"1:account_deleted"})
	if !strings.Contains(got.Review[0].Detail, "is gone") {
		t.Errorf("detail %q", got.Review[0].Detail)
	}
	in.Accounts[config.TargetGoogle] = []core.Account{{TargetID: "g", Username: "someone"}}
	if got = mustAccounts(t, in); !strings.Contains(got.Review[0].Detail, "no longer has this student number") {
		t.Errorf("detail %q", got.Review[0].Detail)
	}

	// With no account left anywhere, the student waits.
	in.Accounts = map[config.Target][]core.Account{config.TargetAD: {}, config.TargetGoogle: {}}
	expect(t, mustAccounts(t, in), want[1:], []string{"1:account_deleted"})
}
