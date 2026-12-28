// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Format is the layout of an export.
type Format string

// The known formats.
const (
	// FormatMapped has one column for each field of the student record.
	FormatMapped Format = "mapped"
	// FormatPowerSchool has the columns and codes used in testdata/powerschool.
	// It has no preferred name and no graduation year.
	FormatPowerSchool Format = "powerschool"
	// FormatOneRoster11 and FormatOneRoster12 are OneRoster bulk exports. They
	// hold active students only, because the standard has no way to mark a
	// student as withdrawn or pre-enrolled in a bulk file.
	FormatOneRoster11 Format = "oneroster-1.1"
	FormatOneRoster12 Format = "oneroster-1.2"
)

// Fault is a way for an export to be broken.
type Fault string

// The known faults. Each one breaks the file that lists the students.
const (
	FaultNone          Fault = ""
	FaultEmpty         Fault = "empty"          // the file has no content at all
	FaultTruncated     Fault = "truncated"      // the file ends in the middle of a row
	FaultDuplicateID   Fault = "duplicate-id"   // two students have one number
	FaultRenamedHeader Fault = "renamed-header" // the ID column has another name
	FaultHalfMissing   Fault = "half-missing"   // every second student is gone
)

// Faults returns every fault, without FaultNone.
func Faults() []Fault {
	return []Fault{FaultEmpty, FaultTruncated, FaultDuplicateID, FaultRenamedHeader, FaultHalfMissing}
}

// File is one file of an export.
type File struct {
	Name string
	Data []byte
}

// table is a CSV file before it is written out.
type table struct {
	name string
	rows [][]string // the first row is the header
}

// Export writes the students in a format, with a fault if one is given. It
// does not change the students.
func Export(students []core.Student, format Format, fault Fault) ([]File, error) {
	if fault != FaultNone && !slices.Contains(Faults(), fault) {
		return nil, errors.New("unknown fault")
	}

	var layout func([]core.Student) []table
	switch format {
	case FormatMapped:
		layout = mappedTables
	case FormatPowerSchool:
		layout = powerSchoolTables
	case FormatOneRoster11:
		layout = oneRoster11Tables
	case FormatOneRoster12:
		layout = oneRoster12Tables
	default:
		return nil, errors.New("unknown format")
	}
	if format == FormatOneRoster11 || format == FormatOneRoster12 {
		students = onlyActive(students)
	}
	if fault != FaultNone && len(students) < 2 {
		return nil, errors.New("a broken export needs at least two students")
	}

	switch fault {
	case FaultDuplicateID:
		students = slices.Clone(students)
		students[1].StudentNumber = students[0].StudentNumber
	case FaultHalfMissing:
		var kept []core.Student
		for i := 0; i < len(students); i += 2 {
			kept = append(kept, students[i])
		}
		students = kept
	}

	// The first table is the one that lists the students.
	tables := layout(students)
	if fault == FaultRenamedHeader {
		tables[0].rows[0][0] = "Renamed_Column"
	}
	files := make([]File, len(tables))
	for i, t := range tables {
		data, err := encode(t.rows)
		if err != nil {
			return nil, fmt.Errorf("write %s: %w", t.name, err)
		}
		files[i] = File{t.name, data}
	}
	switch fault {
	case FaultEmpty:
		files[0].Data = nil
	case FaultTruncated:
		files[0].Data = cutMidRow(files[0].Data)
	}
	return files, nil
}

func encode(rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	err := w.WriteAll(rows) // also flushes
	return buf.Bytes(), err
}

// cutMidRow ends the file inside the last row, after its second column. A cut
// between rows, or in the last column, could not be recognized.
func cutMidRow(data []byte) []byte {
	start := bytes.LastIndexByte(data[:len(data)-1], '\n') + 1
	end := start
	for range 2 {
		end += bytes.IndexByte(data[end:], ',') + 1
	}
	return data[:end]
}

func onlyActive(students []core.Student) []core.Student {
	var active []core.Student
	for _, s := range students {
		if s.Status == core.StatusActive {
			active = append(active, s)
		}
	}
	return active
}

func exitDate(s core.Student) string {
	if s.ExitDate == nil {
		return ""
	}
	return s.ExitDate.Format(time.DateOnly)
}

func mappedTables(students []core.Student) []table {
	rows := [][]string{{
		"student_number", "status", "first_name", "middle_name", "last_name",
		"preferred_first_name", "grade", "school_code", "grad_year", "exit_date",
		"exit_reason",
	}}
	for _, s := range students {
		rows = append(rows, []string{
			s.StudentNumber, string(s.Status), s.First, s.Middle, s.Last,
			s.Preferred, s.Grade.String(), s.School, strconv.Itoa(s.GradYear), exitDate(s),
			s.ExitReason,
		})
	}
	return []table{{"students.csv", rows}}
}

func powerSchoolTables(students []core.Student) []table {
	rows := [][]string{{
		"Student_Number", "Enroll_Status", "First_Name", "Middle_Name", "Last_Name",
		"Grade_Level", "SchoolID", "ExitDate", "ExitCode",
	}}
	for _, s := range students {
		status, exitCode := "0", s.ExitReason
		switch {
		case s.Status == core.StatusPreEnrolled:
			status = "-1"
		case s.ExitReason == reasonGraduated:
			status, exitCode = "3", "G1"
		case s.Status == core.StatusInactive:
			status = "2"
		}
		grade := s.Grade.String()
		switch s.Grade {
		case gradePK:
			grade = "-1"
		case gradeK:
			grade = "0"
		}
		rows = append(rows, []string{
			s.StudentNumber, status, s.First, s.Middle, s.Last,
			grade, s.School, exitDate(s), exitCode,
		})
	}
	return []table{{"students.csv", rows}}
}
