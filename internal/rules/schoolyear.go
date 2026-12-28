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
	unsure := config.MonthDay{Month: time.June, Day: 1}
	if settings.Rollover.Opens.Before(unsure) {
		unsure = settings.Rollover.Opens
	}
	switch {
	case day.Before(unsure):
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
