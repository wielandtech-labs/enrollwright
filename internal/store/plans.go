// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrNoPlan means there is no plan with that ID.
var ErrNoPlan = errors.New("there is no such plan")

// PlanRow is one row of the plans table, exactly as saved. Package planstore
// gives the columns their meaning, and MAC covers all the others.
type PlanRow struct {
	ID             int64
	CreatedAt      string // see FormatTime, as for the other times
	CreatedBy      string
	State          string
	ImportID       int64
	SettingsHash   string
	TargetNames    string // a JSON object
	ChangeCount    int64
	Limits         string // JSON lists, as are the next two
	Review         string
	GroupNames     string
	ApprovedBy     string
	ApprovedAt     string
	ApprovalReason string
	StartedAt      string
	ClosedBy       string
	ClosedReason   string
	KeyID          string
	Servers        string // a JSON object
	ChangesMAC     []byte
	SchoolYear     int64  // zero if nobody said which
	RolloverYear   int64  // zero if the plan is not for a rollover
	ResetGrades    string // such as "9,10"
	MAC            []byte
}

// PlanChangeRow is one change of a plan, exactly as saved.
type PlanChangeRow struct {
	Position      int64 // 1, 2, 3 and so on
	ChangeID      string
	Target        string
	Kind          string
	StudentNumber string
	TargetID      string
	Before, After string // JSON objects
	BaseVersion   string
	Reason        string
}

const planColumns = `id, created_at, created_by, state, coalesce(import_id, 0), settings_hash, target_names, change_count, limits, review,
	group_names, approved_by, approved_at, approval_reason, started_at, closed_by, closed_reason, key_id, servers, changes_mac, school_year, rollover_year, reset_grades, mac`

func scanPlan(scan func(...any) error) (PlanRow, error) {
	var p PlanRow
	err := scan(&p.ID, &p.CreatedAt, &p.CreatedBy, &p.State, &p.ImportID, &p.SettingsHash, &p.TargetNames, &p.ChangeCount, &p.Limits, &p.Review,
		&p.GroupNames, &p.ApprovedBy, &p.ApprovedAt, &p.ApprovalReason, &p.StartedAt, &p.ClosedBy, &p.ClosedReason,
		&p.KeyID, &p.Servers, &p.ChangesMAC, &p.SchoolYear, &p.RolloverYear, &p.ResetGrades, &p.MAC)
	return p, err
}

// Plans returns every plan, newest first, without its changes.
func (v *View) Plans(ctx context.Context) ([]PlanRow, error) {
	plans, err := queryAll(ctx, v.db, "SELECT "+planColumns+" FROM plans ORDER BY id DESC", nil, scanPlan)
	return plans, wrapped("read the plans", err)
}

// RolloverPlans returns the plans for the rollover of a year, newest first,
// without their changes.
func (v *View) RolloverPlans(ctx context.Context, year int) ([]PlanRow, error) {
	plans, err := queryAll(ctx, v.db, "SELECT "+planColumns+" FROM plans WHERE rollover_year = ? ORDER BY id DESC", []any{year}, scanPlan)
	return plans, wrapped("read the rollover plans", err)
}

