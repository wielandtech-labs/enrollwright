// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"iter"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Timeline returns the district on every day from September 1, 2026 to August
// 31, 2027. The first day is what Students returns. Nothing changes on
// weekends.
//
// Seniors graduate on June 4, but the SIS shows it only at its rollover on
// July 8, when everyone else moves up a grade and next year's new students
// become active. Marking a whole grade as graduated on its own would drop the
// active students by more than the import limit allows.
func Timeline(n int, seed uint64) (iter.Seq2[time.Time, []core.Student], error) {
	if _, err := newDistrict(n, seed); err != nil {
		return nil, err
	}
	return func(yield func(time.Time, []core.Student) bool) {
		// Start again for each loop, so that every loop sees the same year.
		d, err := newDistrict(n, seed)
		if err != nil {
			return
		}
		y := d.planYear()
		for day := firstDay; !day.After(lastDay); day = day.AddDate(0, 0, 1) {
			// First, so that a student who arrives that day in next year's
			// grade does not move up again.
			if day.Equal(rolloverDay) {
				y.rollOver()
			}
			for _, change := range y.changes[day] {
				change()
			}
			// Changes replace an exit date and never write through it, so a
			// shallow copy is enough.
			if !yield(day, slices.Clone(d.students)) {
				return
			}
		}
	}, nil
}

// year is what will happen to a district. Students are named by their index,
// because the slice that holds them grows.
type year struct {
	*district
	changes  map[time.Time][]func()
	retained map[int]bool
	// entrants start school at the rollover. The value tells whether they
	// start in PK rather than in K.
	entrants map[int]bool
}

func (d *district) planYear() *year {
	y := &year{
		district: d,
		changes:  map[time.Time][]func(){},
		retained: map[int]bool{},
		entrants: map[int]bool{},
	}

	var seniors, others []int
	for i, s := range d.students {
		switch {
		case s.Status == core.StatusPreEnrolled:
			y.on(y.weekday(firstDay.AddDate(0, 0, 1), date(2027, time.January, 29)), func() {
				d.students[i].Status = core.StatusActive
			})
		case s.Status != core.StatusActive:
		case s.Grade == grade12:
			seniors = append(seniors, i)
		default:
			others = append(others, i)
		}
	}

	// MinStudents guarantees three seniors: one transfers out, one repeats the
	// grade and the rest graduate.
	d.rng.Shuffle(len(seniors), func(i, j int) { seniors[i], seniors[j] = seniors[j], seniors[i] })
	y.leave(seniors[0], y.weekday(date(2026, time.October, 1), date(2026, time.October, 30)))
	y.retained[seniors[1]] = true

	d.rng.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
	take := func(percent int) []int {
		count := share(len(others), percent, 2)
		group := others[:count]
		others = others[count:]
		return group
	}
	for _, i := range take(1) {
		y.retained[i] = true
	}
	for _, i := range take(4) {
		y.leave(i, y.weekday(date(2026, time.September, 8), date(2027, time.May, 28)))
	}
	for _, i := range take(1) {
		left := y.weekday(date(2026, time.September, 8), date(2027, time.February, 26))
		y.leave(i, left)
		y.on(y.weekday(left.AddDate(0, 0, 10), left.AddDate(0, 0, 80)), func() {
			s := &d.students[i]
			s.Status = core.StatusActive
			s.ExitDate = nil
			s.ExitReason = ""
		})
	}
	for _, i := range take(2) {
		y.on(y.weekday(date(2026, time.September, 8), date(2027, time.May, 28)), func() {
			s := &d.students[i]
			schools := schoolsFor(s.Grade)
			if s.School == schools[0] {
				s.School = schools[1]
			} else {
				s.School = schools[0]
			}
		})
	}
	for range share(len(d.students), 3, 2) {
		day := y.weekday(date(2026, time.September, 8), lastDay)
		yearEnd := schoolYearEnd
		if !day.Before(rolloverDay) {
			yearEnd++
		}
		y.on(day, func() {
			d.add(d.randomPerson(), grades[d.rng.IntN(len(grades))], yearEnd)
		})
	}

	// About as many students register for next year as will graduate.
	for range len(seniors) - 2 {
		y.on(y.weekday(date(2027, time.March, 1), date(2027, time.June, 30)), func() {
			startsInPK := d.rng.IntN(5) > 0
			start := gradeK
			if startsInPK {
				start = gradePK
			}
			s := d.add(d.randomPerson(), start, schoolYearEnd+1)
			s.Status = core.StatusPreEnrolled
			s.Grade = gradePK // what the SIS shows until the rollover
			y.entrants[len(d.students)-1] = startsInPK
		})
	}
	return y
}

// on plans a change. Changes on one day happen in the order they were planned.
func (y *year) on(day time.Time, change func()) {
	y.changes[day] = append(y.changes[day], change)
}

func (y *year) leave(i int, day time.Time) {
	y.on(day, func() { withdraw(&y.students[i], day) })
}

// weekday returns a random weekday from first to last. There must be one.
func (y *year) weekday(first, last time.Time) time.Time {
	days := int(last.Sub(first).Hours()/24) + 1
	for {
		day := first.AddDate(0, 0, y.rng.IntN(days))
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			return day
		}
	}
}

// rollOver moves the SIS to the next school year. A student who has left keeps
// their last grade.
func (y *year) rollOver() {
	for i := range y.students {
		s := &y.students[i]
		if startsInPK, ok := y.entrants[i]; ok {
			s.Status = core.StatusActive
			if startsInPK {
				continue
			}
		}
		if s.Status != core.StatusActive {
			continue
		}
		if y.retained[i] {
			s.GradYear++
			continue
		}
		next, ok := s.Grade.Next()
		if !ok {
			day := graduationDay
			s.Status = core.StatusInactive
			s.ExitDate = &day
			s.ExitReason = reasonGraduated
			continue
		}
		s.Grade = next
		if schools := schoolsFor(next); schools[0] != s.School && schools[1] != s.School {
			s.School = schools[y.rng.IntN(2)]
		}
	}
}
