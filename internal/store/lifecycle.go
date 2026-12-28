// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PendingDisable is a student whose accounts will be disabled later. It is only a
// record of what the last preview or plan found. Nothing is decided by it.
type PendingDisable struct {
	StudentNumber string
	Due           time.Time // a date; zero if there is no exit date to count from
	Reason        string
	Since         time.Time // when it was first saved; set by SavePendingDisables
}

const kindDisable = "disable"

// SavePendingDisables replaces the whole list. A student who was on it already
// keeps Since.
func (s *Store) SavePendingDisables(ctx context.Context, pending []PendingDisable, now time.Time) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		since, err := pendingSince(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM pending_actions WHERE kind = ?", kindDisable); err != nil {
			return err
		}
		insert, err := tx.PrepareContext(ctx, `
			INSERT INTO pending_actions (student_number, kind, due_on, reason, created_at) VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = insert.Close() }() // the transaction reports any failure
		for _, p := range pending {
			due := ""
			if !p.Due.IsZero() {
				due = p.Due.Format(dateFormat)
			}
			at, ok := since[p.StudentNumber]
			if !ok {
				at = formatTime(now)
			}
			if _, err := insert.ExecContext(ctx, p.StudentNumber, kindDisable, due, p.Reason, at); err != nil {
				return fmt.Errorf("student number %q: %w", p.StudentNumber, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save the pending disables: %w", err)
	}
	return nil
}

func pendingSince(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT student_number, created_at FROM pending_actions WHERE kind = ?", kindDisable)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	since := map[string]string{}
	for rows.Next() {
		var number, at string
		if err := rows.Scan(&number, &at); err != nil {
			return nil, err
		}
		since[number] = at
	}
	return since, rows.Err()
}

// PendingDisables returns the saved list in student number order.
func (v *View) PendingDisables(ctx context.Context) ([]PendingDisable, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT student_number, due_on, reason, created_at FROM pending_actions WHERE kind = ? ORDER BY student_number`, kindDisable)
	if err != nil {
		return nil, fmt.Errorf("read the pending disables: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var pending []PendingDisable
	for rows.Next() {
		var p PendingDisable
		var due, since string
		err := rows.Scan(&p.StudentNumber, &due, &p.Reason, &since)
		if err == nil && due != "" {
			p.Due, err = time.Parse(dateFormat, due)
		}
		if err == nil {
			p.Since, err = time.Parse(timeFormat, since)
		}
		if err != nil {
			return nil, fmt.Errorf("read the pending disables: %w", err)
		}
		pending = append(pending, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pending disables: %w", err)
	}
	return pending, nil
}

// Hold keeps a student's accounts from being disabled for a while.
type Hold struct {
	StudentNumber string
	Until         time.Time // the last day of the hold, at midnight UTC
	Reason        string
	Person        string // who added it
	At            time.Time
}

var (
	// ErrHoldExists means the student has a hold that has not ended.
	ErrHoldExists = errors.New("the student already has a hold")
	// ErrNoHold means the student has no hold that could be removed.
	ErrNoHold = errors.New("the student has no hold")
	// ErrNoStudent means a student number was never imported.
	ErrNoStudent = errors.New("no student with this number was ever imported")
)

// Holds returns the holds that have not ended by today, which is a date at
// midnight UTC, in student number order.
func (v *View) Holds(ctx context.Context, today time.Time) ([]Hold, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT student_number, ends_on, reason, created_by, created_at FROM holds
		WHERE ends_on >= ? ORDER BY student_number`, today.Format(dateFormat))
	if err != nil {
		return nil, fmt.Errorf("read the holds: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var holds []Hold
	for rows.Next() {
		var h Hold
		var until, at string
		err := rows.Scan(&h.StudentNumber, &until, &h.Reason, &h.Person, &at)
		if err == nil {
			h.Until, err = time.Parse(dateFormat, until)
		}
		if err == nil {
			h.At, err = time.Parse(timeFormat, at)
		}
		if err != nil {
			return nil, fmt.Errorf("read the holds: %w", err)
		}
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the holds: %w", err)
	}
	return holds, nil
}

// CheckHold returns ErrNoStudent if the student was never imported. Otherwise it
// reports whether the student has a hold that has not ended by today.
func (v *View) CheckHold(ctx context.Context, studentNumber string, today time.Time) (bool, error) {
	var known, held bool
	err := v.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM students WHERE student_number = ?),
			EXISTS (SELECT 1 FROM holds WHERE student_number = ? AND ends_on >= ?)`,
		studentNumber, studentNumber, today.Format(dateFormat)).Scan(&known, &held)
	if err != nil {
		return false, fmt.Errorf("read the hold: %w", err)
	}
	if !known {
		return false, ErrNoStudent
	}
	return held, nil
}

// AddHold saves a hold in place of one that has ended by today. It fails with
// ErrHoldExists if the student has another.
func (s *Store) AddHold(ctx context.Context, h Hold, today time.Time) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM holds WHERE student_number = ? AND ends_on < ?",
			h.StudentNumber, today.Format(dateFormat)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO holds (student_number, reason, ends_on, created_by, created_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (student_number) DO NOTHING`,
			h.StudentNumber, h.Reason, h.Until.Format(dateFormat), h.Person, formatTime(h.At))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(ErrHoldExists, err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("add the hold: %w", err)
	}
	return nil
}

// RemoveHold ends a hold at once. It fails with ErrNoHold if there is none.
func (s *Store) RemoveHold(ctx context.Context, studentNumber string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM holds WHERE student_number = ?", studentNumber)
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = ErrNoHold
		}
	}
	if err != nil {
		return fmt.Errorf("remove the hold: %w", err)
	}
	return nil
}
