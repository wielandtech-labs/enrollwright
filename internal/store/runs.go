// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RunReason is why a run started.
type RunReason string

// The known reasons.
const (
	RunSchedule  RunReason = "schedule"
	RunNewExport RunReason = "new_export"
	RunResume    RunReason = "resume" // it goes on with a plan that was cut off
	RunPerson    RunReason = "person" // someone asked for it on the dashboard
)

// RunJob is what a person asked a run to do.
type RunJob string

// The known jobs.
const (
	JobPlan         RunJob = "plan"
	JobRolloverPlan RunJob = "rollover_plan"
	JobApply        RunJob = "apply" // also for the rollover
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
	RunStopped       RunOutcome = "stopped"     // a person stopped the run
	// RunNeedsYear means that the SIS has not clearly moved, so a person has to say
	// that it did.
	RunNeedsYear RunOutcome = "needs_school_year"
)

// RunOutcomes lists every RunOutcome.
var RunOutcomes = []RunOutcome{
	RunPreviewed, RunNothing, RunPlanReady, RunNeedsApproval, RunApplied, RunPartial,
	RunRejected, RunFailed, RunInterrupted, RunStopped, RunNeedsYear,
}

// ServiceRun is one run of the background service.
type ServiceRun struct {
	ID         int64
	Reason     RunReason
	Slot       string // see schedule.Slot; empty unless the reason is RunSchedule
	StartedAt  time.Time
	FinishedAt time.Time  // zero while it runs, or if the program was killed
	Outcome    RunOutcome // empty while it runs, or if the program was killed and has not started again
	Detail     string     // must not say anything about a student
	PlanID     int64      // the plan it made or went on with, or zero
	Person     string     // who asked for it; empty unless the reason is RunPerson
	Job        RunJob     // empty in the same cases
}

// RunSkip is an account or OU that a run did not do everything for.
type RunSkip struct {
	StudentNumber string // empty for an OU
	Target        string // the connector's name
	Kind          string // the first change that was not made
	Reason        string // must not have a directory's own message in it
	Changes       int    // how many changes were not made
}

// ServiceRun returns one run.
func (v *View) ServiceRun(ctx context.Context, id int64) (r ServiceRun, found bool, err error) {
	runs, err := v.serviceRuns(ctx, "WHERE id = ?", id)
	if err != nil || len(runs) == 0 {
		return ServiceRun{}, false, wrapped("read a run of the service", err)
	}
	return runs[0], true, nil
}

// LastRunOf returns the newest run that a person started for a job.
func (v *View) LastRunOf(ctx context.Context, job RunJob) (r ServiceRun, found bool, err error) {
	runs, err := v.serviceRuns(ctx, "WHERE job = ? ORDER BY id DESC LIMIT 1", job)
	if err != nil || len(runs) == 0 {
		return ServiceRun{}, false, wrapped("read the last run of the service", err)
	}
	return runs[0], true, nil
}

// RunTotals sums up the runs of the service.
type RunTotals struct {
	Ended map[RunOutcome]int64
	// Last is the newest run whose end is known, or empty.
	Last ServiceRun
	// LastNotMade is how many changes RunSkips has for Last.
	LastNotMade int64
	// LastGood is when a run last ended without a problem, or zero.
	LastGood time.Time
}

// RunTotals sums up every run. Runs are never deleted, so the counts only grow.
func (v *View) RunTotals(ctx context.Context) (RunTotals, error) {
	failed := func(err error) (RunTotals, error) { return RunTotals{}, wrapped("sum up the runs of the service", err) }
	type count struct {
		outcome RunOutcome
		runs    int64
	}
	counts, err := queryAll(ctx, v.db, "SELECT outcome, count(*) FROM service_runs WHERE outcome <> '' GROUP BY outcome", nil,
		func(scan func(...any) error) (c count, err error) { return c, scan(&c.outcome, &c.runs) })
	if err != nil {
		return failed(err)
	}
	totals := RunTotals{Ended: map[RunOutcome]int64{}}
	for _, c := range counts {
		totals.Ended[c.outcome] = c.runs
	}
	last, err := v.serviceRuns(ctx, "WHERE finished_at <> '' ORDER BY id DESC LIMIT 1")
	if err != nil || len(last) == 0 {
		return totals, wrapped("sum up the runs of the service", err)
	}
	totals.Last = last[0]
	if err := v.db.QueryRowContext(ctx, "SELECT coalesce(sum(changes), 0) FROM service_run_skips WHERE run_id = ?", totals.Last.ID).Scan(&totals.LastNotMade); err != nil {
		return failed(err)
	}
	good, err := v.serviceRuns(ctx, "WHERE finished_at <> '' AND outcome IN (?, ?, ?, ?, ?) ORDER BY id DESC LIMIT 1",
		RunPreviewed, RunNothing, RunPlanReady, RunNeedsApproval, RunApplied)
	if err != nil {
		return failed(err)
	}
	if len(good) > 0 {
		totals.LastGood = good[0].FinishedAt
	}
	return totals, nil
}

