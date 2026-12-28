// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Limits on the size of a district. The minimum leaves room for every hard
// case. The maximum keeps student numbers at six digits.
const (
	MinStudents = 50
	MaxStudents = 200_000
)

// The school year that is generated. It is fixed, so that output never depends
// on the day it is made.
const schoolYearEnd = 2027

var (
	firstDay      = date(2026, time.September, 1)
	graduationDay = date(2027, time.June, 4)
	rolloverDay   = date(2027, time.July, 8)
	lastDay       = date(2027, time.August, 31)
)

// Exit reasons, as a mapped export gives them.
const (
	reasonGraduated   = "graduated"
	reasonTransferred = "T1"
)

// Two schools for each level, so that a student can change schools without
// changing grade.
var (
	elementarySchools = [2]string{"100", "110"}
	middleSchools     = [2]string{"200", "210"}
	highSchools       = [2]string{"300", "310"}
)

// grades holds PK, K and 1 to 12, in order.
var grades = allGrades()

func allGrades() []core.Grade {
	g, err := core.ParseGrade("PK")
	if err != nil {
		panic(err) // PK is a constant that core documents
	}
	list := []core.Grade{g}
	for next, ok := g.Next(); ok; next, ok = next.Next() {
		list = append(list, next)
	}
	return list
}

var (
	gradePK = grades[0]
	gradeK  = grades[1]
	grade6  = grades[7]
	grade9  = grades[10]
	grade12 = grades[13]
)

func date(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

// Students returns a district of n students as it stands on the first day of
// the generated year. A few are inactive or pre-enrolled.
func Students(n int, seed uint64) ([]core.Student, error) {
	d, err := newDistrict(n, seed)
	if err != nil {
		return nil, err
	}
	return d.students, nil
}

type district struct {
	rng        *rand.Rand
	students   []core.Student
	lastNumber int
}

func newDistrict(n int, seed uint64) (*district, error) {
	if n < MinStudents || n > MaxStudents {
		return nil, fmt.Errorf("the number of students must be from %d to %d", MinStudents, MaxStudents)
	}
	d := &district{
		rng:        rand.New(rand.NewPCG(seed, 0)),
		students:   make([]core.Student, 0, n),
		lastNumber: 1000,
	}
	inactive := share(n, 4, 1)
	preEnrolled := share(n, 2, 1)
	active := n - inactive - preEnrolled

	for i, g := range d.dealGrades(active) {
		p := d.randomPerson()
		if i < len(hardNames) {
			p = hardNames[i]
		}
		d.add(p, g, schoolYearEnd)
	}
	for range inactive {
		// They left during the school year before.
		s := d.add(d.randomPerson(), grades[d.rng.IntN(len(grades))], schoolYearEnd-1)
		withdraw(s, firstDay.AddDate(0, 0, -90-d.rng.IntN(200)))
	}
	for range preEnrolled {
		s := d.add(d.randomPerson(), grades[d.rng.IntN(2)], schoolYearEnd)
		s.Status = core.StatusPreEnrolled
	}
	return d, nil
}

// share returns a percentage of n, but at least minimum.
func share(n, percent, minimum int) int {
	return max(n*percent/100, minimum)
}

// dealGrades spreads n students evenly over the grades, in random order. The
// students who share a name are all dealt grade 9.
func (d *district) dealGrades(n int) []core.Grade {
	deck := make([]core.Grade, n)
	for i := range deck {
		deck[i] = grades[i%len(grades)]
	}
	d.rng.Shuffle(n, func(i, j int) { deck[i], deck[j] = deck[j], deck[i] })
	for i := range sharedNames {
		// MinStudents guarantees at least three students in every grade.
		j := i + slices.Index(deck[i:], grade9)
		deck[i], deck[j] = deck[j], deck[i]
	}
	return deck
}

func (d *district) randomPerson() person {
	p := person{first: d.pick(firstNames), last: d.pick(lastNames)}
	if d.rng.IntN(4) > 0 {
		p.middle = d.pick(firstNames)
	}
	if d.rng.IntN(20) == 0 {
		p.preferred = d.pick(firstNames)
	}
	return p
}

func (d *district) pick(from []string) string {
	return from[d.rng.IntN(len(from))]
}

// add enrolls a new active student. The pointer is good until the next call.
func (d *district) add(p person, g core.Grade, yearEnd int) *core.Student {
	d.lastNumber += 1 + d.rng.IntN(3)
	gradYear, err := core.GradYear(g, yearEnd)
	if err != nil {
		panic(err) // every grade and year used here is a valid constant
	}
	d.students = append(d.students, core.Student{
		StudentNumber: fmt.Sprintf("%06d", d.lastNumber),
		Status:        core.StatusActive,
		First:         p.first,
		Middle:        p.middle,
		Last:          p.last,
		Preferred:     p.preferred,
		Grade:         g,
		School:        schoolsFor(g)[d.rng.IntN(2)],
		GradYear:      gradYear,
	})
	return &d.students[len(d.students)-1]
}

func schoolsFor(g core.Grade) [2]string {
	switch {
	case g.Compare(grade6) < 0:
		return elementarySchools
	case g.Compare(grade9) < 0:
		return middleSchools
	default:
		return highSchools
	}
}

func withdraw(s *core.Student, day time.Time) {
	s.Status = core.StatusInactive
	s.ExitDate = &day
	s.ExitReason = reasonTransferred
}
