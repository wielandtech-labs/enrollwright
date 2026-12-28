// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// preset is a source section with only the required keys, on lines 1 to 6.
const preset = `source:
  type: mapped-csv
  preset: powerschool
  path: in
  after_import: delete
  file: students.csv
`

func presetMapping(t *testing.T, more string) *Mapping {
	t.Helper()
	settings, err := Parse(file, []byte(replaceSections(preset+more)))
	if err != nil {
		t.Fatal(err)
	}
	return settings.Source.Mapping
}

func TestPresetOverrides(t *testing.T) {
	if got := presetMapping(t, ""); !reflect.DeepEqual(got, powerSchool()) {
		t.Errorf("without overrides: got %+v", got)
	}

	want := powerSchool()
	want.Columns[FieldStudentNumber] = "State_StudentNumber"
	want.Columns[FieldGradYear] = "Grad"
	want.DateLayout = "1/2/2006"
	want.Statuses["2"], want.Statuses["4"] = core.StatusActive, core.StatusInactive
	want.Grades["-2"] = want.Grades["0"]
	want.ExitReasons = map[string]string{"W1": "graduated"}
	want.SchoolCodes = map[string]string{"300": "high"}
	want.Extra = map[string]string{"homeroom": "Home_Room"}
	want.Preset.AllowNoInactive = true
	got := presetMapping(t, `  allow_no_inactive: true
  date_format: MM/DD/YYYY
  columns: {student_number: State_StudentNumber, grad_year: Grad}
  values:
    status: {'2': active, '4': inactive}
    grade: {'-2': K}
    exit_reason: {W1: graduated}
    school_code: {'300': high}
  extra: {homeroom: Home_Room}
`)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v %+v\nwant %+v %+v", got, got.Preset, want, want.Preset)
	}
}

// The preset's codes say nothing about another column.
func TestPresetCodesAreForItsOwnColumns(t *testing.T) {
	want := powerSchool()
	want.Columns[FieldStatus], want.Columns[FieldGrade] = "District_Status", "District_Grade"
	want.Statuses, want.Grades = map[string]core.Status{"A": core.StatusActive}, nil
	want.Preset.SkipStatus, want.Preset.GraduateStatus, want.Preset.GraduateGrade = "", "", ""
	got := presetMapping(t, "  columns: {status: District_Status, grade: District_Grade}\n  values: {status: {A: active}}\n")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v %+v\nwant %+v %+v", got, got.Preset, want, want.Preset)
	}

	same := presetMapping(t, "  columns: {status: students.ENROLL_STATUS}\n")
	if !reflect.DeepEqual(same.Statuses, powerSchool().Statuses) || same.Preset.SkipStatus != "4" {
		t.Errorf("another spelling of the same column lost its codes: %+v", same)
	}
}

func TestPresetProblems(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		line       int
		key, want  string
	}{
		{"unknown preset", strings.Replace(preset, "powerschool", "skyward", 1), 3, "source.preset", "powerschool"},
		{"allowance without a preset", mapped + "  allow_no_inactive: true", 13, "source.allow_no_inactive", "only used with source.preset"},
		{"allowance that is not a switch", preset + "  allow_no_inactive: maybe", 7, "source.allow_no_inactive", "true or false"},
		{"unknown status", preset + "  values:\n    status: {'4': skip}", 8, "source.values.status.4", "active, inactive or pre_enrolled"},
		{"preset for OneRoster", oneRosterKey("identifier") + "\n  preset: powerschool", 6, "source.preset", "only for source type mapped-csv"},
	} {
		t.Run(tt.name, func(t *testing.T) { checkOne(t, tt.text, tt.line, tt.key, tt.want) })
	}
}

func TestTemplateNeedsOnlyTheDistrictsChoices(t *testing.T) {
	text, ok := Template(PresetPowerSchool)
	if _, other := Template("skyward"); !ok || other {
		t.Fatal("want a template for PowerSchool only")
	}
	var blank []string
	for _, p := range problemsOf(t, string(text)) {
		if !strings.Contains(p.Message, "has no value") {
			t.Errorf("not a blank setting: %s", p)
		}
		blank = append(blank, p.Key)
	}
	want := []string{
		"district.timezone", "source.path", "source.after_import", "targets",
		"username.templates", "email", "placement.mode", "placement.ou", "placement.managed_ous",
	}
	if !reflect.DeepEqual(blank, want) {
		t.Errorf("got  %q\nwant %q", blank, want)
	}

	filled := string(text)
	for key, value := range map[string]string{
		"timezone": "America/Detroit", "path": "in", "after_import": "delete", "targets": "[active_directory]",
		"templates": "['{{ .StudentNumber }}']", "email": "'{{ .Username }}@students.example.org'", "mode": "grade", "ou": "/Students", "managed_ous": "[/Students]",
	} {
		filled = regexp.MustCompile(`(?m)^( *`+key+`:) .*$`).ReplaceAllString(filled, "$1 "+strings.ReplaceAll(value, "$", "$$"))
	}
	settings, err := Parse(file, []byte(filled))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(settings.Source.Mapping, powerSchool()) {
		t.Errorf("the template changes the preset: %+v", settings.Source.Mapping)
	}

	// The commented-out settings must work too.
	uncommented := regexp.MustCompile(`(?m)^( *)# (( *)[a-z_]+:.*|( *)- .*)$`).ReplaceAllString(filled, "$1$2")
	uncommented = strings.Replace(uncommented, "after_import: delete", "after_import: archive", 1)
	uncommented = regexp.MustCompile(`(?m)^    - .*\n`).ReplaceAllString(uncommented, "")
	settings, err = Parse(file, []byte(uncommented))
	if err != nil {
		t.Fatalf("%v\n%s", err, uncommented)
	}
	if m := settings.Source.Mapping; len(m.Columns) != 11 || len(m.Extra) != 1 || len(m.ExitReasons) != 1 || !m.Preset.AllowNoInactive {
		t.Errorf("not every setting was tried: %+v", m)
	}
}
