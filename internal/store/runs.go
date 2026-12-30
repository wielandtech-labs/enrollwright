// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RunReason is why the background service started a run.
type RunReason string

// The known reasons.
const (
	RunSchedule  RunReason = "schedule"
	RunNewExport RunReason = "new_export"
	RunResume    RunReason = "resume" // it goes on with a plan that was cut off
)

// RunOutcome is how a run of the background service ended.
type RunOutcome string

// The known outcomes.
const (
	RunPreviewed     RunOutcome = "previewed" // no target is turned on, so no plan was saved
	RunNothing       RunOutcome = "nothing_to_change"
	RunPlanReady     RunOutcome = "plan_ready"     // for a person to apply
	RunNeedsApproval RunOutcome = "needs_approval" // for a person to approve
	RunApplied       RunOutcome = "applied"
	RunPartial       RunOutcome = "partial"  // some changes were not made
	RunRejected      RunOutcome = "rejected" // the export was
	RunFailed        RunOutcome = "failed"
	RunInterrupted   RunOutcome = "interrupted" // the service was stopped
)

// ServiceRun is one run of the background service.
type ServiceRun struct {
	ID         int64
	Reason     RunReason
	Slot       string // see schedule.Slot; empty unless the reason is RunSchedule
	StartedAt  time.Time
	FinishedAt time.Time  // zero while it runs, or if the program was killed
	Outcome    RunOutcome // empty in the same cases
	Detail     string     // must not say anything about a student
	PlanID     int64      // the plan it made or went on with, or zero
}

// ServiceRuns returns the newest runs first, at most limit.
func (v *View) ServiceRuns(ctx context.Context, limit int) ([]ServiceRun, error) {
	runs, err := v.serviceRuns(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("read the runs of the service: %w", err)
	}
	return runs, nil
}

func (v *View) serviceRuns(ctx context.Context, limit int) (runs []ServiceRun, err error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT id, reason, slot, started_at, finished_at, outcome, detail, coalesce(plan_id, 0)
		FROM service_runs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	for rows.Next() {
		var r ServiceRun
		var started, finished string
		if err := rows.Scan(&r.ID, &r.Reason, &r.Slot, &started, &finished, &r.Outcome, &r.Detail, &r.PlanID); err != nil {
			return nil, err
		}
		if r.StartedAt, err = time.Parse(timeFormat, started); err != nil {
			return nil, err
		}
		if finished != "" {
			if r.FinishedAt, err = time.Parse(timeFormat, finished); err != nil {
				return nil, err
			}
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// StartServiceRun saves that a run began, and returns its ID. It uses the reason,
// the slot, the start and the plan.
func (s *Store) StartServiceRun(ctx context.Context, r ServiceRun) (id int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `
			INSERT INTO service_runs (reason, slot, started_at, plan_id) VALUES (?, ?, ?, nullif(?, 0)) RETURNING id`,
			r.Reason, r.Slot, formatTime(r.StartedAt), r.PlanID).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("save the start of the run: %w", err)
	}
	return id, nil
}

// SetServiceRunPlan saves which plan a run is about to apply. After a crash, the
// service finds it there.
func (s *Store) SetServiceRunPlan(ctx context.Context, id, planID int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE service_runs SET plan_id = ? WHERE id = ?", planID, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("save the plan of the run: %w", err)
	}
	return nil
}

// FinishServiceRun saves how a run ended. Unless it was interrupted, its slot
// needs no other run.
func (s *Store) FinishServiceRun(ctx context.Context, r ServiceRun) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var slot string
		if err := tx.QueryRowContext(ctx, `
			UPDATE service_runs SET finished_at = ?, outcome = ?, detail = ?, plan_id = nullif(?, 0)
			WHERE id = ? RETURNING slot`,
			formatTime(r.FinishedAt), r.Outcome, r.Detail, r.PlanID, r.ID).Scan(&slot); err != nil {
			return err
		}
		if slot == "" || r.Outcome == RunInterrupted {
			return nil
		}
		return saveHandledSlot(ctx, tx, slot)
	})
	if err != nil {
		return fmt.Errorf("save the end of the run: %w", err)
	}
	return nil
}

// HandledSlot returns the last scheduled time that needs no run any more, or an
// empty text if the schedule was never used.
func (v *View) HandledSlot(ctx context.Context) (string, error) {
	var slot string
	err := v.db.QueryRowContext(ctx, "SELECT handled FROM service_schedule").Scan(&slot)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read the last scheduled run: %w", err)
	}
	return slot, nil
}

// SetHandledSlot is for a schedule that starts or changes: times that have passed
// already need no run.
func (s *Store) SetHandledSlot(ctx context.Context, slot string) error {
	if err := s.inTx(ctx, func(tx *sql.Tx) error { return saveHandledSlot(ctx, tx, slot) }); err != nil {
		return fmt.Errorf("save the start of the schedule: %w", err)
	}
	return nil
}

func saveHandledSlot(ctx context.Context, tx *sql.Tx, slot string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO service_schedule (id, handled) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET handled = excluded.handled`, slot)
	return err
}
