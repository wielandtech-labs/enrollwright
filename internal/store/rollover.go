// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Rollover is what is saved about one year's rollover.
type Rollover struct {
	Year          int
	StartImportID int64  // the import that the starting grades are from, or zero
	State         string // empty, or one that a person's decision led to
	MissedAt      time.Time
	Checks        []RolloverCheck // oldest first
}

// RolloverCheck compares one import with the starting grades.
type RolloverCheck struct {
	ImportID int64
	At       time.Time
	Students int
	MovedUp  int
}

// Rollover returns what is saved for a year, or false if that is nothing.
func (v *View) Rollover(ctx context.Context, year int) (Rollover, bool, error) {
	r := Rollover{Year: year}
	var start sql.NullInt64
	var missedAt string
	err := v.db.QueryRowContext(ctx, "SELECT start_import_id, state, missed_at FROM rollovers WHERE year = ?", year).
		Scan(&start, &r.State, &missedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Rollover{}, false, nil
	}
	r.StartImportID = start.Int64
	if err == nil && missedAt != "" {
		r.MissedAt, err = time.Parse(timeFormat, missedAt)
	}
	if err == nil {
		r.Checks, err = v.rolloverChecks(ctx, year)
	}
	if err != nil {
		return Rollover{}, false, fmt.Errorf("read the rollover of %d: %w", year, err)
	}
	return r, true, nil
}

func (v *View) rolloverChecks(ctx context.Context, year int) ([]RolloverCheck, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT import_id, checked_at, students, moved_up FROM rollover_checks
		WHERE ? = (SELECT max(year) FROM rollovers) ORDER BY id`, year)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var checks []RolloverCheck
	for rows.Next() {
		var c RolloverCheck
		var at string
		if err := rows.Scan(&c.ImportID, &at, &c.Students, &c.MovedUp); err != nil {
			return nil, err
		}
		if c.At, err = time.Parse(timeFormat, at); err != nil {
			return nil, err
		}
		checks = append(checks, c)
	}
	return checks, rows.Err()
}

// StartRollover begins a new year's rollover. It keeps the grade of each student
// who is active in startImport, which must be the latest import, or of nobody if
// that is zero. The grades and checks of earlier years are deleted.
func (s *Store) StartRollover(ctx context.Context, year int, startImport int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM rollover_grades; DELETE FROM rollover_checks"); err != nil {
			return err
		}
		start := sql.NullInt64{Int64: startImport, Valid: startImport != 0}
		if _, err := tx.ExecContext(ctx, "INSERT INTO rollovers (year, start_import_id) VALUES (?, ?)", year, start); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO rollover_grades (student_number, grade)
			SELECT student_number, grade FROM students WHERE last_import_id = ? AND status = ?`, start, string(core.StatusActive))
		return err
	})
	if err != nil {
		return fmt.Errorf("start the rollover of %d: %w", year, err)
	}
	return nil
}

// RolloverGrades returns the starting grades by student number.
func (v *View) RolloverGrades(ctx context.Context) (map[string]core.Grade, error) {
	rows, err := v.db.QueryContext(ctx, "SELECT student_number, grade FROM rollover_grades")
	if err != nil {
		return nil, fmt.Errorf("read the grades before the rollover: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	grades := map[string]core.Grade{}
	for rows.Next() {
		var number, text string
		if err := rows.Scan(&number, &text); err != nil {
			return nil, fmt.Errorf("read the grades before the rollover: %w", err)
		}
		if grades[number], err = core.ParseGrade(text); err != nil {
			return nil, fmt.Errorf("read the grade of student number %q before the rollover: %w", number, err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the grades before the rollover: %w", err)
	}
	return grades, nil
}

// AddRolloverCheck saves how an import compares with the starting grades.
func (s *Store) AddRolloverCheck(ctx context.Context, c RolloverCheck) error {
	if _, err := s.db.ExecContext(ctx, "INSERT INTO rollover_checks (import_id, checked_at, students, moved_up) VALUES (?, ?, ?, ?)",
		c.ImportID, formatTime(c.At), c.Students, c.MovedUp); err != nil {
		return fmt.Errorf("save the rollover check: %w", err)
	}
	return nil
}

// SaveRolloverMissed notes that the audit log has the event for a missed window.
func (s *Store) SaveRolloverMissed(ctx context.Context, year int, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO rollovers (year, missed_at) VALUES (?, ?)
		ON CONFLICT (year) DO UPDATE SET missed_at = excluded.missed_at`, year, formatTime(at)); err != nil {
		return fmt.Errorf("save the missed rollover: %w", err)
	}
	return nil
}

// FirstImport returns the oldest import, or false if there is none.
func (v *View) FirstImport(ctx context.Context) (Import, bool, error) {
	imp, found, err := v.queryImport(ctx, "ORDER BY id LIMIT 1")
	if err != nil {
		return Import{}, false, fmt.Errorf("read the first import: %w", err)
	}
	return imp, found, nil
}
