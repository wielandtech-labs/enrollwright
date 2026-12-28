// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"errors"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func mustRenderStudent(t *testing.T, in StudentInput) (StudentResult, map[string]TemplateResult) {
	t.Helper()
	r, err := RenderStudent(in)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]TemplateResult{}
	for _, result := range r.Results {
		byKey[result.Key] = result
	}
	return r, byKey
}

func TestRenderStudentListsEveryTemplate(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google",
		"fields: {office: '{{ .School }}', department: '{{ .Middle }}'}")
	s := pupil("001002", "Alex", "Smith")
	s.Middle = ""
	r, _ := mustRenderStudent(t, StudentInput{Settings: settings, Student: s, SchoolYearEnd: 2027})
	want := []TemplateResult{
		{Key: "username.templates[0]", Value: "30asmith"},
		{Key: "username.templates[1]", Value: "30asmith"},
		{Key: "email", Value: "30asmith@students.example.org"},
		{Key: "password.initial", Value: "[redacted]", Note: "a passphrase is generated when the account is created"},
		{Key: "placement.ou", Value: "/Students/300/Grade 9"},
		{Key: "groups[0].name", Value: "students-300"},
		{Key: "groups[1].name", Note: "blank, so the student is not in this group"},
		{Key: "fields.department", Note: "blank, so the field is cleared"},
		{Key: "fields.office", Value: "300"},
	}
	if len(r.Results) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(r.Results), len(want), r.Results)
	}
	for i := range want {
		if r.Results[i] != want[i] {
			t.Errorf("result %d = %+v, want %+v", i, r.Results[i], want[i])
		}
	}
	if r.Username != "30asmith" || r.UsernameKey != "username.templates[0]" || !r.Complete() {
		t.Errorf("username %q from %q, complete %v", r.Username, r.UsernameKey, r.Complete())
	}
}

func TestRenderStudentAgreesWithARun(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "fields: {office: '{{ .School }}'}")
	for _, s := range []core.Student{
		pupil("001001", "José", "O'Brien-Núñez"),
		pupil("001002", "Maximiliana", "Featherstonehaugh"),
	} {
		in := accountInput(settings, s)
		account := mustAccounts(t, in).Accounts[0]
		r, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: s, SchoolYearEnd: 2027})
		if r.Username != account.Username || byKey["email"].Value != account.Email ||
			byKey["placement.ou"].Value != account.Placement || byKey["groups[0].name"].Value != account.Groups[0] ||
			byKey["fields.office"].Value != account.Fields["office"] {
			t.Errorf("student %s: got %+v, but a run gives %+v", s.StudentNumber, r, account)
		}
	}
}

func TestRenderStudentUsernames(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "")
	latin, other := pupil("1", "Alex", "Smith"), pupil("2", "明", "李")
	for _, tt := range []struct {
		name     string
		student  core.Student
		saved    []string
		username string
		key      string
		complete bool
	}{
		{"proposed", latin, nil, "30asmith", "username.templates[0]", true},
		{"saved", latin, []string{"30asmith2"}, "30asmith2", "", true},
		{"saved, though no template works", other, []string{"wanda"}, "wanda", "", true},
		{"several saved", latin, []string{"30asmith2", "alex"}, "", "", false},
		{"no template works", other, nil, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: tt.student, SchoolYearEnd: 2027, SavedUsernames: tt.saved})
			if r.Username != tt.username || r.UsernameKey != tt.key || r.Complete() != tt.complete {
				t.Errorf("got %q from %q, complete %v", r.Username, r.UsernameKey, r.Complete())
			}
			if email := byKey["email"]; tt.username == "" && email.Err == nil ||
				tt.username != "" && email.Value != tt.username+"@students.example.org" {
				t.Errorf("email = %+v", email)
			}
			// One failure must not hide the rest.
			if ou := byKey["placement.ou"]; ou.Value != "/Students/300/Grade 9" {
				t.Errorf("placement.ou = %+v", ou)
			}
		})
	}
}

func TestRenderStudentFailures(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, google", "fields: {office: '{{ .School }} '}")
	s := pupil("1", "Alex", "Smith")
	s.School = "A/B"
	s.Extra = nil // imported before the column was mapped
	r, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: s, SchoolYearEnd: 2027})
	for key, want := range map[string]string{
		"placement.ou":  "in google: an OU name has a slash",
		"fields.office": "starts or ends with a space",
	} {
		if got := byKey[key]; got.Err == nil || !strings.Contains(got.Err.Error(), want) || got.Value != "" || got.Note != "" {
			t.Errorf("%s = %+v, want the error %q", key, got, want)
		}
	}
	if r.Complete() {
		t.Error("the result is complete despite the failures")
	}
}

