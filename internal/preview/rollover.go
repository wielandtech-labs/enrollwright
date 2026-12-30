// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// passwordResets collects who gets a new password in each target.
type passwordResets struct {
	students map[config.Target][]string
	targets  []config.Target
	grades   []core.Grade
	given    map[store.PasswordGiven]bool
	turnOn   map[store.PasswordGiven]bool
}

// resets begins with the students whose account is turned on, because they always
// get a new password.
func (p *Preview) resets(ctx context.Context, in Input, turnOn map[config.Target][]string) (*passwordResets, error) {
	r := &passwordResets{students: map[config.Target][]string{}, targets: in.Settings.Targets, turnOn: map[store.PasswordGiven]bool{}}
	for target, numbers := range turnOn {
		r.students[target] = slices.Clone(numbers)
		for _, number := range numbers {
			r.turnOn[store.PasswordGiven{Target: string(target), StudentNumber: number}] = true
		}
	}
	if !in.Rollover || len(in.ResetGrades) == 0 {
		return r, nil
	}
	r.grades = in.ResetGrades
	var err error
	r.given, err = in.Students.RolloverPasswords(ctx, p.Rollover.Year)
	return r, err
}

// add gives a student who should have accounts a new password in each target, if
// the grade is one of those chosen. The plan leaves out targets without an account.
func (r *passwordResets) add(s core.Student) {
	if !slices.Contains(r.grades, s.Grade) {
		return
	}
	for _, target := range r.targets {
		key := store.PasswordGiven{Target: string(target), StudentNumber: s.StudentNumber}
		if !r.given[key] && !r.turnOn[key] {
			r.students[target] = append(r.students[target], s.StudentNumber)
		}
	}
}

// exceptions compares the students with what they were before the summer.
func (p *Preview) exceptions(ctx context.Context, in Input, saved []store.SavedStudent, records []lifecycle.Record, decisions []lifecycle.Decision) ([]rules.ReviewItem, error) {
	if !p.Rollover.Comparable {
		return nil, nil
	}
	schools, err := in.Students.RolloverSchools(ctx)
	if err != nil {
		return nil, err
	}
	years, err := in.Students.GradYears(ctx)
	if err != nil {
		return nil, err
	}
	students := make([]rollover.Student, len(saved))
	for i, s := range saved {
		students[i] = rollover.Student{
			Number: s.StudentNumber, Before: records[i].GradeBefore, SchoolBefore: schools[s.StudentNumber],
			Grade: s.Grade, School: s.School, Active: decisions[i].State == lifecycle.StateOn, Graduated: decisions[i].Graduated,
		}
		// It matters only where students are placed by it. A year from the SIS is used
		// even if there is a saved one.
		if year := years[s.StudentNumber].Year; year == s.GradYear && in.Settings.Placement.Mode == config.PlacementCohort {
			students[i].KeptYear = year
		}
	}
	return rollover.Exceptions(students), nil
}
