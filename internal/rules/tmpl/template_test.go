// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"encoding/csv"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// sampleStudent reads one student from the sample district, whose first export
// is for the school year ending 2027.
func sampleStudent(t *testing.T, number string) core.Student {
	t.Helper()
	f, err := os.Open("../../../testdata/powerschool/01-spring.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows[1:] {
		if row[0] != number {
			continue
		}
		grade, err := core.ParseGrade(row[5])
		if err != nil {
			t.Fatal(err)
		}
		gradYear, err := core.GradYear(grade, 2027)
		if err != nil {
			t.Fatal(err)
		}
		return core.Student{
			StudentNumber: row[0], Status: core.StatusActive,
			First: row[2], Middle: row[3], Last: row[4],
			Grade: grade, School: row[6], GradYear: gradYear,
		}
	}
	t.Fatalf("no student %s in the sample district", number)
	return core.Student{}
}

func mustRender(t *testing.T, text string, scope Scope, d Data) string {
	t.Helper()
	tm, err := Parse(text, scope)
	if err != nil {
		t.Fatalf("Parse(%q): %v", text, err)
	}
	got, err := tm.Render(d)
	if err != nil {
		t.Fatalf("Render(%q): %v", text, err)
	}
	return got
}

const (
	specUsername1 = `{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}`
	specUsername2 = `{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}`
	specEmail     = `{{ .Username }}@students.example.org`
	specOU        = `/Students/{{ .School }}/Grade {{ .Grade }}`
	specGroup     = `students-{{ .School }}`
)

