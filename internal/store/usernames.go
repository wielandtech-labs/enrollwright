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

// ErrUsernameTaken means a username belongs to another student number.
var ErrUsernameTaken = errors.New("the username belongs to another student")

// Reservation gives a username to one student number for good. A student can
// have several, such as when adopted accounts differ between targets.
type Reservation struct {
	Username      string
	StudentNumber string
	// First and Last are the student's name when their first username was
	// saved. A later import overwrites the student, so this is what a name
	// change is measured against.
	First, Last string
	ReservedAt  time.Time
}

// ReserveUsernames saves every reservation, or none of them. Reserving a
// username again for the same student changes nothing, not even the name saved
// with the first one. If one belongs to another student, ignoring case, it
// returns ErrUsernameTaken.
//
// Errors leave out names and usernames.
func (s *Store) ReserveUsernames(ctx context.Context, reservations []Reservation) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, r := range reservations {
			if err := reserveUsername(ctx, tx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reserve usernames: %w", err)
	}
	return nil
}

func reserveUsername(ctx context.Context, tx *sql.Tx, r Reservation) error {
	if r.Username == "" || r.StudentNumber == "" {
		return errors.New("a username and a student number are required")
	}
	if r.First == "" || r.Last == "" {
		return fmt.Errorf("student number %q: a first and last name are required", r.StudentNumber)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO username_names (student_number, first_name, last_name) VALUES (?, ?, ?)
		ON CONFLICT (student_number) DO NOTHING`, r.StudentNumber, r.First, r.Last); err != nil {
		return err
	}
	key := core.FoldCase(r.Username)
	var owner string
	err := tx.QueryRowContext(ctx,
		"SELECT student_number FROM reserved_usernames WHERE username_key = ?", key).Scan(&owner)
	switch {
	case err == nil && owner == r.StudentNumber:
		return nil
	case err == nil:
		return fmt.Errorf("student number %q: %w (number %q)", r.StudentNumber, ErrUsernameTaken, owner)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO reserved_usernames (username, username_key, student_number, reserved_at)
		VALUES (?, ?, ?, ?)`, r.Username, key, r.StudentNumber, formatTime(r.ReservedAt))
	return err
}

// ReservedUsernames returns every reservation, in the order they were made.
func (v *View) ReservedUsernames(ctx context.Context) ([]Reservation, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT r.username, r.student_number, n.first_name, n.last_name, r.reserved_at
		FROM reserved_usernames r JOIN username_names n USING (student_number)
		ORDER BY r.rowid`)
	if err != nil {
		return nil, fmt.Errorf("read reserved usernames: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure

	var reservations []Reservation
	for rows.Next() {
		var r Reservation
		var reservedAt string
		if err := rows.Scan(&r.Username, &r.StudentNumber, &r.First, &r.Last, &reservedAt); err != nil {
			return nil, fmt.Errorf("read reserved usernames: %w", err)
		}
		if r.ReservedAt, err = time.Parse(timeFormat, reservedAt); err != nil {
			return nil, fmt.Errorf("read reserved usernames: %w", err)
		}
		reservations = append(reservations, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read reserved usernames: %w", err)
	}
	return reservations, nil
}
