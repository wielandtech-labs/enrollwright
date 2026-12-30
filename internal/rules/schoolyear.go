// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"errors"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// ErrSchoolYearUnknown means a graduation year is needed, but the date doesn't
// show which school year the SIS is in.
var ErrSchoolYearUnknown = errors.New("the school year is not certain between June 1 and the end of the rollover window, " +
	"and a student's graduation year depends on it: say which school year the export is for, or map grad_year from the SIS")

// SchoolYearEnd returns the calendar year in which the current school year ends,
// such as 2027. It returns false from June 1, or from the start of the rollover
// window if that is earlier, until the window has closed. The SIS can move
// students up on any day in that time.
func SchoolYearEnd(today time.Time, settings *config.Settings) (int, bool) {
	today = today.In(settings.District.Timezone)
	day := config.MonthDay{Month: today.Month(), Day: today.Day()}
	switch {
	case day.Before(settings.Rollover.SISMayMove()):
		return today.Year(), true
	case settings.Rollover.Closes.Before(day):
		return today.Year() + 1, true
	}
	return 0, false
}

// GraduationYear returns the year the SIS gives for a student. If it gives none,
// the year is worked out from the grade. A schoolYearEnd of zero means it is not
// known, which gives ErrSchoolYearUnknown if it is needed.
func GraduationYear(s core.Student, schoolYearEnd int) (int, error) {
	if s.GradYear > 0 {
		return s.GradYear, nil
	}
	if schoolYearEnd == 0 {
		return 0, ErrSchoolYearUnknown
	}
	return core.GradYear(s.Grade, schoolYearEnd)
}

// KeptGradYear is a graduation year that was worked out once and is kept, so that
// a retained student stays in the same cohort.
type KeptGradYear struct {
	Year int
	// Grade and SchoolYear are what Year was last compared with. SchoolYear is the
	// year it ends in, or zero if it was not known.
	Grade      core.Grade
	SchoolYear int
}

// Compare returns what to keep once a student is in this grade, in the school year
// that ends in schoolYear, or zero if that is not known.
//
// Another grade in the same school year corrects a mistake, so the year goes with
// it. In a new school year the grade says only whether the student moved up. Then
// the year stays. If settled is false, the SIS can still change grades for the new
// school year, so nothing is compared with that grade later.
func (k KeptGradYear) Compare(grade core.Grade, schoolYear int, settled bool) KeptGradYear {
	switch {
	case schoolYear == 0 || !grade.Valid():
		return k
	case schoolYear == k.SchoolYear && k.Grade.Valid():
		k.Year -= grade.Compare(k.Grade)
		k.Grade = grade
	case settled && schoolYear > k.SchoolYear:
		k.Grade, k.SchoolYear = grade, schoolYear
	}
	return k
}
