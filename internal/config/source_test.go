// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// mapped is a source section with only the required keys, on lines 1 to 12.
const mapped = `source:
  type: mapped-csv
  path: in
  after_import: delete
  file: students.csv
  columns:
    student_number: Number
    status: Status
    first_name: First
    last_name: Last
    grade: Grade
    school_code: School
`

func TestMappingSettings(t *testing.T) {
	text := mapped + `    exit_reason: Status
  settle_for: 90s
  date_format: MM/DD/YYYY
  values:
    status: {0: active, '-1': pre_enrolled}
    grade: {'-1': PK, 99: 12}
    school_code: {'300': high}
    exit_reason: {'3': graduated}
  extra:
    homeroom: Home Room
groups:
  - name: '{{ .Extra.homeroom }}'
`
	settings, err := Parse(file, []byte(replaceSections(text)))
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := core.ParseGrade("PK")
	twelve, _ := core.ParseGrade("12")
	want := Source{
		Type: SourceMapped, Path: "in", SettleFor: 90 * time.Second, AfterImport: AfterImportDelete, File: "students.csv",
		Mapping: &Mapping{
			Columns: map[Field]string{
				FieldStudentNumber: "Number", FieldStatus: "Status", FieldFirstName: "First", FieldLastName: "Last",
				FieldGrade: "Grade", FieldSchoolCode: "School", FieldExitReason: "Status",
			},
			Extra:       map[string]string{"homeroom": "Home Room"},
			DateLayout:  "1/2/2006",
			Statuses:    map[string]core.Status{"0": core.StatusActive, "-1": core.StatusPreEnrolled},
			Grades:      map[string]core.Grade{"-1": pk, "99": twelve},
			SchoolCodes: map[string]string{"300": "high"},
			ExitReasons: map[string]string{"3": "graduated"},
		},
	}
	if !reflect.DeepEqual(settings.Source, want) {
		t.Errorf("got  %+v %+v\nwant %+v %+v", settings.Source, settings.Source.Mapping, want, want.Mapping)
	}
}

// Each case is added after line 12 of mapped, and must give exactly one problem.
func TestMappingProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		line int
		key  string
		want string
	}{
		{"unknown field", "    birth_date: DOB", 13, "source.columns.birth_date", "allowed here: student_number"},
		{"spaces around a column", "    exit_date: ' Exit '", 13, "source.columns.exit_date", "column's name"},
		{"short wait", "  settle_for: 9s", 13, "source.settle_for", "10s to 3600s"},
		{"long wait", "  settle_for: 3601s", 13, "source.settle_for", "10s to 3600s"},
		{"date format", "  date_format: MM/DD/YY", 13, "source.date_format", "MM/DD/YYYY"},
		{"unknown status", "  values:\n    status: {'0': enrolled}", 14, "source.values.status.0", "active, inactive or pre_enrolled"},
		{"unknown grade", "  values:\n    grade: {'14': 13}", 14, "source.values.grade.14", "PK, K or 1 to 12"},
		{"blank value", "  values:\n    status: {'': active}", 14, `source.values.status.""`, "as it appears in the file"},
		{"repeated value", "  values:\n    status:\n      '0': active\n      0: inactive", 16, "source.values.status.0", "already set on line 15"},
		{"values as a list", "  values:\n    status: [active]", 14, "source.values.status", "value: meaning"},
		{"values without a column", "  values:\n    exit_reason: {G1: graduated}", 14, "source.values.exit_reason", "source.columns.exit_reason"},
		{"values for a name", "  values:\n    first_name: {A: B}", 14, "source.values.first_name", "allowed here: status"},
		{"extra name", "  extra:\n    home-room: Room", 14, "source.extra.home-room", "letters, digits and _"},
		{"extra password", "  extra:\n    web_password: Web_Password", 14, "source.extra.web_password", "credentials are not allowed"},
		{"archive path with delete", "  archive_path: old", 13, "source.archive_path", "only used with"},
		{"unmapped extra in a template", "groups:\n  - name: '{{ .Extra.homeroom }}'", 14, "groups[0].name", "not a mapped extra column"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkOne(t, mapped+tt.text, tt.line, tt.key, tt.want)
		})
	}
}

