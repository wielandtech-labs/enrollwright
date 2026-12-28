// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
)

// powerSchool reads the preset the way a district gets it, from settings.
func powerSchool(t *testing.T, more string) *config.Mapping {
	t.Helper()
	settings, err := config.Parse("e.yaml", []byte(`district: {timezone: America/Detroit}
targets: [google]
google: {customer_id: C0test, group_domain: students.example.org}
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students, managed_ous: [/Students]}
source:
  type: mapped-csv
  preset: powerschool
  path: in
  file: students.csv
  after_import: delete
`+more))
	if err != nil {
		t.Fatal(err)
	}
	return settings.Source.Mapping
}

const (
	psHeader = "Student_Number,Enroll_Status,First_Name,Middle_Name,Last_Name,Grade_Level,SchoolID,ExitDate,ExitCode\n"
	psGone   = "9,2,Mei,,Li,5,100,,T1\n" // most tests need one inactive student
)

func TestPowerSchoolStatusCodes(t *testing.T) {
	for code, want := range map[string]struct {
		status core.Status
		reason string
	}{
		"0":  {core.StatusActive, "X"},
		"-1": {core.StatusPreEnrolled, "X"},
		"-2": {core.StatusInactive, "X"},
		"1":  {core.StatusInactive, "X"},
		"2":  {core.StatusInactive, "X"},
		"3":  {core.StatusInactive, "graduated"},
	} {
		students, leftOut, err := Parse([]byte(psHeader+"1,"+code+",A,,B,12,300,,X\n"+psGone), powerSchool(t, ""))
		if err != nil {
			t.Errorf("status %s: %v", code, err)
			continue
		}
		if s := students[0]; s.Status != want.status || s.ExitReason != want.reason || leftOut != 0 {
			t.Errorf("status %s: got %s, %q, %d left out", code, s.Status, s.ExitReason, leftOut)
		}
	}
	for _, code := range []string{"-3", "5", "00", "Zebra"} {
		_, _, err := Parse([]byte(psHeader+"1,"+code+",A,,B,12,300,,\n"+psGone), powerSchool(t, ""))
		if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), "row 2, column Enroll_Status: unknown status") {
			t.Errorf("status %s: %v", code, err)
		}
	}
}

func TestPowerSchoolLeavesOutHistoricalRows(t *testing.T) {
	// Such a row may repeat a number or lack fields, and must not matter.
	text := []byte(psHeader + "1,0,A,,B,9,300,,\n1,4,,,,,,,\n ,4 ,,,,77,,x,\n" + psGone)
	students, leftOut, err := Parse(text, powerSchool(t, ""))
	if err != nil || len(students) != 2 || leftOut != 2 {
		t.Errorf("got %d students, %d left out, %v", len(students), leftOut, err)
	}
	// Cut-off rows are still noticed.
	if _, _, err := Parse(append(text, "2,4,A"...), powerSchool(t, "")); err == nil {
		t.Error("a cut-off historical row was accepted")
	}
	// Historical rows don't show that the export has inactive students.
	_, _, err = Parse([]byte(psHeader+"1,0,A,,B,9,300,,\n2,4,A,,B,9,300,,\n"), powerSchool(t, ""))
	if r := rejection(t, err); !strings.Contains(r.Error(), "no inactive students") {
		t.Error(err)
	}
}

func TestPowerSchoolOtherStatusColumn(t *testing.T) {
	m := powerSchool(t, "  columns: {status: Other}\n  values: {status: {A: active, I: inactive}}\n")
	header := strings.Replace(psHeader, "Enroll_Status", "Other", 1)
	for _, code := range []string{"3", "4"} {
		_, _, err := Parse([]byte(header+"1,"+code+",A,,B,9,300,,\n2,I,A,,B,9,300,,\n"), m)
		if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), "row 2, column Other: unknown status") {
			t.Errorf("%s: %v", code, err)
		}
	}
	_, _, err := Parse([]byte(psHeader+"1,4,A,,B,9,300,,\n"), powerSchool(t, ""))
	if r := rejection(t, err); !strings.Contains(r.Error(), "only historical students") {
		t.Error(err)
	}
}

func TestPowerSchoolGrades(t *testing.T) {
	for code, want := range map[string]string{"-2": "PK", "-1": "PK", "0": "K", "1": "1", "9": "9", "12": "12"} {
		students, _, err := Parse([]byte(psHeader+"1,0,A,,B,"+code+",300,,\n"+psGone), powerSchool(t, ""))
		if err != nil || students[0].Grade != grade(want) {
			t.Errorf("grade %s: %+v, %v", code, students, err)
		}
	}
	for _, row := range []string{"1,0,A,,B,-3,300,,\n", "1,0,A,,B,13,300,,\n", "1,0,A,,B,99,300,,\n", "1,2,A,,B,99,300,,\n", "1,3,A,,B,98,999999,,\n"} {
		_, _, err := Parse([]byte(psHeader+row+psGone), powerSchool(t, ""))
		if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), "row 2, column Grade_Level: unknown grade") {
			t.Errorf("%s: %v", row, err)
		}
	}
	students, _, err := Parse([]byte(psHeader+"1,3,A,,B,99,999999,2027-06-04,G1\n"), powerSchool(t, ""))
	if err != nil || students[0].Grade != grade("12") || students[0].ExitReason != "graduated" {
		t.Errorf("graduate: %+v, %v", students, err)
	}
}

