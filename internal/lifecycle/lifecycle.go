// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"fmt"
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
}

// Decide goes by the student's status, exit date, missed imports and hold. One
// who was last seen as inactive has left, even if they are missing now.
//
// Days are those in the district's time zone. An exit date on its own never
// means that a student left, because active students can have one too.
func Decide(r Record, settings *config.Settings, now time.Time) Decision {
	zone, rules := settings.District.Timezone, settings.Lifecycle
	var from time.Time // the day that the delay counts from
	var reason string
	delay := rules.InactiveDisableAfter
	switch s := r.Student; {
	case s.Status == core.StatusActive && len(r.Missed) == 0:
		return Decision{State: StateOn}
	case s.Status == core.StatusActive:
		count, last := countMissed(r.Missed, zone, rules.MissingImportsBeforeInactive)
		// Exports without inactive students, such as OneRoster files, just leave
		// graduates out. They get their longer delay with issue #31.
		_, notSenior := s.Grade.Next()
		senior := !notSenior && GraduationTime(r.Missed[0].At.In(zone), settings.Rollover.Closes)
		if count < rules.MissingImportsBeforeInactive || senior {
			return Decision{State: StateMissing, Missed: count}
		}
		from, reason = last, fmt.Sprintf("The student was missing from %d imports.", count)
	case s.Status == core.StatusInactive:
		reason = "The student left."
		if s.ExitReason == guard.ExitGraduated {
			reason, delay = "The student graduated.", rules.GraduateDisableAfter
		} else if !r.InactiveSince.IsZero() {
			from = Day(r.InactiveSince.In(zone))
		}
		if s.ExitDate != nil {
			from = Day(*s.ExitDate) // only a date, whatever its zone
		}
	case s.Status == core.StatusPreEnrolled && len(r.Missed) == 0 && rules.CreatePreEnrolled:
		return Decision{State: StateCreateOff}
	default:
		return Decision{State: StateNone}
	}

	today := Day(now.In(zone))
	d := Decision{State: StateWaiting, Reason: reason}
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

// GraduationTime reports whether a day is one on which a whole class may leave:
// from May 1 to the end of the rollover window.
func GraduationTime(t time.Time, closes config.MonthDay) bool {
	day := config.MonthDay{Month: t.Month(), Day: t.Day()}
	return !day.Before(config.MonthDay{Month: time.May, Day: 1}) && !closes.Before(day)
}
