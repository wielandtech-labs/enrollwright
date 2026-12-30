// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
)

// PlanSnapshotRow is what one target held when a plan was made, exactly as saved.
// Package planstore gives the columns their meaning.
type PlanSnapshotRow struct {
	Target   string
	Accounts []byte
	MAC      []byte
}

// saveSnapshots saves those of a new plan and deletes those of earlier years.
func saveSnapshots(ctx context.Context, tx *sql.Tx, p PlanRow, rows []PlanSnapshotRow) error {
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM plan_snapshots WHERE plan_id IN (SELECT id FROM plans WHERE rollover_year < ?)", p.RolloverYear); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, "INSERT INTO plan_snapshots (plan_id, target, accounts, mac) VALUES (?, ?, ?, ?)",
			p.ID, r.Target, r.Accounts, r.MAC); err != nil {
			return err
		}
	}
	return nil
}

// PlanSnapshots returns what each target held when a plan was made. It returns
// nothing if that was not saved.
func (v *View) PlanSnapshots(ctx context.Context, id int64) ([]PlanSnapshotRow, error) {
	rows, err := queryAll(ctx, v.db, "SELECT target, accounts, mac FROM plan_snapshots WHERE plan_id = ? ORDER BY target", []any{id},
		func(scan func(...any) error) (r PlanSnapshotRow, err error) {
			err = scan(&r.Target, &r.Accounts, &r.MAC)
			return r, err
		})
	return rows, wrapped("read the accounts saved with the plan", err)
}