func TestSpecTemplates(t *testing.T) {
	const alexJames, alexJordan, jose, mei, priya = "001001", "001002", "001003", "001004", "001005"
	tests := []struct{ text, student, username, want string }{
		{specUsername1, alexJames, "", "30asmith"},
		{specUsername2, alexJordan, "", "30ajsmith"},
		{specUsername1, jose, "", "31jobriennune"},
		{specUsername2, jose, "", "31jobriennune"}, // no middle name
		{specUsername1, mei, "", "39mli"},
		{specUsername1, priya, "", "28praghunatha"},
		{specEmail, alexJames, "30asmith", "30asmith@students.example.org"},
		{specOU, alexJames, "", "/Students/300/Grade 9"},
		{specOU, mei, "", "/Students/100/Grade K"},
		{specGroup, alexJames, "", "students-300"},
	}
	covered := map[string]bool{}
	for _, tt := range tests {
		covered[tt.text] = true
		d := Data{Student: sampleStudent(t, tt.student), Username: tt.username}
		if got := mustRender(t, tt.text, Scope{Username: tt.username != ""}, d); got != tt.want {
			t.Errorf("%s for %s = %q, want %q", tt.text, tt.student, got, tt.want)
		}
	}

	spec, err := os.ReadFile("../../../docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`'([^'\n]*\{\{[^'\n]*)'`).FindAllStringSubmatch(string(spec), -1)
	if len(found) == 0 {
		t.Error("found no templates in the spec")
	}
	for _, m := range found {
		if !covered[m[1]] {
			t.Errorf("the spec's template %s has no case in this test", m[1])
		}
	}
}

func TestFunctions(t *testing.T) {
	d := Data{
		Student: core.Student{
			StudentNumber: "0042", First: "Élodie", Last: "O'Brien-Núñez", School: "North High",
			Extra: map[string]string{"homeroom": "B12", "blank": " "},
		},
		Username: "31eobrien",
	}
	scope := Scope{Username: true, Extra: []string{"homeroom", "blank", "absent"}}
	tests := []struct{ text, want string }{
		{`{{ .Last | slug }}`, "obriennunez"},
		{`{{ slug .Last }}`, "obriennunez"},
		{`{{ .First | initial }}`, "e"},
		{`{{ .First | initial | upper }}`, "E"},
		{`{{ .Middle | initial }}`, ""},
		{`{{ .First | lower }}`, "élodie"},
		{`{{ .First | upper }}`, "ÉLODIE"},
		{`{{ .First | max 2 }}`, "Él"},
		{`{{ .First | max 99 }}`, "Élodie"},
		{`{{ .First | first 1 }}`, "É"},
		{`{{ .Last | last 4 }}`, "úñez"},
		{`{{ .Last | last 99 }}`, "O'Brien-Núñez"},
		{`{{ .StudentNumber | pad 6 }}`, "000042"},
		{`{{ .StudentNumber | pad 2 }}`, "0042"},
		{`{{ .School | replace " " "-" }}`, "North-High"},
		{`{{ .School | replace " " "" }}`, "NorthHigh"},
		{`{{ .Preferred | default .First }}`, "Élodie"},
		{`{{ .Preferred | default (.First | lower) }}`, "élodie"},
		{`{{ .School | default "none" }}`, "North High"},
		{`{{ .GradYear | default "none" }}`, "none"},
		{`{{ .Extra.homeroom }}`, "B12"},
		{`{{ .Extra.blank }}`, ""},
		{`{{ .Extra.absent | default "none" }}`, "none"},
		{`{{ if .Preferred }}{{ .Preferred }}{{ else }}{{ .First }}{{ end }}`, "Élodie"},
		{`{{ if .Preferred }}a{{ else if .School }}b{{ end }}`, "b"},
		{`{{ if .GradYear }}{{ .GradYear }}{{ else }}no year{{ end }}`, "no year"},
		{`{{ if .Extra.absent }}a{{ end }}`, ""},
		{`{{/* a note */}}a {{- " b" }}`, "a b"},
		{`plain`, "plain"},
	}
	for _, tt := range tests {
		if got := mustRender(t, tt.text, scope, d); got != tt.want {
			t.Errorf("%s = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestSlug(t *testing.T) {
	tests := []struct{ in, want string }{
		{"O'Brien-Núñez", "obriennunez"},
		{"O\u2019Brien-Nu\u0301n\u0303ez", "obriennunez"}, // curly apostrophe, separate accents
		{"Straße", "strasse"},
		{"Łukasz Ærøskøbing", "lukaszaeroskobing"},
		{"Đặng", "dang"},
		{"İpek Yıldız", "ipekyildiz"},
		{"Smith 3rd", "smith3rd"},
		{"李", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := slug(tt.in); got != tt.want {
			t.Errorf("slug(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSeparateAccentsCountAsOneCharacter(t *testing.T) {
	d := Data{Student: core.Student{First: "E\u0301lodie"}}
	if got := mustRender(t, `{{ .First | first 1 }}`, Scope{}, d); got != "É" {
		t.Errorf("got %q, want %q", got, "É")
	}
}

func TestParseRefuses(t *testing.T) {
	tests := []struct{ text, want string }{
		{`{{ .Frist }}`, "unknown field .Frist"},
		{`{{ if .First }}{{ else }}{{ .Frist }}{{ end }}`, "unknown field .Frist"},
		{`{{ .Preferred | default .Frist }}`, "unknown field .Frist"},
		{`{{ .Extra.locker }}`, "unknown field .Extra.locker"},
		{`{{ .Extra }}`, "needs one column name"},
		{`{{ .Extra.homeroom.x }}`, "needs one column name"},
		{`{{ .First.Foo }}`, "no fields of its own"},
		{`{{ .Username }}`, "not known yet"},
		{`{{ .First | title }}`, `unknown function "title"`},
		{`{{ printf "%9999999d" 1 }}`, `unknown function "printf"`},
		{`{{ .First | len }}`, `unknown function "len"`},
		{`{{ .First | _output }}`, `unknown function "_output"`},
		{`{{ range .First }}x{{ end }}`, "loops"},
		{`{{ range .First }}{{ break }}{{ end }}`, "loops"},
		{`{{ with .First }}x{{ end }}`, "loops"},
		{`{{ template "x" }}`, "other templates"},
		{`{{ block "x" . }}y{{ end }}`, "define and block"},
		{`{{ define "x" }}y{{ end }}`, "define and block"},
		{`{{ define "template" }}y{{ end }}`, "define and block"},
		{`{{ $x := .First }}`, "variables"},
		{`{{ . }}`, "only fields"},
		{`{{ $ }}`, "only fields"},
		{`{{ (.First).Foo }}`, "only fields"},
		{`{{ true }}`, "only fields"},
		{`{{ if eq .Grade "9" }}x{{ end }}`, "if can only"},
		{`{{ if .First | lower }}x{{ end }}`, "if can only"},
		{`{{ .First | max }}`, "wrong number of arguments"},
		{`{{ .First | max 1 2 }}`, "wrong number of arguments"},
		{`{{ lower }}`, "wrong number of arguments"},
		{`{{ .First | max 0 }}`, "whole number"},
		{`{{ .First | max -1 }}`, "whole number"},
		{`{{ .First | max 010 }}`, "whole number"},
		{`{{ .First | max 1.5 }}`, "whole number"},
		{`{{ .First | pad 1025 }}`, "whole number"},
		{`{{ .First | max "3" }}`, "whole number"},
		{`{{ .First | replace "" "x" }}`, "empty text"},
		{`{{ .First | replace .Last "x" }}`, "text in quotes"},
		{`{{ .First | default 7 }}`, "must be in quotes"},
		{`{{ .First | default lower }}`, "in brackets"},
		{`{{ .First | .Last }}`, "only a function"},
		{`{{ .First .Last }}`, ""},
		{`{{ .First`, "not valid"},
		{`{{ "abc }}`, "not valid"},
		{`{{ if .First }}x`, "not valid"},
		{`{{ }}`, "not valid"},
	}
	for _, tt := range tests {
		_, err := Parse(tt.text, Scope{Extra: []string{"homeroom"}})
		if err == nil {
			t.Errorf("Parse(%q) succeeded, want an error", tt.text)
		} else if !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Parse(%q) = %q, want it to contain %q", tt.text, err, tt.want)
		}
	}
}

func TestParseReportsEveryProblem(t *testing.T) {
	_, err := Parse(`{{ .Frist }}{{ .Last | title }}`, Scope{})
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok || len(joined.Unwrap()) != 2 {
		t.Errorf("got %v, want two problems", err)
	}
}

func TestParseErrorsDoNotRepeatFixedText(t *testing.T) {
	for _, text := range []string{
		`Hunter2{{ .Frist }}`,
		`{{ .First | default "Hunter2" "x" }}`,
		`{{ "Hunter2" "Hunter2" }}`,
		`{{ .First "Hunter2" }}`,
		`{{ .First | "Hunter2" }}`,
		`{{ "Hunter2"x }}`,
		`{{ "Hunter2 }}`,
		`{{ if "Hunter2" }}{{ end }}`,
	} {
		_, err := Parse(text, Scope{})
		if err == nil {
			t.Errorf("Parse(%q) succeeded, want an error", text)
		} else if strings.Contains(err.Error(), "Hunter2") {
			t.Errorf("Parse(%q) repeats fixed text: %v", text, err)
		}
	}
}

func TestPasswordParseErrorsDoNotRepeatNames(t *testing.T) {
	for _, text := range []string{
		`{{ Hunter2 }}`, `{{ .Hunter2 }}`, `{{ .Extra.Hunter2 }}`, `{{ .First | default Hunter2 }}`,
		`{{ .First.Hunter2 }}`, `{{ $Hunter2 }}`, `{{ .Last | Hunter2 }}`,
	} {
		_, err := Parse(text, Scope{Password: true})
		if err == nil {
			t.Errorf("Parse(%q) succeeded, want an error", text)
		} else if strings.Contains(err.Error(), "Hunter2") {
			t.Errorf("Parse(%q) repeats a name: %v", text, err)
		}
	}
}

func TestRenderRefusesMissingValues(t *testing.T) {
	scope := Scope{Username: true, Extra: []string{"homeroom"}}
	for _, field := range []string{
		"First", "Last", "Grade", "GradYear", "School", "StudentNumber", "Username", "Extra.homeroom",
	} {
		tm, err := Parse("{{ ."+field+" | lower }}", scope)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tm.Render(Data{})
		if err == nil || !strings.HasSuffix(err.Error(), "."+field) {
			t.Errorf("rendering a missing .%s gave the error %v", field, err)
		}
	}
	for _, field := range []string{"Middle", "Preferred"} {
		if got := mustRender(t, "{{ ."+field+" }}", scope, Data{}); got != "" {
			t.Errorf("blank .%s = %q", field, got)
		}
	}
}

func TestOutputLimit(t *testing.T) {
	d := Data{Student: core.Student{First: strings.Repeat("é", MaxOutput), Last: "a"}}
	if got := mustRender(t, `{{ .First }}`, Scope{}, d); got != d.Student.First {
		t.Error("output at the limit changed")
	}
	grow := ` | replace "a" "` + strings.Repeat("a", 1000) + `"`
	for _, text := range []string{
		`{{ .First }}x`,
		`{{ .First }}{{ .Last }}`,
		strings.Repeat("x", MaxOutput+1),
		`{{ .Last` + strings.Repeat(grow, 5) + ` | max 1 }}`,
	} {
		tm, err := Parse(text, Scope{})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := tm.Render(d); err != errTooLong || got != "" {
			t.Errorf("got %d bytes and the error %v, want only %v", len(got), err, errTooLong)
		}
	}
}

func TestRenderSecret(t *testing.T) {
	tm, err := Parse(`{{ .Last | lower }}-{{ .StudentNumber }}`, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := tm.RenderSecret(Data{Student: sampleStudent(t, "001001")})
	if err != nil {
		t.Fatal(err)
	}
	if secret.Reveal() != "smith-001001" {
		t.Error("the password was not rendered as expected")
	}
	if got := fmt.Sprint(secret); got != "[redacted]" {
		t.Errorf("the password prints as %q", got)
	}
	if secret, err := tm.RenderSecret(Data{}); err == nil || !secret.IsZero() {
		t.Error("a missing value did not stop the password")
	}
}

func TestPasswordTemplatesMustVary(t *testing.T) {
	tests := []struct {
		text string
		ok   bool
	}{
		{`{{ .StudentNumber }}`, true},
		{`word{{ .StudentNumber | last 4 }}`, true},
		{`{{ last 4 .StudentNumber }}`, true},
		{`{{ .Extra.homeroom | default .StudentNumber }}`, true},
		{`word{{ .Extra.homeroom }}`, false}, // the column can be blank
		{`{{ .Preferred | default .First }}`, true},
		{`{{ if .Preferred }}{{ .School }}{{ else }}{{ .Last }}{{ end }}`, true},
		{`{{ if .Preferred }}a{{ end }}{{ .Last }}`, true},
		{`word`, false},
		{`{{ "word" }}`, false},
		{`{{ "word" | upper }}`, false},
		{`{{ ("word") }}`, false},
		{`word{{ .Middle }}`, false},
		{`{{ .Middle | default "word" }}`, false},
		{`{{ .GradYear | default "word" }}`, false},
		{`{{ default "word" .GradYear }}`, false},
		{`{{ "word" | default .First }}`, false},
		{`{{ if .Preferred }}{{ .Last }}{{ else }}word{{ end }}`, false},
		{`{{ if .Preferred }}{{ .Last }}{{ end }}`, false},
	}
	for _, tt := range tests {
		_, err := Parse(tt.text, Scope{Extra: []string{"homeroom"}, Password: true})
		if (err == nil) != tt.ok {
			t.Errorf("Parse(%s) = %v, want accepted = %t", tt.text, err, tt.ok)
		}
		if err != nil && strings.Contains(err.Error(), "word{") {
			t.Errorf("Parse(%s) repeats the template: %v", tt.text, err)
		}
	}
}

func TestRenderSecretRefusesAnEmptyPassword(t *testing.T) {
	tm, err := Parse(`{{ .First | slug }}`, Scope{Password: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tm.RenderSecret(Data{Student: core.Student{First: "李"}}); err == nil {
		t.Error("an empty password was accepted")
	}
}

func TestRenderConcurrently(t *testing.T) {
	tm, err := Parse(specUsername1, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	d := Data{Student: sampleStudent(t, "001001")}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, err := tm.Render(d); err != nil || got != "30asmith" {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
	wg.Wait()
}

func FuzzTemplate(f *testing.F) {
	for _, text := range []string{
		specUsername1, specUsername2, specEmail, specOU, specGroup,
		`{{ .Preferred | default (.First | pad 9) }}`,
		`{{ if .Extra.homeroom }}{{ .School | replace " " "-" }}{{ else }}x{{ end }}`,
		`{{ range .First }}{{ break }}{{ end }}`,
		`{{ define "x" }}{{ end }}{{ template "x" . }}`,
		`{{ $x := .First }}{{ (.Last).Foo }}`,
	} {
		f.Add(text, "José", "O'Brien-Núñez", 2031)
	}
	f.Add(specUsername1, "\xff", "", -1)
	f.Fuzz(func(t *testing.T, text, first, last string, gradYear int) {
		_, _ = Parse(text, Scope{Username: true, Password: true}) // must not panic
		tm, err := Parse(text, Scope{Username: true, Extra: []string{"homeroom"}})
		if err != nil {
			return
		}
		got, err := tm.Render(Data{
			Student: core.Student{
				First: first, Last: last, School: last, GradYear: gradYear,
				Extra: map[string]string{"homeroom": first},
			},
			Username: last,
		})
		if err != nil {
			// Parse must have caught everything except missing or long values.
			if _, ok := err.(renderError); !ok {
				t.Errorf("Render(%q) = %v", text, err)
			}
			return
		}
		if n := utf8.RuneCountInString(got); n > MaxOutput {
			t.Errorf("Render(%q) gave %d characters", text, n)
		}
	})
}

func TestRenderUsernameNeedsLettersFromTheNamesItUses(t *testing.T) {
	tests := []struct {
		text                   string
		first, last, preferred string
		want, problem          string
	}{
		{"30{{ .First | initial }}{{ .Last | slug }}", "Mei", "Li", "", "30mli", ""},
		{"30{{ .First | initial }}{{ .Last | slug }}", "明", "李", "", "", ".First"},
		{"30{{ .First | initial }}{{ .Last | slug }}", "Mei", "李", "", "", ".Last"},
		{"30{{ .First | initial }}{{ .Last | slug }}", "Mei", "李 Li", "", "30mli", ""},
		{"30{{ .First | initial }}", "Mei", "李", "", "30m", ""},
		{"s{{ .StudentNumber }}", "明", "李", "", "s001", ""},
		// Only names that end up in the result count.
		{"{{ .Preferred | default .First | slug }}", "明", "李", "Ming", "ming", ""},
		{"{{ .Preferred | default .First | slug }}", "Ming", "Li", "明", "", ".Preferred"},
		{"{{ if .Preferred }}{{ .Preferred | slug }}{{ else }}{{ .First | slug }}{{ end }}", "明", "李", "Ming", "ming", ""},
		{"{{ if .Preferred }}{{ .StudentNumber }}{{ end }}", "Ming", "Li", "明", "001", ""},
		{"{{ .First | slug }}{{ .Preferred | slug }}", "Ming", "Li", "", "ming", ""},
	}
	for _, tt := range tests {
		tmpl, err := Parse(tt.text, Scope{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := tmpl.RenderUsername(Data{Student: core.Student{
			StudentNumber: "001", First: tt.first, Last: tt.last, Preferred: tt.preferred,
		}})
		if got != tt.want || (err == nil) != (tt.problem == "") || err != nil && !strings.HasPrefix(err.Error(), tt.problem+" ") {
			t.Errorf("%s for %q %q (%q) = %q, %v; want %q and a problem with %q",
				tt.text, tt.first, tt.last, tt.preferred, got, err, tt.want, tt.problem)
		}
	}
}

func TestNameKey(t *testing.T) {
	for _, same := range [][2]string{
		{"José", "JOSE"}, {"Jose\u0301", "José"}, {"O'Brien-Núñez", "obrien nunez"}, {"Weiß", "Weiss"}, {" Li ", "Li"},
	} {
		if NameKey(same[0]) != NameKey(same[1]) {
			t.Errorf("%q and %q have different keys", same[0], same[1])
		}
	}
	for _, different := range [][2]string{
		{"Smith", "Smyth"}, {"李", "王"}, {"李", "Li"}, {"李", ""}, {"राम", "रमा"}, {"रीता", "राता"},
	} {
		if NameKey(different[0]) == NameKey(different[1]) {
			t.Errorf("%q and %q have the same key", different[0], different[1])
		}
	}
}
