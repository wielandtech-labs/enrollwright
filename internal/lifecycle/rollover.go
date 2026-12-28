// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// RolloverState is how far one year's rollover is.
type RolloverState string

// The known states of a rollover.
const (
	RolloverClosed   RolloverState = "closed"          // outside the window
	RolloverWaiting  RolloverState = "waiting_for_sis" // the window is open, and the SIS has not clearly moved
	RolloverReady    RolloverState = "ready"           // the SIS has moved, so a person can approve
	RolloverApproved RolloverState = "approved"
	RolloverApplying RolloverState = "applying"
	RolloverComplete RolloverState = "complete"
	RolloverMissed   RolloverState = "missed" // the window closed without approval
)

// rolloverMoves lists what can follow each state. A person can approve before the
// SIS is seen to have moved, because that can't always be seen, and also after
// the window was missed.
var rolloverMoves = map[RolloverState][]RolloverState{
	RolloverClosed:   {RolloverWaiting, RolloverReady},
	RolloverWaiting:  {RolloverReady, RolloverApproved, RolloverMissed, RolloverClosed},
	RolloverReady:    {RolloverWaiting, RolloverApproved, RolloverMissed, RolloverClosed},
	RolloverMissed:   {RolloverApproved, RolloverClosed},
	RolloverApproved: {RolloverApplying, RolloverWaiting, RolloverReady, RolloverMissed},
	RolloverApplying: {RolloverComplete, RolloverWaiting, RolloverReady, RolloverMissed},
	RolloverComplete: {RolloverClosed},
}

// CanBecome reports whether next can follow s. An approval can be lost again,
// because the plan that it was for can expire.
func (s RolloverState) CanBecome(next RolloverState) bool {
	return slices.Contains(rolloverMoves[s], next)
}

// Rollover is what is known about one year's rollover.
type Rollover struct {
	// Saved is approved, applying or complete, if it got that far. Otherwise it is
	// empty, and the state is worked out.
	Saved RolloverState
	// FirstImport is when the district first imported anything, or zero.
	FirstImport time.Time
	// NoGrades means that no template uses anything that a rollover changes. Then
	// there is nothing to wait for or to miss.
	NoGrades bool
	// Checks holds the imports since the SIS could first have moved, oldest first.
	Checks []GradeCheck
}

// GradeCheck compares the grades in one import with those before the summer.
type GradeCheck struct {
	At       time.Time
	Students int // who could have moved up
	MovedUp  int // exactly one grade
}

// Percent returns how many of the students moved up.
func (c GradeCheck) Percent() float64 {
	if c.Students == 0 {
		return 0
	}
	return 100 * float64(c.MovedUp) / float64(c.Students)
}

// RolloverYear returns the calendar year of the rollover that counts on a day. It
// changes on the first day on which the SIS can move students up.
func RolloverYear(t time.Time, settings *config.Settings) int {
	t = t.In(settings.District.Timezone)
	if monthDay(t).Before(settings.Rollover.SISMayMove()) {
		return t.Year() - 1
	}
	return t.Year()
}

func monthDay(t time.Time) config.MonthDay { return config.MonthDay{Month: t.Month(), Day: t.Day()} }

// State returns the state of the rollover that counts now, and whether changes
// that depend on the grade have to wait.
//
// They wait from the first day on which the SIS can move students up, even though
// the window may open later. After a missed window they go on waiting. Otherwise
// the next run would move everyone.
func (r Rollover) State(settings *config.Settings, now time.Time) (state RolloverState, hold bool) {
	switch r.Saved {
	case RolloverApproved, RolloverApplying:
		return r.Saved, true
	case RolloverComplete:
		return r.Saved, false
	}
	now = now.In(settings.District.Timezone)
	day, window := monthDay(now), settings.Rollover
	switch {
	case !day.Before(window.SISMayMove()) && day.Before(window.Opens):
		return RolloverClosed, true
	case !day.Before(window.Opens) && !window.Closes.Before(day):
		if r.Moved(settings) {
			return RolloverReady, true
		}
		return RolloverWaiting, true
	}
	// The window is over. A district that started later has not missed it.
	year := RolloverYear(now, settings)
	closed := time.Date(year, window.Closes.Month, window.Closes.Day+1, 0, 0, 0, 0, settings.District.Timezone)
	if r.NoGrades || r.FirstImport.IsZero() || !r.FirstImport.Before(closed) {
		return RolloverClosed, false
	}
	return RolloverMissed, true
}

// Moved reports whether the SIS has clearly moved to the new school year.
func (r Rollover) Moved(settings *config.Settings) bool {
	return r.GoodImports(settings) >= settings.Rollover.ReadyImports
}

// GoodImports returns how many of the latest imports in a row show that the SIS
// has moved. Only the last import of each day counts, so that trying an export
// several times proves nothing.
func (r Rollover) GoodImports(settings *config.Settings) int {
	count := 0
	var counted time.Time
	for _, check := range slices.Backward(r.Checks) {
		day := Day(check.At.In(settings.District.Timezone))
		if day.Equal(counted) {
			continue
		}
		if check.Students == 0 || check.Percent() < settings.Rollover.ReadyPercent {
			break
		}
		counted = day
		count++
	}
	return count
}

// CheckGrades compares the students in an import with the grade each active
// student had before the summer. Current holds the students as last imported, and
// missing says who was not in this import.
//
// Students in grade 12 can't move up, and those who left don't count. One who is
// just missing counts as not moved, so that a partial export never looks like a
// rollover.
func CheckGrades(before map[string]core.Grade, current []core.Student, missing map[string]bool, at time.Time) GradeCheck {
	now := make(map[string]core.Student, len(current))
	for _, s := range current {
		now[s.StudentNumber] = s
	}
	check := GradeCheck{At: at}
	for number, grade := range before {
		next, ok := grade.Next()
		s := now[number]
		if !ok || s.Status == core.StatusInactive {
			continue
		}
		check.Students++
		if !missing[number] && s.Grade == next {
			check.MovedUp++
		}
	}
	return check
}
