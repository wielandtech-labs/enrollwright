// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"fmt"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
)

// State says what should happen to a student's accounts.
type State string

// The known states.
const (
	StateOn        State = "on"         // the student should have accounts that are on
	StateOff       State = "off"        // accounts should be off now
	StateWaiting   State = "waiting"    // accounts stay as they are until a disable is due
	StateMissing   State = "missing"    // not in the latest import, so accounts stay as they are
	StateCreateOff State = "create_off" // create accounts turned off; one that exists stays as it is
	StateNone      State = "none"       // no account yet; one that exists stays as it is
)

// Record is what is known about a student.
type Record struct {
	Student core.Student // as last imported
	// InactiveSince is when the student was first imported as inactive. It is zero
	// if that is not known.
	InactiveSince time.Time
	// GradeBefore is the student's grade before the SIS could move anyone up in the
	// summer of the year GradeBeforeYear. That is zero if the grade is not known.
	GradeBefore     core.Grade
	GradeBeforeYear int
	// Missed holds the accepted imports since the last one that had the student,
	// oldest first. It is empty if the student is in the latest import.
	Missed []Import
	// HeldUntil is the last day of a hold, at midnight UTC, or zero.
	HeldUntil time.Time
}

// Import is an export that was accepted.
type Import struct {
	At       time.Time
	FileHash string
}

// Decision is what should happen to one student's accounts, and why.
type Decision struct {
	State State
	// Due is the day an account is to be disabled, at midnight UTC. It is zero
	// if a delay applies and there is no date to count from.
	Due time.Time
	// Reason is set for StateOff and StateWaiting. It is safe to log.
	Reason string
	// Missed is how many imports count for StateMissing.
	Missed int
	// Graduated is set for StateOff and StateWaiting if the student counts as a
	// graduate.
	Graduated bool
}

// Decide goes by the student's status, exit date, missed imports and hold. One
// who was last seen as inactive has left, even if they are missing now.
//
// A graduate is a student who left in grade 12 at the time of year for it, if the
// SIS gives no reason, or one whom the SIS calls a graduate at any time.
//
// Days are those in the district's time zone. An exit date on its own never
// means that a student left, because active students can have one too.
func Decide(r Record, settings *config.Settings, now time.Time) Decision {
	zone, rules := settings.District.Timezone, settings.Lifecycle
	var from time.Time // the day that the delay counts from
	var reason string
	graduated := false
	delay := rules.InactiveDisableAfter
	switch s := r.Student; {
	case s.Status == core.StatusActive && len(r.Missed) == 0:
		return Decision{State: StateOn}
	case s.Status == core.StatusActive:
		count, last := countMissed(r.Missed, zone, rules.MissingImportsBeforeInactive)
		if count < rules.MissingImportsBeforeInactive {
			return Decision{State: StateMissing, Missed: count}
		}
		from, reason = last, fmt.Sprintf("The student was missing from %d imports.", count)
		// Exports without inactive students, such as OneRoster files, just leave
		// graduates out.
		if first := Day(r.Missed[0].At.In(zone)); r.leftWithClass(first, settings) {
			from, delay, graduated = first, rules.GraduateDisableAfter, true
			reason += " They were in grade 12 at the end of the school year, so they count as a graduate."
		}
	case s.Status == core.StatusInactive:
		reason = "The student left."
		if s.ExitDate != nil {
			from = Day(*s.ExitDate) // only a date, whatever its zone
		} else if !r.InactiveSince.IsZero() {
			from = Day(r.InactiveSince.In(zone))
		}
		switch {
		case s.ExitReason == guard.ExitGraduated:
			reason, delay, graduated = "The student graduated.", rules.GraduateDisableAfter, true
		case strings.TrimSpace(s.ExitReason) == "" && r.leftWithClass(from, settings):
			reason, delay, graduated = "The student left grade 12 at the end of the school year, so they count as a graduate.", rules.GraduateDisableAfter, true
		}
	case s.Status == core.StatusPreEnrolled && len(r.Missed) == 0 && rules.CreatePreEnrolled:
		return Decision{State: StateCreateOff}
	default:
		return Decision{State: StateNone}
	}

	today := Day(now.In(zone))
	d := Decision{State: StateWaiting, Reason: reason, Graduated: graduated}
	if !from.IsZero() {
		d.Due = from.AddDate(0, 0, int(delay))
	}
	if from.IsZero() && delay == 0 || !from.IsZero() && !today.Before(d.Due) {
		d.State = StateOff
	}
	if !r.HeldUntil.IsZero() && !today.After(r.HeldUntil) {
		free := r.HeldUntil.AddDate(0, 0, 1)
		if d.State == StateOff || !d.Due.IsZero() && d.Due.Before(free) {
			d.Due = free
		}
		d.State = StateWaiting
		d.Reason += fmt.Sprintf(" On hold through %s.", r.HeldUntil.Format(time.DateOnly))
	}
	return d
}

// leftWithClass reports whether a student who left on a day was in grade 12 and the
// whole class may leave then. A student who was in grade 11 in spring was not, even
// if the SIS has already moved them up.
func (r Record) leftWithClass(left time.Time, settings *config.Settings) bool {
	grade := r.Student.Grade
	if !left.IsZero() && r.GradeBeforeYear == left.Year() {
		grade = r.GradeBefore
	}
	_, notSenior := grade.Next()
	return !left.IsZero() && grade.Valid() && !notSenior && settings.IsGraduation(left)
}

// countMissed counts at most one import a day, and never the same file twice, so
// that trying an export several times doesn't use up the wait. It stops at enough
// and returns the day of the last import it counted.
func countMissed(missed []Import, zone *time.Location, enough int) (count int, last time.Time) {
	files, days := map[string]bool{}, map[time.Time]bool{}
	for _, imp := range missed {
		day := Day(imp.At.In(zone))
		if files[imp.FileHash] || days[day] {
			continue
		}
		files[imp.FileHash], days[day] = true, true
		if count++; count == enough {
			return count, day
		}
		last = day
	}
	return count, last
}

// Day returns the date of t, in the zone that t has, at midnight UTC. Adding days
// to it is never off by an hour.
func Day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
