// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func grade(s string) core.Grade {
	g, err := core.ParseGrade(s)
	if err != nil {
		panic(err)
	}
	return g
}

// testMapping has short column names, a translation for every kind of value and
// one extra field.
func testMapping() *config.Mapping {
	return &config.Mapping{
		Columns: map[config.Field]string{
			config.FieldStudentNumber: "ID", config.FieldStatus: "Status", config.FieldFirstName: "First",
			config.FieldLastName: "Last", config.FieldGrade: "Grade", config.FieldSchoolCode: "School",
			config.FieldExitDate: "Exit", config.FieldExitReason: "Reason", config.FieldGradYear: "Year",
		},
		Extra:       map[string]string{"homeroom": "Room"},
		DateLayout:  "1/2/2006",
		Statuses:    map[string]core.Status{"0": core.StatusActive, "2": core.StatusInactive},
		Grades:      map[string]core.Grade{"-1": grade("PK")},
		SchoolCodes: map[string]string{"1": "100"},
		ExitReasons: map[string]string{"G1": "graduated"},
	}
}

const (
	header  = "ID,Status,First,Last,Grade,School,Exit,Reason,Year,Room,Address\n"
	goodRow = "000123,0,José,Núñez,-1,1,,,,B12,x\n"
)

func TestParse(t *testing.T) {
	exit := time.Date(2027, 6, 4, 0, 0, 0, 0, time.UTC)
	want := []core.Student{
		{
			StudentNumber: "000123", Status: core.StatusActive, First: "José", Last: "Núñez", Grade: grade("PK"),
			School: "100", Extra: map[string]string{"homeroom": "B12"},
		},
		{
			StudentNumber: "123", Status: core.StatusInactive, First: "Mary Ann", Last: "Li", Grade: grade("12"),
			School: "300", GradYear: 2027, ExitDate: &exit, ExitReason: "graduated", Extra: map[string]string{"homeroom": ""},
		},
	}
	text := header + goodRow +
		"123,inactive,\"Mary\nAnn\", Li ,12,300,6/04/2027,G1,2027,,\"1 Main St\nApt \"\"2\"\"\"\n"
	latin, err := charmap.Windows1252.NewEncoder().String(text)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"UTF-8":                       text,
		"byte order mark":             "\ufeff" + text,
		"byte order mark and a quote": "\ufeff\"ID\"" + strings.TrimPrefix(text, "ID"),
		"Windows-1252":                latin,
		"tabs":                        strings.ReplaceAll(text, ",", "\t"),
		"Windows line endings":        strings.ReplaceAll(text, "\n", "\r\n"),
		"no final line break":         strings.TrimSuffix(text, "\n"),
		"blank lines":                 strings.Replace(text, header, header+"\n\n", 1) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := Parse([]byte(data), testMapping())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

func rejection(t *testing.T, err error) *Rejection {
	t.Helper()
	r, ok := errors.AsType[*Rejection](err)
	if !ok {
		t.Fatalf("err = %v, want a Rejection", err)
	}
	return r
}

// Every bad cell holds Zebra, which no error may repeat.
func TestParseProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{"no header", "Zebra,0,Zebra,Zebra,9,300,,,,,\n", []string{"row 1, column Exit: this column is missing"}},
		{"renamed column", strings.Replace(header, "Grade", "Zebra", 1) + goodRow, []string{"row 1, column Grade: this column is missing"}},
		{"repeated column", strings.Replace(header, "Address", "Grade", 1) + goodRow, []string{"row 1, column Grade: this column is in the header more than once"}},
		{"only a header", header, []string{"no students"}},
		{"cut off", header + goodRow + "Zebra,0,Ze", []string{"row 3: has 3 columns, but the header has 11"}},
		{"too many cells", header + "Zebra,0,Zebra,Zebra,9,1,,,,,,\n", []string{"row 2: has 12 columns"}},
		{"cut off in quotes", header + goodRow + "Zebra,0,\"Zebra", []string{`row 3: has a "`}},
		{"quote inside a cell", header + "1,0,Ze\"bra,Zebra,9,1,,,,,\n", []string{`row 2: has a "`}},
		{"repeated number", header + "Zebra,0,A,B,9,1,,,,,\n" + goodRow + "Zebra ,0,C,D,9,1,,,,,\n", []string{"row 4, column ID: has the same student number as row 2"}},
		{"space in the number", header + "Zebra 1,0,A,B,9,1,,,,,\n", []string{"row 2, column ID: has a space"}},
		{"unknown status", header + "1,Zebra,A,B,9,1,,,,,\n", []string{"row 2, column Status: unknown status"}},
		{"unknown grade", header + "1,0,A,B,Zebra,1,,,,,\n", []string{"row 2, column Grade: unknown grade"}},
		{"bad date", header + "1,0,A,B,9,1,Zebra,,,,\n", []string{"row 2, column Exit: is not a date"}},
		{"impossible date", header + "1,0,A,B,9,1,13/1/2027,,,,\n", []string{"row 2, column Exit: is not a date"}},
		{"bad year", header + "1,0,A,B,9,1,,,Zebra,,\n", []string{"row 2, column Year: is not a four-digit year"}},
		{"control character", header + "1,0,Zebra\x01,B,9,1,,,,,\n", []string{"row 2, column First: has a control character"}},
		{"blank cells", header + " ,,,,,,,,,,\n", []string{
			"row 2, column ID: is blank", "row 2, column Status: is blank", "row 2, column First: is blank",
			"row 2, column Last: is blank", "row 2, column Grade: is blank", "row 2, column School: is blank",
		}},
		// A line break inside quotes starts no row, and a blank line is one.
		{"row number", header + "1,0,A,B,9,1,,,,,\"x\ny\nz\"\n\n2,0,A,B,Zebra,1,,,,,\n", []string{"row 4, column Grade"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			students, _, err := Parse([]byte(tt.text), testMapping())
			r := rejection(t, err)
			if students != nil {
				t.Error("got students together with an error")
			}
			if tt.name == "no header" {
				r.Problems = r.Problems[:1] // every column is missing
			}
			if len(r.Problems) != len(tt.want) {
				t.Fatalf("got %d problems, want %d:\n%v", len(r.Problems), len(tt.want), r)
			}
			for i, want := range tt.want {
				if !strings.Contains(r.Problems[i].String(), want) {
					t.Errorf("got %q, want %q", r.Problems[i], want)
				}
			}
			if strings.Contains(err.Error(), "Zebra") {
				t.Errorf("the error repeats a cell: %v", err)
			}
		})
	}
}

