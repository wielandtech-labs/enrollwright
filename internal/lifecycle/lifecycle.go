// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
)

// State says what should happen to a student's accounts.
type State string

// The known states.
const (
	StateOn      State = "on"      // the student should have accounts that are on
	StateOff     State = "off"     // accounts should be off now
	StateWaiting State = "waiting" // accounts stay as they are until a disable is due
	StateMissing State = "missing" // not in the latest import, so accounts stay as they are
	StateNone    State = "none"    // no account yet; one that exists stays as it is
)

// Decision is what should happen to one student's accounts, and why.
type Decision struct {
	State State
	// Due is the day an account is to be disabled, at midnight UTC. It is zero
	// if a delay applies and the SIS gave no exit date to count from.
	Due time.Time
	// Reason is set for StateOff and StateWaiting. It is safe to log.
	Reason string
}

// Decide goes by the student's status and exit date. Missing means the student
// is not in the latest import. One who was last seen as inactive has left all the
// same, so only the others count as missing.
//
// Days are those in the district's time zone. An exit date on its own never
// means that a student left, because active students can have one too.
func Decide(s core.Student, missing bool, settings *config.Settings, today time.Time) Decision {
	switch s.Status {
	case core.StatusActive:
		if missing {
			return Decision{State: StateMissing}
		}
		return Decision{State: StateOn}
	case core.StatusInactive:
	default:
		return Decision{State: StateNone}
	}

	d := Decision{State: StateWaiting, Reason: "The student left."}
	delay := settings.Lifecycle.InactiveDisableAfter
	if s.ExitReason == guard.ExitGraduated {
		d.Reason, delay = "The student graduated.", settings.Lifecycle.GraduateDisableAfter
	}
	if s.ExitDate == nil {
		if delay == 0 {
			d.State = StateOff
		}
		return d
	}
	exit := *s.ExitDate // only a date, whatever its zone
	d.Due = time.Date(exit.Year(), exit.Month(), exit.Day()+int(delay), 0, 0, 0, 0, time.UTC)
	today = today.In(settings.District.Timezone)
	if !time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC).Before(d.Due) {
		d.State = StateOff
	}
	return d
}