func TestPowerSchoolHeaders(t *testing.T) {
	rows := "1,0,A,,B,9,300,,\n" + psGone
	for name, header := range map[string]string{
		"prefix":     "STUDENTS." + strings.ReplaceAll(strings.TrimSpace(psHeader), ",", ",STUDENTS.") + "\n",
		"lower case": strings.ToLower(psHeader),
		"mixed":      strings.Replace(strings.ToUpper(psHeader), "SCHOOLID", "Students.schoolid", 1),
	} {
		if students, _, err := Parse([]byte(header+rows), powerSchool(t, "")); err != nil || len(students) != 2 || students[0].School != "300" {
			t.Errorf("%s: %+v, %v", name, students, err)
		}
	}

	// The same column in two spellings is ambiguous.
	_, _, err := Parse([]byte(strings.Replace(psHeader, "ExitCode", "students.grade_level", 1)+rows), powerSchool(t, "  columns: {exit_reason: SchoolID}\n"))
	if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), "column Grade_Level: this column is in the header more than once") {
		t.Error(err)
	}
	_, _, err = Parse([]byte(strings.Replace(psHeader, "ExitCode", "Other", 1)+rows), powerSchool(t, ""))
	if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), "row 1, column ExitCode: this column is missing") {
		t.Error(err)
	}
	// Without a preset, headers must match exactly.
	if _, _, err := Parse([]byte(strings.ToLower(header)+goodRow), testMapping()); err == nil {
		t.Error("a custom mapping accepted headers in another letter case")
	}
}

func TestPowerSchoolNeedsInactiveStudents(t *testing.T) {
	text := []byte(psHeader + "1,0,A,,B,9,300,,\n2,-1,C,,D,0,100,,\n")
	_, _, err := Parse(text, powerSchool(t, ""))
	if r := rejection(t, err); !strings.Contains(r.Error(), "source.allow_no_inactive: true") {
		t.Error(err)
	}
	if students, _, err := Parse(text, powerSchool(t, "  allow_no_inactive: true\n")); err != nil || len(students) != 2 {
		t.Errorf("%+v, %v", students, err)
	}
}

func TestPowerSchoolOverrides(t *testing.T) {
	m := powerSchool(t, `  date_format: MM/DD/YYYY
  columns: {school_code: students.CAMPUS}
  values:
    status: {'4': inactive, '5': inactive, '2': active}
    grade: {'99': 11, '-1': K}
    exit_reason: {G2: certificate, T9: graduated}
  extra: {homeroom: Home_Room}
`)
	text := strings.Replace(psHeader, "SchoolID", "Campus", 1)
	text = strings.Replace(text, "ExitCode", "ExitCode,STUDENTS.HOME_ROOM", 1) +
		"1,4,A,,B,99,x,6/4/2027,T1,r1\n2,5,A,,B,-1,x,,T9,\n3,2,A,,B,9,x,,,\n4,3,A,,B,99,x,,G2,\n5,3,A,,B,12,x,,G1,\n"
	students, leftOut, err := Parse([]byte(text), m)
	if err != nil || leftOut != 0 || len(students) != 5 {
		t.Fatalf("%+v, %d, %v", students, leftOut, err)
	}
	type row struct{ status, grade, reason string }
	want := []row{{"inactive", "11", "T1"}, {"inactive", "K", "graduated"}, {"active", "9", ""}, {"inactive", "11", "certificate"}, {"inactive", "12", "graduated"}}
	for i, s := range students {
		if got := (row{string(s.Status), s.Grade.String(), s.ExitReason}); got != want[i] || s.School != "x" {
			t.Errorf("row %d: got %+v, want %+v", i, got, want[i])
		}
	}
	if s := students[0]; s.Extra["homeroom"] != "r1" || s.ExitDate == nil {
		t.Errorf("got %+v", s)
	}

	// A graduate whose status the settings make active has not left.
	students, _, err = Parse([]byte(psHeader+"1,3,A,,B,12,300,,G1\n"+psGone), powerSchool(t, "  values: {status: {'3': active}}\n"))
	if err != nil || students[0].ExitReason != "G1" {
		t.Errorf("%+v, %v", students, err)
	}
}

// Both layouts are made from the same students. PowerSchool's has no preferred
// name and no graduation year.
func TestPowerSchoolMatchesMappedFormat(t *testing.T) {
	students := generated(t, 500)
	students[0].Status, students[0].ExitReason, students[0].Grade = core.StatusInactive, "graduated", grade("12")
	mapped, _, err := Parse(export(t, students, devdata.FormatMapped, devdata.FaultNone), mappedColumns())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[core.Status]bool{}
	for i := range mapped {
		mapped[i].Preferred, mapped[i].GradYear = "", 0
		seen[mapped[i].Status] = true
	}
	if len(seen) != 3 {
		t.Fatalf("the made-up district has only these statuses: %v", seen)
	}
	got, _, err := Parse(export(t, students, devdata.FormatPowerSchool, devdata.FaultNone), powerSchool(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, mapped) {
		t.Error("the two formats give different students")
	}
}

func TestPowerSchoolSampleFiles(t *testing.T) {
	for name, active := range map[string]int{"01-spring.csv": 10, "02-transfers.csv": 10, "03-after-rollover.csv": 10} {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "powerschool", name))
		if err != nil {
			t.Fatal(err)
		}
		students, _, err := Parse(data, powerSchool(t, ""))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		got := 0
		for _, s := range students {
			if s.Status == core.StatusActive {
				got++
			}
		}
		if got != active {
			t.Errorf("%s: %d active, want %d", name, got, active)
		}
	}
}
