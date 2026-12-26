// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"bytes"
	"encoding/csv"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

var formats = []Format{FormatMapped, FormatPowerSchool, FormatOneRoster11, FormatOneRoster12}

func mustStudents(t *testing.T, n int, seed uint64) []core.Student {
	t.Helper()
	students, err := Students(n, seed)
	if err != nil {
		t.Fatal(err)
	}
	return students
}

func mustExport(t *testing.T, students []core.Student, format Format, fault Fault) map[string][]byte {
	t.Helper()
	files, err := Export(students, format, fault)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string][]byte{}
	for _, f := range files {
		byName[f.Name] = f.Data
	}
	return byName
}

func studentFile(format Format) string {
	if format == FormatOneRoster11 || format == FormatOneRoster12 {
		return "users.csv"
	}
	return "students.csv"
}

func parse(t *testing.T, data []byte) [][]string {
	t.Helper()
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// column returns one column of a file, without its header.
func column(t *testing.T, rows [][]string, name string) []string {
	t.Helper()
	i := slices.Index(rows[0], name)
	if i < 0 {
		t.Fatalf("no column %s in %v", name, rows[0])
	}
	var values []string
	for _, row := range rows[1:] {
		values = append(values, row[i])
	}
	return values
}

func TestStudentsAreValid(t *testing.T) {
	for _, n := range []int{MinStudents, 51, 500, 10_000} {
		for seed := range uint64(5) {
			students := mustStudents(t, n, seed)
			if len(students) != n {
				t.Errorf("got %d students, want %d", len(students), n)
			}
			checkDay(t, students)
			statuses := map[core.Status]int{}
			for _, s := range students {
				statuses[s.Status]++
			}
			if len(statuses) != 3 {
				t.Errorf("n=%d seed=%d: statuses = %v, want all three", n, seed, statuses)
			}
		}
	}
}

// checkDay checks what must hold for any list of students.
func checkDay(t *testing.T, students []core.Student) {
	t.Helper()
	numbers := map[string]bool{}
	for _, s := range students {
		if err := s.Validate(); err != nil {
			t.Fatalf("%s: %v", s.StudentNumber, err)
		}
		if numbers[s.StudentNumber] {
			t.Fatalf("%s is used twice", s.StudentNumber)
		}
		numbers[s.StudentNumber] = true
		if len(s.StudentNumber) != 6 || s.GradYear == 0 {
			t.Fatalf("%s: bad number or graduation year %d", s.StudentNumber, s.GradYear)
		}
		if schools := schoolsFor(s.Grade); !slices.Contains(schools[:], s.School) {
			t.Fatalf("%s: grade %s is not taught at school %s", s.StudentNumber, s.Grade, s.School)
		}
		if (s.Status == core.StatusInactive) != (s.ExitDate != nil && s.ExitReason != "") {
			t.Fatalf("%s: exit date or reason does not fit status %s", s.StudentNumber, s.Status)
		}
	}
}

func TestSizeLimits(t *testing.T) {
	for _, n := range []int{-1, 0, MinStudents - 1, MaxStudents + 1} {
		if _, err := Students(n, 1); err == nil {
			t.Errorf("Students(%d) gave no error", n)
		}
		if _, err := Timeline(n, 1); err == nil {
			t.Errorf("Timeline(%d) gave no error", n)
		}
	}
	checkDay(t, mustStudents(t, MaxStudents, 1))
}

func TestHardNames(t *testing.T) {
	// The smallest district has them all, so every larger one does too.
	var active []core.Student
	for _, s := range mustStudents(t, MinStudents, 7) {
		if s.Status == core.StatusActive {
			active = append(active, s)
		}
	}
	lasts := map[string]map[string]bool{}
	for _, s := range active {
		if lasts[s.Last] == nil {
			lasts[s.Last] = map[string]bool{}
		}
		lasts[s.Last][s.First] = true
	}
	alexes := 0
	for _, s := range active {
		if s.First == "Alex" && s.Last == "Smith" && s.Grade == grade9 {
			alexes++
		}
	}
	if alexes < sharedNames {
		t.Errorf("%d students share a name and grade, want %d", alexes, sharedNames)
	}

	cases := map[string]func(core.Student) bool{
		// A last name this rare is a family, not a coincidence.
		"siblings":               func(s core.Student) bool { return s.Last == "Lindqvist-Moreau" && len(lasts[s.Last]) == 2 },
		"hyphen in first name":   func(s core.Student) bool { return strings.Contains(s.First, "-") },
		"hyphen in last name":    func(s core.Student) bool { return strings.Contains(s.Last, "-") },
		"apostrophe":             func(s core.Student) bool { return strings.Contains(s.Last, "'") },
		"typographic apostrophe": func(s core.Student) bool { return strings.Contains(s.Last, "’") },
		"accent":                 func(s core.Student) bool { return strings.ContainsAny(s.First, "éë") },
		"letter with no accent":  func(s core.Student) bool { return strings.ContainsAny(s.First, "Łø") },
		"one-letter first name":  func(s core.Student) bool { return utf8.RuneCountInString(s.First) == 1 },
		"one-letter last name":   func(s core.Student) bool { return utf8.RuneCountInString(s.Last) == 1 },
		"very long name":         func(s core.Student) bool { return len(s.First) > 20 && len(s.Last) > 40 },
		"space in name":          func(s core.Student) bool { return strings.Contains(s.Last, " ") },
		"missing middle name":    func(s core.Student) bool { return s.Middle == "" },
		"preferred name":         func(s core.Student) bool { return s.Preferred != "" },
	}
	for name, is := range cases {
		if !slices.ContainsFunc(active, is) {
			t.Errorf("no student has the hard case %q", name)
		}
	}
}

func TestSameSeedSameBytes(t *testing.T) {
	for _, format := range formats {
		a := mustExport(t, mustStudents(t, 500, 42), format, FaultNone)
		b := mustExport(t, mustStudents(t, 500, 42), format, FaultNone)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: one seed gave two different exports", format)
		}
		c := mustExport(t, mustStudents(t, 500, 43), format, FaultNone)
		if reflect.DeepEqual(a, c) {
			t.Errorf("%s: two seeds gave the same export", format)
		}
	}
}