// RunSkips returns what a run did not do.
func (v *View) RunSkips(ctx context.Context, id int64) ([]RunSkip, error) {
	skips, err := queryAll(ctx, v.db, "SELECT student_number, target, kind, reason, changes FROM service_run_skips WHERE run_id = ? ORDER BY position", []any{id},
		func(scan func(...any) error) (s RunSkip, err error) {
			return s, scan(&s.StudentNumber, &s.Target, &s.Kind, &s.Reason, &s.Changes)
		})
	return skips, wrapped("read what a run did not do", err)
}

// PlanCounts returns how many changes a plan has and how many are made. It is fast,
// but doesn't notice a plan that was edited.
func (v *View) PlanCounts(ctx context.Context, planID int64) (made, total int, err error) {
	err = v.db.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM plan_progress WHERE plan_id = ?1), (SELECT count(*) FROM plan_changes WHERE plan_id = ?1)`, planID).Scan(&made, &total)
	return made, total, wrapped("count the changes of a plan", err)
}

// ServiceRuns returns the newest runs first, at most limit. Without a limit, it is
// negative.
func (v *View) ServiceRuns(ctx context.Context, limit int) ([]ServiceRun, error) {
	runs, err := v.serviceRuns(ctx, "ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("read the runs of the service: %w", err)
	}
	return runs, nil
}

func (v *View) serviceRuns(ctx context.Context, which string, args ...any) (runs []ServiceRun, err error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT id, reason, slot, started_at, finished_at, outcome, detail, coalesce(plan_id, 0), person, job
		FROM service_runs `+which, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	for rows.Next() {
		var r ServiceRun
		var started, finished string
		if err := rows.Scan(&r.ID, &r.Reason, &r.Slot, &started, &finished, &r.Outcome, &r.Detail, &r.PlanID, &r.Person, &r.Job); err != nil {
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
// the slot, the start, the plan, the person and the job. A run before it that has no
// end was cut off, because the lock allows only one at a time.
func (s *Store) StartServiceRun(ctx context.Context, r ServiceRun) (id int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := closeCutOffRuns(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `
			INSERT INTO service_runs (reason, slot, started_at, plan_id, person, job) VALUES (?, ?, ?, nullif(?, 0), ?, ?) RETURNING id`,
			r.Reason, r.Slot, formatTime(r.StartedAt), r.PlanID, r.Person, r.Job).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("save the start of the run: %w", err)
	}
	return id, nil
}

// CloseCutOffRuns marks the runs that a crash ended as interrupted. They keep an
// empty end, because nobody knows it.
func (s *Store) CloseCutOffRuns(ctx context.Context) error {
	return wrapped("mark the runs that were cut off", s.inTx(ctx, func(tx *sql.Tx) error { return closeCutOffRuns(ctx, tx) }))
}

func closeCutOffRuns(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "UPDATE service_runs SET outcome = ?, detail = ? WHERE outcome = ''",
		RunInterrupted, "The service stopped suddenly during this run.")
	return err
}

// SaveRunSkips saves what a run did not do.
func (s *Store) SaveRunSkips(ctx context.Context, id int64, skips []RunSkip) error {
	return wrapped("save what the run did not do", s.inTx(ctx, func(tx *sql.Tx) error {
		insert, err := tx.PrepareContext(ctx, `
			INSERT INTO service_run_skips (run_id, position, student_number, target, kind, reason, changes) VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = insert.Close() }() // the transaction reports any failure
		for i, skip := range skips {
			if _, err := insert.ExecContext(ctx, id, i+1, skip.StudentNumber, skip.Target, skip.Kind, skip.Reason, skip.Changes); err != nil {
				return err
			}
		}
		return nil
	}))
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
