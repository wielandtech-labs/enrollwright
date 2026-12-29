// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import "slices"

// State says how far a plan has come.
type State string

// The known states.
const (
	StateReady         State = "ready"          // may be applied
	StateNeedsApproval State = "needs_approval" // over a limit or for a rollover, so a person has to approve it
	StateApproved      State = "approved"       // may be applied
	StateApplying      State = "applying"       // started; if nothing is running, it was cut off
	StatePartial       State = "partial"        // stopped before all of it was done
	StateApplied       State = "applied"
	StateRejected      State = "rejected"
	StateExpired       State = "expired" // too old, or replaced
)

// next holds every change of state that is allowed. The states that are not in
// it are final.
var next = map[State][]State{
	StateReady:         {StateApplying, StateRejected, StateExpired},
	StateNeedsApproval: {StateApproved, StateRejected, StateExpired},
	StateApproved:      {StateApplying, StateRejected, StateExpired},
	StateApplying:      {StateApplying, StateApplied, StatePartial, StateExpired}, // itself after a crash
	StatePartial:       {StateApplying, StateExpired},
}

func (s State) canBecome(to State) bool { return slices.Contains(next[s], to) }

// Open reports whether anything can still happen to the plan.
func (s State) Open() bool { return len(next[s]) > 0 }

// started reports whether the plan is open and some of it may have been applied.
func (s State) started() bool { return s == StateApplying || s == StatePartial }
