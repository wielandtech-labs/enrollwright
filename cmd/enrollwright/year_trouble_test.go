// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector/memory"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
)

// yearFault is one thing that goes wrong while accounts are read or changed.
type yearFault string

const (
	faultNone        yearFault = ""
	faultRateLimit   yearFault = "a directory asked to slow down"
	faultError       yearFault = "a directory refused a change with an error"
	faultLostAnswer  yearFault = "a directory made a change, but the answer timed out"
	faultLostForGood yearFault = "a directory made a change, but reported an error"
	faultUnreadable  yearFault = "a directory could not be read all day"
	faultOutage      yearFault = "a directory went down during a run, until the next day"
	faultStop        yearFault = "a person stopped the run"
	faultCrash       yearFault = "the program crashed right after a change"
)

var (
	errCrash = errors.New("simulated crash")
	errDown  = &core.RetryableError{Err: errors.New("simulated outage")}
)

const (
	// partialDays is one more than it takes until a missing student counts as gone.
	partialDays = 4
	// outageAfter is how many changes a run makes before an outage.
	outageAfter = 5
)

// flakyDirectory fails once in the way that next says.
type flakyDirectory struct {
	*memory.Directory
	next yearFault
	in   int // how many changes come before it
	down bool
	stop func() // as if someone pressed Ctrl+C

	made     int // changes, over the whole year
	happened []yearFault
}

// take returns the fault if it is time for it.
func (d *flakyDirectory) take(when bool) yearFault {
	if !when || d.next == faultNone {
		return faultNone
	}
	fault := d.next
	d.next = faultNone
	d.happened = append(d.happened, fault)
	return fault
}

func (d *flakyDirectory) List(ctx context.Context) ([]core.Account, error) {
	if d.take(d.next == faultUnreadable) != faultNone {
		d.down = true
	}
	if d.down {
		return nil, errDown
	}
	return d.Directory.List(ctx)
}

func (d *flakyDirectory) Get(ctx context.Context, id string) (core.Account, error) {
	if d.down {
		return core.Account{}, errDown
	}
	return d.Directory.Get(ctx, id)
}

func (d *flakyDirectory) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	fault := d.take(d.in <= 0 && d.next != faultUnreadable)
	d.in--
	switch fault {
	case faultRateLimit:
		return core.Result{}, &core.RetryableError{Err: errors.New("simulated rate limit"), After: 5 * time.Second}
	case faultError:
		return core.Result{}, errors.New("simulated error")
	case faultOutage:
		d.down = true
	case faultStop:
		d.stop()
	}
	if d.down {
		return core.Result{}, errDown
	}
	result, err := d.Directory.Apply(ctx, c)
	if err != nil {
		return result, err
	}
	d.made++
	switch fault {
	case faultLostAnswer:
		return core.Result{}, &core.RetryableError{Err: context.DeadlineExceeded}
	case faultLostForGood:
		return core.Result{}, errors.New("simulated error after the change")
	case faultCrash:
		panic(errCrash)
	}
	return result, nil
}

// trouble is what goes wrong in a year, and when.
type trouble struct {
	exports     map[time.Time]devdata.Fault
	partialFrom time.Time
	connectors  []connectorFault // by day
	// rolloverFailed is true once the first try of the rollover met an outage.
	rolloverFailed bool
}

type connectorFault struct {
	from      time.Time // it waits for the first run with enough changes
	kind      yearFault
	directory int
	in        int
}

// planTrouble picks the days. Every kind of fault happens at least once.
func planTrouble(seed uint64, d yearDistrict, students int) *trouble {
	p := &trouble{exports: map[time.Time]devdata.Fault{}, partialFrom: d.partialFrom}
	if !p.partialFrom.IsZero() {
		return p // only that, so that nothing else can hide it
	}
	name := fnv.New64a()
	_, _ = name.Write([]byte(d.name))
	rng := rand.New(rand.NewPCG(seed, name.Sum64()))
	from := time.Date(2026, time.September, 8, 0, 0, 0, 0, time.UTC)
	pick := func(days int) time.Time { return from.AddDate(0, 0, rng.IntN(days)) }

	p.partialFrom = pick(200) // until March, so that nobody has graduated
	for _, fault := range devdata.Faults() {
		day := pick(350) // until the week before the year ends
		for p.exports[day] != devdata.FaultNone || p.partial(day) >= 0 {
			day = pick(350)
		}
		p.exports[day] = fault
	}

	kinds := []yearFault{faultRateLimit, faultError, faultLostAnswer, faultLostForGood, faultUnreadable, faultStop, faultCrash}
	if students >= 500 { // there are enough runs with changes
		kinds = append(kinds, append(slices.Clone(kinds), kinds...)...)
	}
	for _, kind := range kinds {
		p.connectors = append(p.connectors, connectorFault{from: pick(230), kind: kind, directory: rng.IntN(2), in: rng.IntN(3)})
	}
	// The first run makes every account, and so has the most to lose.
	p.connectors = append(p.connectors, connectorFault{from: from.AddDate(0, 0, -7), kind: faultOutage, directory: rng.IntN(2), in: outageAfter})
	slices.SortStableFunc(p.connectors, func(a, b connectorFault) int { return a.from.Compare(b.from) })
	return p
}

// partial returns which of the days with partial exports this is, or -1.
func (p *trouble) partial(day time.Time) int {
	n := int(day.Sub(p.partialFrom).Hours() / 24)
	if day.Before(p.partialFrom) || n >= partialDays {
		return -1
	}
	return n
}

// connectorFault returns the fault for today's run.
func (p *trouble) connectorFault(day time.Time) (connectorFault, bool) {
	if len(p.connectors) == 0 || p.connectors[0].from.After(day) {
		return connectorFault{}, false
	}
	fault := p.connectors[0]
	p.connectors = p.connectors[1:]
	return fault, true
}

// postpone brings back a fault that did not happen, to the next run.
func (p *trouble) postpone(fault connectorFault) {
	fault.in = 0
	p.connectors = append([]connectorFault{fault}, p.connectors...)
}

func (p *trouble) left() []string {
	var left []string
	for _, fault := range p.connectors {
		left = append(left, string(fault.kind))
	}
	if !p.rolloverFailed {
		left = append(left, "an outage during the rollover")
	}
	return left
}
