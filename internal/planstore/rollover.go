// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ErrRolloverOpen means that a rollover is approved or started and can still go
// on. A new import or plan would end it, so there must be neither.
var ErrRolloverOpen = errors.New("a rollover is waiting to be applied")

// RolloverProgress is how far the plans for one year's rollover are.
type RolloverProgress struct {
	// Applied means that all of the last plan was done.
	Applied bool
	// Started means that some of a plan may have been done.
	Started bool
	// Open is the plan that a person approved and that can still be applied, or
	// nil. If Started is true, some of it may have been done.
	Open *Plan
	// ResetGrades holds the grades that get new passwords in a plan that was
	// started, such as "9,10". They are those of the newest one.
	ResetGrades string
}

// ReadRollover returns the progress of a year's rollover. It doesn't need the audit
// key, so it can't notice a plan that was edited. Don't apply a plan because of it.
func ReadRollover(ctx context.Context, view *store.View, settings *config.Settings, year int, now time.Time) (RolloverProgress, error) {
	var progress RolloverProgress
	rows, err := view.RolloverPlans(ctx, year)
	if err != nil || len(rows) == 0 {
		return progress, err
	}
	hash, err := settings.Hash()
	if err != nil {
		return progress, err
	}
	latest, _, err := view.LatestImport(ctx)
	if err != nil {
		return progress, err
	}
	reader := Reader{view: view, settings: hash, now: func() time.Time { return now }}
	for _, row := range rows { // newest first
		p, err := reader.describe(row, latest.ID)
		if err != nil {
			return progress, fmt.Errorf("plan %d: %w", row.ID, err)
		}
		if p.State == StateApplied {
			progress.Applied = true
		}
		if row.StartedAt != "" {
			if !progress.Started {
				progress.ResetGrades = row.ResetGrades
			}
			progress.Started = true
		}
		if progress.Open == nil && (p.State == StateApproved || p.State.started()) {
			progress.Open = &p
		}
	}
	return progress, nil
}

// CheckNoRollover fails with ErrRolloverOpen if a new import or plan would end a
// rollover that a person approved. Call it before each of them, unless they are
// for the rollover itself. It lasts for at most Lifetime.
func CheckNoRollover(ctx context.Context, view *store.View, settings *config.Settings, now time.Time) error {
	// It may be from last year's: the year changes on one day in June.
	for _, year := range []int{now.Year(), now.Year() - 1, now.Year() + 1} {
		progress, err := ReadRollover(ctx, view, settings, year, now)
		if err != nil {
			return err
		}
		if p := progress.Open; p != nil {
			return fmt.Errorf("%w: plan %d is %s, and a new import or plan would end it. Nothing was imported or planned. "+
				"To go on with the rollover, run \"enrollwright rollover apply %d\". Otherwise this works again after %s",
				ErrRolloverOpen, p.ID, p.State, p.ID, p.Expires().In(settings.District.Timezone).Format("January 2, 2006 at 15:04"))
		}
	}
	return nil
}

// FinishRollover ends a year's rollover by a person's decision, although not all of
// it was done. None of its plans can be used after that.
func (s *Store) FinishRollover(ctx context.Context, year int) error {
	rows, err := s.view.RolloverPlans(ctx, year)
	if err != nil {
		return err
	}
	var closed []store.PlanRow
	for _, row := range rows {
		if !State(row.State).Open() || s.check(row) != nil {
			continue // an edited plan can't be used anyway
		}
		if err := s.move(&row, StateExpired, func(p *store.PlanRow) { p.ClosedReason = "a person ended the rollover" }); err != nil {
			return err
		}
		closed = append(closed, row)
	}
	return s.db.FinishRollover(ctx, year, closed)
}
