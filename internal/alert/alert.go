// SPDX-License-Identifier: AGPL-3.0-or-later

// Package alert decides which problems a district hears about, and when. It has no
// clock, network or database: pass the time and what was sent before in.
//
// An alert must never say anything about a student. So a Problem has no field that
// could hold a name or the text of an error, and every sentence is written here.
package alert

import (
	"cmp"
	"slices"
	"time"
)

// Kind is what is wrong.
type Kind string

// The known kinds, with the most urgent first.
const (
	RunFailed      Kind = "run_failed"
	RunPartial     Kind = "run_partial"
	RunBlocked     Kind = "run_blocked" // a run could not even start
	ExportRejected Kind = "export_rejected"
	NoExport       Kind = "no_export"
	RolloverMissed Kind = "rollover_missed"
	PlanWaits      Kind = "plan_needs_approval"
	Expires        Kind = "credential_expires"
	RolloverReady  Kind = "rollover_ready"
	ResetLimit     Kind = "password_reset_limit" // it happened once, so it is never over
)

// Problem is something that a person has to know.
type Problem struct {
	Kind       Kind
	Credential Credential // only for Expires

	Plan, Changes int64     // the plan, and how many changes it has
	Expired       bool      // the plan, before anyone approved it
	Hours         int       // without an export
	Year          int       // of the rollover
	Deadline      time.Time // for Expires and RolloverReady
	Restart       bool      // the new certificate is there, but not in use yet
	At            time.Time // when it happened, only for ResetLimit
}

// key tells problems apart. A plan that replaces another one is the same problem.
func (p Problem) key() stateKey { return stateKey{p.Kind, p.Credential} }

type stateKey struct {
	kind       Kind
	credential Credential
}

// State is what was sent about a problem.
type State struct {
	Kind       Kind
	Credential Credential
	SentAt     time.Time // the last alert, not the message that it is over
	Open       bool      // nobody has heard that it is over
}

func (s State) key() stateKey { return stateKey{s.Kind, s.Credential} }

const (
	day  = 24 * time.Hour
	week = 7 * day
)

// every returns how often a problem is repeated.
func (p Problem) every(now time.Time) time.Duration {
	if !p.Deadline.IsZero() && p.Deadline.Sub(now) > week {
		return week
	}
	return day
}

// due reports whether to send an alert now.
func (p Problem) due(now time.Time, last State, sent bool) bool {
	if !sent {
		return true
	}
	wait := day // also for a problem that was over and has come back
	if last.Open {
		wait = p.every(now)
	}
	if last.SentAt.After(now.Add(day)) {
		return true // the clock was wrong then, and waiting for that time could take years
	}
	if p.Kind == ResetLimit && !p.At.After(last.SentAt) {
		return false
	}
	return now.Sub(last.SentAt) >= wait
}

// Due is what to send now.
type Due struct {
	New, Again []Problem
	Solved     []Problem // only the kind and the credential are set
	// After is what to remember once it is sent.
	After []State
}

// Empty reports whether there is nothing to send.
func (d Due) Empty() bool { return len(d.New)+len(d.Again)+len(d.Solved) == 0 }

// Next returns what to send, given every problem that there is now and what was sent
// before.
func Next(now time.Time, problems []Problem, before []State) Due {
	states := map[stateKey]State{}
	for _, s := range before {
		states[s.key()] = s
	}
	var d Due
	present := map[stateKey]bool{}
	for _, p := range problems {
		if present[p.key()] {
			continue
		}
		present[p.key()] = true
		last, sent := states[p.key()]
		if !p.due(now, last, sent) {
			continue
		}
		if last.Open {
			d.Again = append(d.Again, p)
		} else {
			d.New = append(d.New, p)
		}
		states[p.key()] = State{p.Kind, p.Credential, now, p.Kind != ResetLimit}
	}
	for key, s := range states {
		if s.Open && !present[key] {
			d.Solved = append(d.Solved, Problem{Kind: s.Kind, Credential: s.Credential})
			s.Open = false
			states[key] = s
		}
	}
	for _, s := range states {
		d.After = append(d.After, s)
	}
	order := func(a, b stateKey) int {
		return cmp.Or(cmp.Compare(rank[a.kind], rank[b.kind]), cmp.Compare(a.kind, b.kind), cmp.Compare(a.credential, b.credential))
	}
	for _, list := range [][]Problem{d.New, d.Again, d.Solved} {
		slices.SortFunc(list, func(a, b Problem) int { return order(a.key(), b.key()) })
	}
	slices.SortFunc(d.After, func(a, b State) int { return order(a.key(), b.key()) })
	return d
}

var rank = map[Kind]int{
	RunFailed: 1, RunPartial: 2, RunBlocked: 3, ExportRejected: 4, NoExport: 5, RolloverMissed: 6,
	PlanWaits: 7, Expires: 8, RolloverReady: 9, ResetLimit: 10,
}

// Waited returns how long an export has been missing. Only the hours on the days that
// exports arrive count.
func Waited(since, now time.Time, zone *time.Location, days []time.Weekday) time.Duration {
	var total time.Duration
	for at := since.In(zone); at.Before(now); {
		year, month, date := at.Date()
		next := time.Date(year, month, date+1, 0, 0, 0, 0, zone)
		if !next.After(at) { // the clocks skip midnight here
			next = at.Add(time.Hour)
		}
		if slices.Contains(days, at.Weekday()) {
			end := next
			if now.Before(end) {
				end = now
			}
			total += end.Sub(at)
		}
		at = next
	}
	return total
}
