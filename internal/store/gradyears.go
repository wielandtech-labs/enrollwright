// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// GradYear is the saved graduation year of a student for whom the SIS gives none.
// Package rules gives Grade and SchoolYear their meaning.
type GradYear struct {
	StudentNumber string
	Year          int
	Grade         core.Grade // may be unset
	SchoolYear    int        // the year it ends in, or zero
}

// GradYears returns the saved graduation years by student number.
func (v *View) GradYears(ctx context.Context) (map[string]GradYear, error) {
	list, err := queryAll(ctx, v.db, "SELECT student_number, grad_year, grade, school_year FROM graduation_years", nil,
		func(scan func(...any) error) (y GradYear, err error) {
			var grade string
			if err := scan(&y.StudentNumber, &y.Year, &grade, &y.SchoolYear); err != nil || grade == "" {
				return y, err
			}
			y.Grade, err = core.ParseGrade(grade)
			return y, err
		})
	years := make(map[string]GradYear, len(list))
	for _, y := range list {
		years[y.StudentNumber] = y
	}
	return years, wrapped("read the graduation years", err)
}

// SaveGradYears saves graduation years, in place of those that these students had.
func (s *Store) SaveGradYears(ctx context.Context, years []GradYear) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, y := range years {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO graduation_years (student_number, grad_year, grade, school_year) VALUES (?, ?, ?, ?)
				ON CONFLICT (student_number) DO UPDATE SET
					grad_year = excluded.grad_year, grade = excluded.grade, school_year = excluded.school_year`,
				y.StudentNumber, y.Year, y.Grade.String(), y.SchoolYear); err != nil {
				return fmt.Errorf("student number %q: %w", y.StudentNumber, err)
			}
		}
		return nil
	})
	return wrapped("save the graduation years", err)
}
