// SPDX-License-Identifier: AGPL-3.0-or-later

package rollover

import (
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func grade(t *testing.T, name string) core.Grade {
	t.Helper()
	if name == "" {
		return core.Grade{}
	}
	g, err := core.ParseGrade(name)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestParseGrades(t *testing.T) {
	for text, want := range map[string]string{
		"6,9-12": "6,9,10,11,12", "K-2": "K,1,2", "12, 9-10,9": "9,10,12", "all": "PK,K,1,2,3,4,5,6,7,8,9,10,11,12", "PK": "PK",
		"": "", "13": "", "9-": "", "12-9": "", "9,,10": "", "9-10-11": "", "x": "",
	} {
		got, err := ParseGrades(text)
		if FormatGrades(got) != want || (err != nil) != (want == "") {
			t.Errorf("%q: got %q, %v, want %q", text, FormatGrades(got), err, want)
		}
		if err == nil {
			if again, err := ParseGrades(FormatGrades(got)); err != nil || !slices.Equal(again, got) {
				t.Errorf("%q: read again as %v, %v", text, again, err)
			}
		}
	}
}

func TestExceptions(t *testing.T) {
	type row struct {
		number, before, schoolBefore, now, school string
		active, graduated                         bool
		year                                      int
	}
	rows := []row{
		{"up", "9", "H", "10", "H", true, false, 0},
		{"up too", "9", "H", "10", "H", true, false, 0},
		{"retained", "9", "H", "9", "H", true, false, 2030},
		{"lower", "9", "H", "8", "H", true, false, 0},
		{"skipped", "9", "H", "11", "H", true, false, 0},
		{"transfer", "9", "H", "10", "N", true, false, 0}, // H has grade 10
		{"feeder1", "8", "M", "9", "H", true, false, 0},   // M has no grade 9
		{"feeder2", "8", "M", "9", "N", true, false, 0},
		{"stray", "8", "M", "9", "M", true, false, 0}, // the SIS forgot to move this one
		{"feeder3", "8", "M", "9", "H", true, false, 0},
		{"both", "9", "H", "9", "N", true, false, 0}, // and H has grade 9
		{"graduate", "12", "H", "12", "H", false, true, 0},
		{"early", "11", "H", "11", "H", false, true, 0},
		{"left", "9", "H", "9", "H", false, false, 0},
		{"new", "", "", "9", "H", true, false, 0},
		{"unknown school", "9", "", "10", "N", true, false, 0},
	}
	students := make([]Student, len(rows))
	for i, r := range rows {
		students[i] = Student{
			Number: r.number, Before: grade(t, r.before), SchoolBefore: r.schoolBefore, Grade: grade(t, r.now), School: r.school,
			Active: r.active, Graduated: r.graduated, KeptYear: r.year,
		}
	}
	var got []string
	for _, item := range Exceptions(students) {
		got = append(got, item.StudentNumber+" "+strings.TrimPrefix(string(item.Kind), "rollover_"))
		if strings.Contains(item.Detail, "stays 2030") != (item.StudentNumber == "retained") {
			t.Errorf("%s: %s", item.StudentNumber, item.Detail)
		}
	}
	want := []string{
		"retained retained", "lower retained", "skipped skipped_grade", "transfer school_changed", "both retained", "both school_changed", "graduate graduate",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