func TestSourceProblems(t *testing.T) {
	const oneRoster = "source:\n  type: oneroster-csv\n  path: in\n  student_key: identifier\n"
	tests := []struct {
		name string
		text string
		line int
		key  string
		want string
	}{
		{"no choice of what happens to files", oneRoster, 2, "source.after_import", "delete or archive"},
		{"keep files", oneRoster + "  after_import: keep", 5, "source.after_import", "delete or archive"},
		{"no archive", oneRoster + "  after_import: archive", 2, "source.archive_path", "required"},
		{"archive in the same folder", oneRoster + "  after_import: archive\n  archive_path: ./in/", 6, "source.archive_path", "same folder"},
		{"mapping for OneRoster", oneRoster + "  after_import: delete\n  extra: {a: b}", 6, "source.extra", "only for source type mapped-csv"},
		{"no student key", strings.Replace(oneRoster, "  student_key: identifier\n", "", 1) + "  after_import: delete", 2, "source.student_key", "required"},
		{"unknown student key", oneRosterKey("email"), 2, "source.student_key", "userIds:SIS"},
		{"ID without a type", oneRosterKey("userIds"), 2, "source.student_key", "userIds:SIS"},
		{"ID with a blank type", oneRosterKey("'userIds:'"), 2, "source.student_key", "userIds:SIS"},
		{"ID with an impossible type", oneRosterKey("'userIds:{SIS}'"), 2, "source.student_key", "userIds:SIS"},
		{"OneRoster status", oneRoster + "  after_import: delete\n  values:\n    status: {a: active}", 7, "source.values.status", "allowed here: grade, school_code"},
		{"student key for a mapping", mapped + "  student_key: identifier", 13, "source.student_key", "source.columns.student_number"},
		{"no file", strings.Replace(mapped, "  file: students.csv\n", "", 1), 2, "source.file", "required"},
		{"file in a folder", strings.Replace(mapped, "students.csv", "old/students.csv", 1), 5, "source.file", "without a folder"},
		{"file with a range", strings.Replace(mapped, "students.csv", "'[a-z].csv'", 1), 5, "source.file", "without a folder"},
		{"no grade column", strings.Replace(mapped, "    grade: Grade\n", "", 1), 7, "source.columns.grade", "required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkOne(t, tt.text, tt.line, tt.key, tt.want)
		})
	}
}

func oneRosterKey(key string) string {
	return "source:\n  student_key: " + key + "\n  type: oneroster-csv\n  path: in\n  after_import: delete"
}

func TestOneRosterSettings(t *testing.T) {
	tk, _ := core.ParseGrade("PK")
	for key, want := range map[string]StudentKey{
		"identifier": {Column: KeyIdentifier}, "sourcedId": {Column: KeySourcedID},
		"userIds:SIS": {Column: KeyUserIDs, Type: "SIS"}, "'userIds:State ID'": {Column: KeyUserIDs, Type: "State ID"},
	} {
		text := oneRosterKey(key) + "\n  values:\n    grade: {TK: PK}\n    school_code: {'260000100001': high}"
		settings, err := Parse(file, []byte(replaceSections(text)))
		if err != nil {
			t.Fatal(err)
		}
		if got := settings.Source.OneRoster; !reflect.DeepEqual(got, &OneRoster{
			StudentKey: want, Grades: map[string]core.Grade{"TK": tk}, SchoolCodes: map[string]string{"260000100001": "high"},
		}) {
			t.Errorf("%s: got %+v", key, got)
		}
	}
}

func checkOne(t *testing.T, text string, line int, key, want string) {
	t.Helper()
	problems := problemsOf(t, replaceSections(text))
	if len(problems) != 1 {
		t.Fatalf("got %d problems, want 1:\n%v", len(problems), problems)
	}
	if p := problems[0]; p.Line != line || p.Key != key || !strings.Contains(p.Message, want) {
		t.Errorf("got  %s\nwant line %d, %s: ...%s...", p, line, key, want)
	}
}

func TestSpecMappingExampleIsValid(t *testing.T) {
	spec := readFile(t, "../../docs/SPEC.md")
	_, rest, _ := strings.Cut(spec, "\n### Column mapping\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	block, _, found := strings.Cut(rest, "```\n")
	if !found {
		t.Fatal("no example found under Column mapping in docs/SPEC.md")
	}
	if problems := problemsOf(t, replaceSections(block)); problems != nil {
		t.Error(problems)
	}
}
