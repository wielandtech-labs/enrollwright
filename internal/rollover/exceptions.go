// SPDX-License-Identifier: AGPL-3.0-or-later

package rollover

import (
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// The students that a person should look at before approving a rollover. None of
// these stops it.
const (
	ReviewRetained      rules.ReviewKind = "rollover_retained"
	ReviewSkippedGrade  rules.ReviewKind = "rollover_skipped_grade"
	ReviewSchoolChanged rules.ReviewKind = "rollover_school_changed"
	ReviewGraduate      rules.ReviewKind = "rollover_graduate"
)

// Student is what Exceptions needs to know about one student.
type Student struct {
	Number string
	// Before and SchoolBefore are from before the summer. A student who has no
	// grade from then is left out. The school may be empty.
	Before       core.Grade
	SchoolBefore string
	Grade        core.Grade
	School       string
	Active       bool // and in the last import
	Graduated    bool
	// KeptYear is the graduation year that Enrollwright worked out and keeps, or
	// zero if the SIS gives one.
	KeptYear int
}

// Exceptions returns an item for each student who did not simply move up a grade
// with the class. Give it all students: whether a change of school is unusual
// depends on the others.
func Exceptions(students []Student) []rules.ReviewItem {
	type class struct {
		school string
		grade  core.Grade
	}
	// How many students each school has in a grade, and how many of the students that
	// it had before are in this grade somewhere else.
	has, left := map[class]int{}, map[class]int{}
	for _, s := range students {
		switch {
		case !s.Active:
		case s.SchoolBefore != "" && s.School != s.SchoolBefore:
			left[class{s.SchoolBefore, s.Grade}]++
			fallthrough
		default:
			has[class{s.School, s.Grade}]++
		}
	}
	var items []rules.ReviewItem
	for _, s := range students {
		if !s.Before.Valid() {
			continue
		}
		flag := func(kind rules.ReviewKind, format string, args ...any) {
			items = append(items, rules.ReviewItem{StudentNumber: s.Number, Kind: kind, Detail: fmt.Sprintf(format, args...)})
		}
		_, notSenior := s.Before.Next()
		if s.Graduated && !notSenior {
			flag(ReviewGraduate, "the student graduated, so no account moves up. It is turned off after lifecycle.graduate_disable_after")
		}
		if !s.Active {
			continue
		}
		year := ""
		if s.KeptYear != 0 {
			year = fmt.Sprintf(". The graduation year stays %d. To change it, run \"enrollwright account grad-year\"", s.KeptYear)
		}
		switch steps := s.Grade.Compare(s.Before); {
		case steps <= 0:
			flag(ReviewRetained, "the student was in grade %s before the summer and is in grade %s now%s", s.Before, s.Grade, year)
		case steps > 1:
			flag(ReviewSkippedGrade, "the student was in grade %s before the summer and is in grade %s now%s", s.Before, s.Grade, year)
		}
		// A class that goes on to the next school is nothing unusual, even if the
		// SIS still has a few of them in the old one.
		if old := (class{s.SchoolBefore, s.Grade}); s.SchoolBefore != "" && s.School != s.SchoolBefore && has[old] > left[old] {
			flag(ReviewSchoolChanged, "the student went from school %q to %q, although the old school has grade %s", s.SchoolBefore, s.School, s.Grade)
		}
	}
	return items
}