func TestGenerationIsFast(t *testing.T) {
	for _, format := range formats {
		start := time.Now()
		mustExport(t, mustStudents(t, 10_000, 1), format, FaultNone)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: 10,000 students took %s, want under 5s", format, took)
		}
	}
}

func TestPowerSchoolExport(t *testing.T) {
	sample, err := os.ReadFile("../../testdata/powerschool/01-spring.csv")
	if err != nil {
		t.Fatal(err)
	}
	exit := date(2027, time.June, 4)
	base := core.Student{StudentNumber: "001234", Status: core.StatusActive, First: "A", Last: "B", Grade: grade9, School: "300"}
	with := func(change func(*core.Student)) core.Student {
		s := base
		change(&s)
		return s
	}
	students := []core.Student{
		base,
		with(func(s *core.Student) { s.Status, s.Grade = core.StatusPreEnrolled, gradePK }),
		with(func(s *core.Student) { s.Grade = gradeK }),
		with(func(s *core.Student) { withdraw(s, exit) }),
		with(func(s *core.Student) {
			withdraw(s, exit)
			s.ExitReason = reasonGraduated
		}),
	}
	data := mustExport(t, students, FormatPowerSchool, FaultNone)["students.csv"]
	header, _, _ := strings.Cut(string(sample), "\r\n")
	want := header + "\r\n" +
		"001234,0,A,,B,9,300,,\r\n" +
		"001234,-1,A,,B,-1,300,,\r\n" +
		"001234,0,A,,B,0,300,,\r\n" +
		"001234,2,A,,B,9,300,2027-06-04,T1\r\n" +
		"001234,3,A,,B,9,300,2027-06-04,G1\r\n"
	if string(data) != want {
		t.Errorf("got\n%s\nwant\n%s", data, want)
	}
}

func TestMappedExportHoldsEveryField(t *testing.T) {
	students := mustStudents(t, 500, 3)
	rows := parse(t, mustExport(t, students, FormatMapped, FaultNone)["students.csv"])
	if len(rows) != len(students)+1 {
		t.Fatalf("got %d rows, want %d", len(rows), len(students)+1)
	}
	for i, s := range students {
		grade, err := core.ParseGrade(rows[i+1][6])
		if err != nil || grade != s.Grade {
			t.Fatalf("row %d: grade does not read back", i+1)
		}
	}
	for name, get := range map[string]func(core.Student) string{
		"student_number":       func(s core.Student) string { return s.StudentNumber },
		"status":               func(s core.Student) string { return string(s.Status) },
		"first_name":           func(s core.Student) string { return s.First },
		"middle_name":          func(s core.Student) string { return s.Middle },
		"last_name":            func(s core.Student) string { return s.Last },
		"preferred_first_name": func(s core.Student) string { return s.Preferred },
		"school_code":          func(s core.Student) string { return s.School },
		"exit_reason":          func(s core.Student) string { return s.ExitReason },
		"exit_date":            exitDate,
	} {
		for i, value := range column(t, rows, name) {
			if value != get(students[i]) {
				t.Fatalf("row %d: %s = %q, want %q", i+1, name, value, get(students[i]))
			}
		}
	}
}