// Plan returns one plan without its changes, or ErrNoPlan.
func (v *View) Plan(ctx context.Context, id int64) (PlanRow, error) {
	p, err := scanPlan(v.db.QueryRowContext(ctx, "SELECT "+planColumns+" FROM plans WHERE id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoPlan
	}
	if err != nil {
		return PlanRow{}, fmt.Errorf("read plan %d: %w", id, err)
	}
	return p, nil
}

// PlanChanges returns the changes of a plan in order.
func (v *View) PlanChanges(ctx context.Context, id int64) ([]PlanChangeRow, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT position, change_id, target, kind, student_number, target_id, before_values, after_values, base_version, reason
		FROM plan_changes WHERE plan_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, fmt.Errorf("read the changes of plan %d: %w", id, err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var changes []PlanChangeRow
	for rows.Next() {
		var c PlanChangeRow
		if err := rows.Scan(&c.Position, &c.ChangeID, &c.Target, &c.Kind, &c.StudentNumber, &c.TargetID,
			&c.Before, &c.After, &c.BaseVersion, &c.Reason); err != nil {
			return nil, fmt.Errorf("read the changes of plan %d: %w", id, err)
		}
		changes = append(changes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the changes of plan %d: %w", id, err)
	}
	return changes, nil
}

// NewPlanRows is what SavePlan saves once the new plan's ID is known.
type NewPlanRows struct {
	Plan      PlanRow
	Replaced  []PlanRow // earlier plans, with their new states
	Snapshots []PlanSnapshotRow
}

// SavePlan saves a new plan, the usernames that it gives and the new states of
// the plans that it replaces, or nothing at all. Fill gets the new plan's ID.
func (s *Store) SavePlan(ctx context.Context, usernames []Reservation, changes []PlanChangeRow, fill func(id int64) (NewPlanRows, error)) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// The ID has to be known first, because the codes cover it. This is the
		// one that AUTOINCREMENT would give.
		var id int64
		err := tx.QueryRowContext(ctx, `
			SELECT max(coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'plans'), 0),
			           coalesce((SELECT max(id) FROM plans), 0)) + 1`).Scan(&id)
		if err != nil {
			return err
		}
		rows, err := fill(id)
		if err != nil {
			return err
		}
		p := rows.Plan
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plans (id, created_at, created_by, state, import_id, settings_hash, target_names, change_count, limits, review,
				group_names, approved_by, approved_at, approval_reason, started_at, closed_by, closed_reason, key_id, servers, changes_mac, school_year, rollover_year, reset_grades, mac)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, p.CreatedAt, p.CreatedBy, p.State, p.ImportID, p.SettingsHash, p.TargetNames, p.ChangeCount, p.Limits, p.Review,
			p.GroupNames, p.ApprovedBy, p.ApprovedAt, p.ApprovalReason, p.StartedAt, p.ClosedBy, p.ClosedReason,
			p.KeyID, p.Servers, p.ChangesMAC, p.SchoolYear, p.RolloverYear, p.ResetGrades, p.MAC); err != nil {
			return err
		}
		insert, err := tx.PrepareContext(ctx, `
			INSERT INTO plan_changes (plan_id, position, change_id, target, kind, student_number, target_id,
				before_values, after_values, base_version, reason)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = insert.Close() }() // the transaction reports any failure
		for _, c := range changes {
			if _, err := insert.ExecContext(ctx, id, c.Position, c.ChangeID, c.Target, c.Kind, c.StudentNumber, c.TargetID,
				c.Before, c.After, c.BaseVersion, c.Reason); err != nil {
				return fmt.Errorf("change %d: %w", c.Position, err)
			}
		}
		for _, r := range usernames {
			if err := reserveUsername(ctx, tx, r); err != nil {
				return err
			}
		}
		if err := saveSnapshots(ctx, tx, p, rows.Snapshots); err != nil {
			return err
		}
		return updatePlans(ctx, tx, rows.Replaced)
	})
	if err != nil {
		return fmt.Errorf("save the plan: %w", err)
	}
	return nil
}

// UpdatePlans saves everything about these plans that can change after they are
// made, and adds names to the groups of earlier runs. It does all of it or none.
func (s *Store) UpdatePlans(ctx context.Context, plans []PlanRow, groups []string) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, name := range groups {
			if _, err := tx.ExecContext(ctx, "INSERT INTO earlier_groups (name) VALUES (?) ON CONFLICT DO NOTHING", name); err != nil {
				return err
			}
		}
		return updatePlans(ctx, tx, plans)
	})
	if err != nil {
		return fmt.Errorf("update the plan: %w", err)
	}
	return nil
}

func updatePlans(ctx context.Context, tx *sql.Tx, plans []PlanRow) error {
	for _, p := range plans {
		res, err := tx.ExecContext(ctx, `
			UPDATE plans SET state = ?, approved_by = ?, approved_at = ?, approval_reason = ?, started_at = ?,
				closed_by = ?, closed_reason = ?, mac = ?
			WHERE id = ?`,
			p.State, p.ApprovedBy, p.ApprovedAt, p.ApprovalReason, p.StartedAt, p.ClosedBy, p.ClosedReason, p.MAC, p.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(fmt.Errorf("plan %d was not updated", p.ID), err)
		}
	}
	return nil
}

// EarlierGroups returns the group names that the settings gave in earlier runs,
// sorted.
func (v *View) EarlierGroups(ctx context.Context) ([]string, error) {
	rows, err := v.db.QueryContext(ctx, "SELECT name FROM earlier_groups ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("read the groups of earlier runs: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read the groups of earlier runs: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the groups of earlier runs: %w", err)
	}
	return names, nil
}