func TestParseEncodingProblems(t *testing.T) {
	for name, tt := range map[string]struct{ data, want string }{
		"empty":                  {"", "empty"},
		"only a byte order mark": {"\ufeff\n", "empty"},
		"UTF-16":                 {"\xff\xfeI\x00D\x00", "UTF-16"},
		"spreadsheet":            {"PK\x03\x04\x00\x00", "spreadsheet"},
		"damaged UTF-8":          {header + goodRow + "1,0,Jos\xc3,B,9,1,,,,,\n", "damaged"},
		"damaged after a mark":   {"\ufeff" + header + "1,0,Jos\xe9,B,9,1,,,,,\n", "damaged"},
		"another encoding":       {header + "1,0,Jos\x81,B,9,1,,,,,\n", "not in UTF-8 or Windows-1252"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := Parse([]byte(tt.data), testMapping())
			if r := rejection(t, err); len(r.Problems) != 1 || !strings.Contains(r.Error(), tt.want) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestRejectionIsShort(t *testing.T) {
	_, _, err := Parse([]byte(header+strings.Repeat("x\n", 500)), testMapping())
	if got := err.Error(); strings.Count(got, "\n") != maxShown+1 || !strings.HasSuffix(got, "and 480 more") {
		t.Errorf("got %s", got)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(header + goodRow))
	f.Add([]byte("\ufeff\"ID\"\t\"\n\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		students, _, err := Parse(data, testMapping())
		if (students == nil) == (err == nil) {
			t.Fatalf("students = %v, err = %v; want exactly one", students, err)
		}
		for _, s := range students {
			if err := s.Validate(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
