// SPDX-License-Identifier: AGPL-3.0-or-later

// Package schedule works out when a run is due. It has no clock: pass the time in.
package schedule

import (
	"fmt"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// Slot is one scheduled time, as the district's wall clock shows it. A run is
// remembered by its slot and not by the instant, so that a change of the clocks
// can't make it run twice.
type Slot struct {
	Day  time.Time // midnight UTC of the date in the district
	Time config.ClockTime
}

const slotFormat = "2006-01-02 15:04"

// String returns the slot in a form that sorts, such as "2027-03-14 05:30".
func (s Slot) String() string { return s.wall().Format(slotFormat) }

// Parse reverses String.
func Parse(text string) (Slot, error) {
	wall, err := time.Parse(slotFormat, text)
	if err != nil {
		return Slot{}, fmt.Errorf("read a scheduled time: %w", err)
	}
	year, month, day := wall.Date()
	return Slot{time.Date(year, month, day, 0, 0, 0, 0, time.UTC), config.ClockTime(wall.Hour()*60 + wall.Minute())}, nil
}

// wall returns what the clock shows, as if the district used UTC.
func (s Slot) wall() time.Time { return s.Day.Add(time.Duration(s.Time) * time.Minute) }

// After reports whether s is a later slot than other.
func (s Slot) After(other Slot) bool { return s.wall().After(other.wall()) }

// In returns when the slot is. If the clock shows that time twice, it is the first
// one. If the clock skips it, it is the first moment after the gap.
func (s Slot) In(zone *time.Location) time.Time {
	wall := s.wall()
	// No zone is a whole day away from UTC, so the slot is after this. Go through the
	// periods between clock changes until one has it.
	at := wall.Add(-24 * time.Hour).In(zone)
	for {
		_, offset := at.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		start, end := at.ZoneBounds()
		if end.IsZero() || candidate.Before(end) {
			if candidate.Before(start) {
				return start // in the gap before this period
			}
			return candidate.In(zone)
		}
		at = end
	}
}

// Latest returns the last slot that has come by now, or false if there are no
// times.
func Latest(times []config.ClockTime, zone *time.Location, now time.Time) (Slot, bool) {
	if len(times) == 0 {
		return Slot{}, false
	}
	year, month, day := now.In(zone).Date()
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	for ; ; date = date.AddDate(0, 0, -1) {
		for _, t := range slices.Backward(times) {
			if slot := (Slot{date, t}); !slot.In(zone).After(now) {
				return slot, true
			}
		}
	}
}

// Due returns the slot to run now, or false if there is none. Handled is the last
// one that was run. However many were missed since, only the latest is due.
func Due(times []config.ClockTime, zone *time.Location, handled Slot, now time.Time) (Slot, bool) {
	latest, ok := Latest(times, zone, now)
	return latest, ok && latest.After(handled)
}

// FromTheFuture reports whether a run was remembered while the server's clock was
// far ahead. Waiting for that time to come again could stop the runs for years.
func FromTheFuture(handled Slot, zone *time.Location, now time.Time) bool {
	return handled.In(zone).After(now.Add(24 * time.Hour))
}
