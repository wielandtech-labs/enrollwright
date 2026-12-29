// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// KnownAccount is the account that a student was last seen to have in a target.
type KnownAccount struct {
	Connector     string // the name that the connector gives its target
	Target        string // its name in the settings
	StudentNumber string
	TargetID      string
}

// SeenAccount is a student's account as a target lists it now.
type SeenAccount struct {
	KnownAccount
	Enabled bool
	// CutOff is the plan whose create made the account but never turned it on, or
	// zero. From now on it counts as created turned off by Enrollwright.
	CutOff int64
}

// ErrNotKnown means no account of the student was ever seen in the target.
var ErrNotKnown = errors.New("no account of the student was seen there before")

// settleTime is how long a directory may still show an account as on after
// Enrollwright turned it off.
const settleTime = time.Hour

const saveKnown = `
	INSERT INTO known_accounts (connector, student_number, target, target_id) VALUES (?, ?, ?, ?)
	ON CONFLICT (connector, student_number) DO UPDATE SET target = excluded.target, target_id = excluded.target_id`

// SaveSeen remembers which accounts students have. An account that is gone is not
// forgotten.
//
// If Enrollwright turned an account off and it is on now, a person turned it on.
// From then on it no longer counts as turned off by Enrollwright. Otherwise, if
// staff suspend it later, it would be turned on again.
func (s *Store) SaveSeen(ctx context.Context, accounts []SeenAccount, now time.Time) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, a := range accounts {
			if _, err := tx.ExecContext(ctx, saveKnown, a.Connector, a.StudentNumber, a.Target, a.TargetID); err != nil {
				return err
			}
			if !a.Enabled {
				if a.CutOff == 0 {
					continue
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO turned_off (connector, target_id, student_number, plan_id, at, created) VALUES (?, ?, ?, ?, ?, TRUE)
					ON CONFLICT (connector, target_id) DO NOTHING`,
					a.Connector, a.TargetID, a.StudentNumber, a.CutOff, formatTime(now)); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM turned_off WHERE connector = ? AND target_id = ? AND at < ?",
				a.Connector, a.TargetID, formatTime(now.Add(-settleTime))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save which accounts students have: %w", err)
	}
	return nil
}

// KnownAccounts returns every known account, sorted.
func (v *View) KnownAccounts(ctx context.Context) ([]KnownAccount, error) {
	rows, err := v.db.QueryContext(ctx, "SELECT connector, target, student_number, target_id FROM known_accounts ORDER BY connector, student_number")
	if err != nil {
		return nil, fmt.Errorf("read which accounts students had: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var accounts []KnownAccount
	for rows.Next() {
		var a KnownAccount
		if err := rows.Scan(&a.Connector, &a.Target, &a.StudentNumber, &a.TargetID); err != nil {
			return nil, fmt.Errorf("read which accounts students had: %w", err)
		}
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which accounts students had: %w", err)
	}
	return accounts, nil
}

// ForgetAccount forgets the student's account in a target, so that they can get a
// new one. It fails with ErrNotKnown if there is none.
func (s *Store) ForgetAccount(ctx context.Context, target, studentNumber string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM known_accounts WHERE target = ? AND student_number = ?", target, studentNumber)
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = ErrNotKnown
		}
	}
	if err != nil {
		return fmt.Errorf("forget the account: %w", err)
	}
	return nil
}

// CutOffCreate is a new account whose create was sent, but never got the answer
// that it was made.
type CutOffCreate struct {
	Connector     string // the name that the connector gives its target
	StudentNumber string
	Username      string
	Email         string
	PlanID        int64
}

// CutOffCreates returns every such create, by the audit log. The account may be
// there, turned off or on, or not at all.
func (v *View) CutOffCreates(ctx context.Context) ([]CutOffCreate, error) {
	creates, err := queryAll(ctx, v.db, `
		SELECT e.target, e.student_number, coalesce(c.after_values ->> 'username', ''), coalesce(c.after_values ->> 'email', ''), e.plan_id
		FROM audit_events e JOIN plan_changes c ON c.plan_id = e.plan_id AND c.change_id = e.change_id
		WHERE e.kind = 'create' AND e.result IN ('started', 'temporary_failure', 'failed')
			AND NOT EXISTS (SELECT 1 FROM audit_events later WHERE later.student_number = e.student_number
				AND later.plan_id = e.plan_id AND later.change_id = e.change_id AND later.id > e.id)
			AND NOT EXISTS (SELECT 1 FROM plan_progress p WHERE p.plan_id = e.plan_id AND p.change_id = e.change_id)
		ORDER BY e.id`, nil,
		func(scan func(...any) error) (c CutOffCreate, err error) {
			err = scan(&c.Connector, &c.StudentNumber, &c.Username, &c.Email, &c.PlanID)
			return c, err
		})
	return creates, wrapped("read which new accounts were cut off", err)
}