func TestOneRosterExport(t *testing.T) {
	students := mustStudents(t, 500, 3)
	active := onlyActive(students)
	for format, version := range map[Format]string{FormatOneRoster11: "1.1", FormatOneRoster12: "1.2"} {
		files := mustExport(t, students, format, FaultNone)
		manifest := map[string]string{}
		for _, row := range parse(t, files["manifest.csv"]) {
			manifest[row[0]] = row[1]
		}
		if manifest["oneroster.version"] != version {
			t.Errorf("%s: manifest version = %q", format, manifest["oneroster.version"])
		}
		for name, mode := range manifest {
			file, isFile := strings.CutPrefix(name, "file.")
			if _, present := files[file+".csv"]; isFile && present != (mode == "bulk") {
				t.Errorf("%s: %s is %q, but present is %v", format, name, mode, present)
			}
		}

		orgs := column(t, parse(t, files["orgs.csv"]), "sourcedId")
		users := parse(t, files["users.csv"])
		numbers, codes := column(t, users, "identifier"), column(t, users, "grades")
		if len(numbers) != len(active) {
			t.Fatalf("%s: %d users, want the %d active students", format, len(numbers), len(active))
		}
		for i, s := range active {
			grade, err := core.ParseGrade(codes[i])
			if err != nil || grade != s.Grade || numbers[i] != s.StudentNumber {
				t.Fatalf("%s: user %d does not match student %s", format, i, s.StudentNumber)
			}
		}
		schoolRows, schoolColumn := users, "orgSourcedIds"
		if format == FormatOneRoster12 {
			schoolRows, schoolColumn = parse(t, files["roles.csv"]), "orgSourcedId"
			if !slices.Equal(column(t, schoolRows, "userSourcedId"), column(t, users, "sourcedId")) {
				t.Errorf("%s: roles do not match users", format)
			}
		}
		for i, org := range column(t, schoolRows, schoolColumn) {
			if org != orgID(active[i].School) || !slices.Contains(orgs, org) {
				t.Fatalf("%s: student %s has the wrong school %s", format, active[i].StudentNumber, org)
			}
		}
	}
}

func TestEmailsUseExampleDomains(t *testing.T) {
	students := mustStudents(t, 500, 1)
	for _, format := range formats {
		found := 0
		for name, data := range mustExport(t, students, format, FaultNone) {
			for _, row := range parse(t, data) {
				for _, cell := range row {
					_, domain, isEmail := strings.Cut(cell, "@")
					if !isEmail {
						continue
					}
					found++
					if domain != "students.example.org" {
						t.Fatalf("%s %s: email domain %s", format, name, domain)
					}
				}
			}
		}
		if wantEmails := studentFile(format) == "users.csv"; wantEmails != (found > 0) {
			t.Errorf("%s: found %d emails", format, found)
		}
	}
}

func TestFaults(t *testing.T) {
	students := mustStudents(t, 500, 1)
	before := slices.Clone(students)
	for _, format := range formats {
		file := studentFile(format)
		good := mustExport(t, students, format, FaultNone)
		goodRows := parse(t, good[file])
		for _, fault := range Faults() {
			t.Run(string(format)+"/"+string(fault), func(t *testing.T) {
				files := mustExport(t, students, format, fault)
				if len(files) != len(good) {
					t.Errorf("got %d files, want %d", len(files), len(good))
				}
				data := files[file]
				switch fault {
				case FaultEmpty:
					if len(data) != 0 {
						t.Errorf("%d bytes, want none", len(data))
					}
				case FaultTruncated:
					if !bytes.HasPrefix(good[file], data) || len(data) == len(good[file]) {
						t.Error("is not the start of the good file")
					}
					if _, err := csv.NewReader(bytes.NewReader(data)).ReadAll(); err == nil {
						t.Error("every row is still complete")
					}
				case FaultDuplicateID:
					rows := parse(t, data)
					if len(rows) != len(goodRows) || rows[1][0] != rows[2][0] {
						t.Error("the first two students do not share an ID")
					}
				case FaultRenamedHeader:
					rows := parse(t, data)
					if slices.Contains(rows[0], goodRows[0][0]) || !reflect.DeepEqual(rows[1:], goodRows[1:]) {
						t.Error("want only the ID column renamed")
					}
				case FaultHalfMissing:
					if got, want := len(parse(t, data))-1, len(goodRows)/2; got != want {
						t.Errorf("%d students left, want %d", got, want)
					}
				default:
					t.Error("this fault has no check")
				}
			})
		}
	}
	if !reflect.DeepEqual(students, before) {
		t.Error("Export changed the students")
	}
}

func TestExportRefusesUnknownInput(t *testing.T) {
	students := mustStudents(t, MinStudents, 1)
	if _, err := Export(students, "nonsense", FaultNone); err == nil {
		t.Error("an unknown format gave no error")
	}
	if _, err := Export(students, FormatMapped, "nonsense"); err == nil {
		t.Error("an unknown fault gave no error")
	}
	if _, err := Export(students[:1], FormatMapped, FaultDuplicateID); err == nil {
		t.Error("a fault with one student gave no error")
	}
}