func TestRenderStudentChecksResultsAsARunDoes(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "email: '{{ .Username }}@{{ .School }}'")
	settings.Username.Templates = []string{"{{ .First | slug }}{{ .Last | slug }}"}
	settings.Groups[0].Name = "{{ .School }} "
	r, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: pupil("1", "Maximiliana", "Featherstonehaugh"), SchoolYearEnd: 2027})
	if want := "maximilianafeatherst"; r.Username != want || byKey["username.templates[0]"].Value != want {
		t.Errorf("username = %q, want it cut to %q", r.Username, want)
	}
	for _, key := range []string{"email", "groups[0].name"} {
		if byKey[key].Err == nil {
			t.Errorf("%s = %+v, want an error", key, byKey[key])
		}
	}
}

func TestRenderStudentWithADAndEntra(t *testing.T) {
	settings := district(t, "grade", gradeOU, "active_directory, entra", "")
	s := pupil("1", "Alex", "Smith")
	s.School = "A/B"
	if accounts := mustAccounts(t, accountInput(settings, s)).Accounts; len(accounts) != 1 || accounts[0].Target != "active_directory" {
		t.Fatalf("a run gives %+v, want one account in AD", accounts)
	}
	r, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: s, SchoolYearEnd: 2027})
	if ou := byKey["placement.ou"]; !r.Complete() || ou.Value != "/Students/A/B/Grade 9" || !strings.Contains(ou.Note, "entra") {
		t.Errorf("placement.ou = %+v, complete %v", ou, r.Complete())
	}
}

func TestRenderStudentNeverShowsThePassword(t *testing.T) {
	const more = "password: {initial: 'Hunter-{{ .StudentNumber }}-{{ .School | replace \"3\" \"x\" }}{{ .Username }}'}"
	settings := district(t, "grade", gradeOU, "google", more)
	s := pupil("0042", "Alex", "Smith")
	_, byKey := mustRenderStudent(t, StudentInput{Settings: settings, Student: s, SchoolYearEnd: 2027})
	if got := (byKey["password.initial"]); got != (TemplateResult{Key: "password.initial", Value: "[redacted]"}) {
		t.Errorf("password.initial = %+v", got)
	}
	_, byKey = mustRenderStudent(t, StudentInput{Settings: settings, Student: pupil("0042", "明", "李"), SchoolYearEnd: 2027})
	if got := byKey["password.initial"]; got.Err == nil || got.Value != "" || strings.Contains(got.Err.Error(), "Hunter") {
		t.Errorf("a failing password.initial = %+v", got)
	}
}

func TestRenderStudentGraduationYear(t *testing.T) {
	settings := district(t, "grade", gradeOU, "google", "")
	s := pupil("1", "Alex", "Smith")
	if _, err := RenderStudent(StudentInput{Settings: settings, Student: s}); !errors.Is(err, ErrSchoolYearUnknown) {
		t.Errorf("got the error %v, want ErrSchoolYearUnknown", err)
	}
	s.GradYear = 2031
	if r, _ := mustRenderStudent(t, StudentInput{Settings: settings, Student: s}); r.Username != "31asmith" {
		t.Errorf("username = %q, want the year from the SIS", r.Username)
	}
	s.GradYear = 0
	settings.Username.Templates = []string{"{{ .StudentNumber }}"}
	if r, _ := mustRenderStudent(t, StudentInput{Settings: settings, Student: s}); r.Username != "1" {
		t.Errorf("username = %q, though no template needs the year", r.Username)
	}
	// A saved username means only the username templates lack the year.
	named := district(t, "grade", gradeOU, "google", "")
	r, byKey := mustRenderStudent(t, StudentInput{Settings: named, Student: s, SavedUsernames: []string{"30asmith"}})
	if !r.Complete() || byKey["username.templates[0]"].Err == nil {
		t.Errorf("with a saved username: %+v", r)
	}
	cohort := district(t, "cohort", "/Students/{{ .GradYear }}", "google", "")
	if _, err := RenderStudent(StudentInput{Settings: cohort, Student: s, SavedUsernames: []string{"a"}}); !errors.Is(err, ErrSchoolYearUnknown) {
		t.Errorf("an OU with .GradYear gave the error %v, want ErrSchoolYearUnknown", err)
	}
	grouped := district(t, "grade", gradeOU, "google", "")
	grouped.Groups[0].Name = "class-{{ .GradYear }}"
	if _, err := RenderStudent(StudentInput{Settings: grouped, Student: s, SavedUsernames: []string{"a"}}); !errors.Is(err, ErrSchoolYearUnknown) {
		t.Errorf("a group with .GradYear gave the error %v, want ErrSchoolYearUnknown", err)
	}
	for _, more := range []string{
		"fields: {title: '{{ .GradYear }}'}", "password: {initial: '{{ .GradYear }}{{ .StudentNumber }}'}",
		"email: '{{ .Username }}@{{ .GradYear }}.example.org'",
	} {
		settings := district(t, "grade", gradeOU, "google", more)
		settings.Username.Templates = []string{"{{ .StudentNumber }}"}
		if _, err := RenderStudent(StudentInput{Settings: settings, Student: s}); !errors.Is(err, ErrSchoolYearUnknown) {
			t.Errorf("%s: got the error %v, want ErrSchoolYearUnknown", more, err)
		}
	}
}
