// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// ProgressRow says that one change of a plan was made. Package planstore gives
// MAC its meaning. It covers all the other columns.
type ProgressRow struct {
	PlanID   int64
	Position int64
	ChangeID string
	TargetID string // the account's ID and version after the change
	Version  string
	MadeAt   string // see FormatTime
	MAC      []byte
}

// PlanProgress returns the changes of a plan that were made, in order.
func (v *View) PlanProgress(ctx context.Context, planID int64) ([]ProgressRow, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT plan_id, position, change_id, target_id, version, made_at, mac
		FROM plan_progress WHERE plan_id = ? ORDER BY position`, planID)
	if err != nil {
		return nil, fmt.Errorf("read the progress of plan %d: %w", planID, err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var progress []ProgressRow
	for rows.Next() {
		var p ProgressRow
		if err := rows.Scan(&p.PlanID, &p.Position, &p.ChangeID, &p.TargetID, &p.Version, &p.MadeAt, &p.MAC); err != nil {
			return nil, fmt.Errorf("read the progress of plan %d: %w", planID, err)
		}
		progress = append(progress, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the progress of plan %d: %w", planID, err)
	}
	return progress, nil
}

// Switch says that Enrollwright turned an account on or off.
type Switch struct {
	Connector     string // the name that the connector gives its target
	Target        string // its name in the settings
	StudentNumber string
	On            bool
	Created       bool // the account is new, so it was never on; only if On is false
}

// SaveProgress records that a change was made. If the change turned an account on
// or off, turned says so. If it gave the account a password, password says which.
// Otherwise they are nil.
func (s *Store) SaveProgress(ctx context.Context, p ProgressRow, turned *Switch, password *PasswordUse) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plan_progress (plan_id, position, change_id, target_id, version, made_at, mac)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			p.PlanID, p.Position, p.ChangeID, p.TargetID, p.Version, p.MadeAt, p.MAC); err != nil {
			return err
		}
		if password != nil {
			if err := savePasswordUse(ctx, tx, *password); err != nil {
				return err
			}
			if err := replaceReset(ctx, tx, password.PasswordID, password.Connector, p.TargetID); err != nil {
				return err
			}
		}
		if turned != nil && turned.Created {
			if _, err := tx.ExecContext(ctx, saveKnown, turned.Connector, turned.StudentNumber, turned.Target, p.TargetID); err != nil {
				return err
			}
		}
		switch {
		case turned == nil:
			return nil
		case turned.On:
			_, err := tx.ExecContext(ctx, "DELETE FROM turned_off WHERE connector = ? AND target_id = ?", turned.Connector, p.TargetID)
			return err
		default:
			_, err := tx.ExecContext(ctx, `
				INSERT INTO turned_off (connector, target_id, student_number, plan_id, at, created) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (connector, target_id) DO UPDATE SET
					student_number = excluded.student_number, plan_id = excluded.plan_id, at = excluded.at,
					created = excluded.created`,
				turned.Connector, p.TargetID, turned.StudentNumber, p.PlanID, p.MadeAt, turned.Created)
			return err
		}
	})
	if err != nil {
		return fmt.Errorf("save the progress of plan %d: %w", p.PlanID, err)
	}
	return nil
}

// TurnedOff is an account that Enrollwright turned off, or created turned off,
// and has not turned on since. A person may have.
type TurnedOff struct {
	Connector     string // the name that the connector gives its target
	TargetID      string
	StudentNumber string
	Created       bool // Enrollwright created it turned off, and never turned it on
}

// TurnedOff returns every such account, sorted.
func (v *View) TurnedOff(ctx context.Context) ([]TurnedOff, error) {
	rows, err := v.db.QueryContext(ctx, "SELECT connector, target_id, student_number, created FROM turned_off ORDER BY connector, target_id")
	if err != nil {
		return nil, fmt.Errorf("read the accounts that were turned off: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var accounts []TurnedOff
	for rows.Next() {
		var a TurnedOff
		if err := rows.Scan(&a.Connector, &a.TargetID, &a.StudentNumber, &a.Created); err != nil {
			return nil, fmt.Errorf("read the accounts that were turned off: %w", err)
		}
		accounts = append(accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the accounts that were turned off: %w", err)
	}
	return accounts, nil
}

// MayHaveMade reports whether an earlier run of the plan sent this change without
// a clear answer that it was not made. It goes by the audit log.
func (v *View) MayHaveMade(ctx context.Context, planID int64, studentNumber, changeID string) (bool, error) {
	var found bool
	// After a "started" event without a result, or one of the other two, the
	// directory may have made the change.
	err := v.db.QueryRowContext(ctx, `
		SELECT coalesce((
			SELECT result IN ('started', 'ok', 'temporary_failure', 'failed') FROM audit_events
			WHERE student_number = ? AND plan_id = ? AND change_id = ? ORDER BY id DESC LIMIT 1), 0)`,
		studentNumber, planID, changeID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("read the audit log: %w", err)
	}
	return found, nil
}

// EnabledTarget is a target that changes may be written to.
type EnabledTarget struct {
	Target    string // its name in the settings
	Connector string // the name its connector gave it when it was turned on
	Person    string
	At        time.Time
}

// EnabledTargets returns the targets that are on, sorted.
func (v *View) EnabledTargets(ctx context.Context) ([]EnabledTarget, error) {
	rows, err := v.db.QueryContext(ctx, "SELECT target, connector, enabled_by, enabled_at FROM enabled_targets ORDER BY target")
	if err != nil {
		return nil, fmt.Errorf("read which targets are on: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var targets []EnabledTarget
	for rows.Next() {
		var t EnabledTarget
		var at string
		if err := rows.Scan(&t.Target, &t.Connector, &t.Person, &at); err != nil {
			return nil, fmt.Errorf("read which targets are on: %w", err)
		}
		if t.At, err = ParseTime(at); err != nil {
			return nil, fmt.Errorf("read which targets are on: %w", err)
		}
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which targets are on: %w", err)
	}
	return targets, nil
}

// EnableTarget lets changes be written to a target.
func (s *Store) EnableTarget(ctx context.Context, t EnabledTarget) error {
	_, err := s.exec(ctx, `
		INSERT INTO enabled_targets (target, connector, enabled_by, enabled_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (target) DO UPDATE SET
			connector = excluded.connector, enabled_by = excluded.enabled_by, enabled_at = excluded.enabled_at`,
		t.Target, t.Connector, t.Person, formatTime(t.At))
	if err != nil {
		return fmt.Errorf("turn on %s: %w", t.Target, err)
	}
	return nil
}

// DisableTarget stops changes from being written to a target.
func (s *Store) DisableTarget(ctx context.Context, target string) error {
	if _, err := s.exec(ctx, "DELETE FROM enabled_targets WHERE target = ?", target); err != nil {
		return fmt.Errorf("turn off %s: %w", target, err)
	}
	return nil
}
