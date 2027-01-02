// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const (
	kindStartRun audit.Kind = "start_run" // a person started a run on the dashboard
	kindStopRun  audit.Kind = "stop_run"  // a person stopped a run there
)

// currentRun is the run that is being carried out, if there is one.
type currentRun struct {
	mu      sync.Mutex
	id      int64 // or zero
	cancel  context.CancelFunc
	stopper string // the person who stopped it, or empty
}

func (c *currentRun) begin(id int64, cancel context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.id, c.cancel, c.stopper = id, cancel, ""
}

func (c *currentRun) end() { c.begin(0, nil) }

// ID returns the run's ID, or zero if there is none now.
func (c *currentRun) ID() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id
}

func (c *currentRun) stoppedBy() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopper
}

// stop ends a run after its current change. It returns false if the run isn't going.
func (c *currentRun) stop(id int64, person string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id == 0 || c.id != id {
		return false
	}
	if c.stopper == "" {
		c.stopper = person
		c.cancel()
	}
	return true
}

// runRequest is a run that a person asks for.
type runRequest struct {
	web.RunForm
	ctx    context.Context // ends when the person has waited long enough for the start
	answer chan runAnswer  // has room for one
}

type runAnswer struct {
	web.StartedRun
	err error
}

// ask starts a run for a person, and returns once it is saved. The run goes on after
// that. If another run is going, or has started since the person's page was made, it
// returns that one.
func (s *scheduler) ask(ctx context.Context, form web.RunForm) (web.StartedRun, error) {
	request := &runRequest{RunForm: form, ctx: ctx, answer: make(chan runAnswer, 1)}
	for sent := false; !sent; {
		if id := s.now.ID(); id != 0 {
			return web.StartedRun{ID: id}, nil
		}
		select {
		case s.requests <- request:
			sent = true
		case <-s.ended:
			return web.StartedRun{}, errStopping
		case <-ctx.Done():
			return web.StartedRun{}, web.ErrBusy
		case <-time.After(lockPoll): // a run may have started
		}
	}
	// The scheduler always answers, soon after the context ends at the latest.
	a := <-request.answer
	return a.StartedRun, a.err
}

const errStopping = web.Refusal("Enrollwright is stopping, so nothing was started.")

// answer starts a run that a person asked for and carries it out.
func (s *scheduler) answer(ctx context.Context, request *runRequest) {
	answered := false
	reply := func(run web.StartedRun, err error) {
		if !answered {
			answered = true
			request.answer <- runAnswer{run, err}
		}
	}
	run, err := s.startFor(ctx, request, func(id int64) { reply(web.StartedRun{ID: id, New: true}, nil) })
	if answered && err != nil {
		s.problems.Print(reasonOf(err))
	}
	reply(run, err)
}

// startFor returns after the run. It calls began when the run has started, and what it
// returns counts only if it didn't.
func (s *scheduler) startFor(ctx context.Context, request *runRequest, began func(id int64)) (_ web.StartedRun, err error) {
	fail := func(err error) (web.StartedRun, error) { return web.StartedRun{}, err }
	if ctx.Err() != nil {
		return fail(errStopping)
	}
	if s.load(); s.mistake != nil {
		return fail(web.Refusal("The settings have a mistake, so nothing was started. On the server, run \"enrollwright config check\"."))
	}
	keys, err := secrets.Open(s.files.secrets)
	if err != nil {
		return fail(err)
	}
	db, err := openWhenFree(request.ctx, s.files.database)
	if err != nil {
		if request.ctx.Err() != nil {
			err = web.ErrBusy
		}
		return fail(err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	last, err := db.ServiceRuns(ctx, 1)
	if err != nil {
		return fail(err)
	}
	if len(last) > 0 && last[0].ID != request.Newest {
		return web.StartedRun{ID: last[0].ID}, nil
	}
	if err := s.refuse(ctx, db, keys, request.RunForm); err != nil {
		return fail(err)
	}

	run := store.ServiceRun{Reason: store.RunPerson, Person: request.Person, Job: request.Job, PlanID: request.Plan}
	event := audit.Event{Kind: kindStartRun, PlanID: request.Plan, Person: request.Person}
	do := s.apply
	switch request.Job {
	case store.JobApply:
		event.Reason = "Apply a plan, or go on with it."
	case store.JobPlan:
		event.Reason = "Import the export and make a plan."
		do = s.planFor(request.RunForm)
	case store.JobRolloverPlan:
		event.Reason = "Import the export and make a plan for the rollover."
		do = s.planFor(request.RunForm)
	default:
		return fail(fmt.Errorf("unknown job %q", request.Job))
	}
	if err := s.record(ctx, db, event); err != nil {
		return fail(err)
	}
	return fail(s.carryOut(ctx, db, run, do, began))
}

// record saves an audit event about a run.
func (s *scheduler) record(ctx context.Context, db *store.Store, event audit.Event) error {
	keys, err := secrets.Open(s.files.secrets)
	if err != nil {
		return err
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	event.Result = audit.ResultOK
	return log.Record(ctx, event)
}

// refuse says why a run can't start, if that is known before it. The run itself checks
// all of it again.
func (s *scheduler) refuse(ctx context.Context, db *store.Store, keys *secrets.Store, form web.RunForm) error {
	switch form.Job {
	case store.JobPlan:
		err := planstore.CheckNoRollover(ctx, &db.View, s.settings, time.Now())
		if errors.Is(err, planstore.ErrRolloverOpen) {
			return web.Refusal("A rollover plan is approved or has started, and a new import or plan would end it. Nothing was started. Go on with the rollover first. Its plan expires after 24 hours.")
		}
		return err
	case store.JobRolloverPlan:
		status, err := rollover.Load(ctx, &db.View, s.settings, time.Now())
		if err != nil {
			return err
		}
		if problem := status.Problem(); problem != "" {
			return web.Refusal(fmt.Sprintf("There can be no rollover plan now: %s. Nothing was started.", problem))
		}
		return nil
	}
	plans, err := planstore.Open(ctx, db, keys, s.settings, time.Now)
	if err != nil {
		return err
	}
	p, err := plans.Get(ctx, form.Plan)
	switch {
	case errors.Is(err, planstore.ErrEdited), errors.Is(err, planstore.ErrOtherKey):
		return refusePlan(form.Plan, err)
	case err != nil:
		return err
	}
	switch p.State {
	case planstore.StateReady, planstore.StateApproved, planstore.StateApplying, planstore.StatePartial:
		return nil
	case planstore.StateNeedsApproval:
		return web.Refusal(fmt.Sprintf("Plan %d needs approval first. Nothing was changed.", p.ID))
	case planstore.StateExpired:
		return refuseExpired(p.Plan, "applied")
	}
	return web.Refusal(fmt.Sprintf("Plan %d can't be applied, because it is %s. Nothing was changed.", p.ID, p.State))
}

// mostNotes is how many warnings a run's page shows. The service's messages have all.
const mostNotes = 12

// planFor imports the export and makes the plan that a person asked for. It never
// applies it.
func (s *scheduler) planFor(form web.RunForm) work {
	return func(ctx context.Context, db *store.Store, r *store.ServiceRun) error {
		keys, err := secrets.Open(s.files.secrets)
		if err != nil {
			return err
		}
		// The service doesn't have to try the same files again by itself.
		defer func(export string) {
			if export != "" {
				s.tried = export
			}
		}(s.waiting())
		if form.Job == store.JobPlan {
			on, err := s.anyTargetOn(ctx, db)
			if err != nil {
				return err
			}
			if on {
				s.retryResets(ctx, db, keys)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		plans, err := planstore.Open(ctx, db, keys, s.settings, time.Now)
		if err != nil {
			return err
		}
		opts := previewOptions{secrets: s.files.secrets, rollover: form.Job == store.JobRolloverPlan, resetGrades: form.ResetGrades, schoolYear: form.SchoolYear}
		var notes bytes.Buffer
		made, created, err := createIn(ctx, planInput{db, keys, s.settings, plans, form.Person}, &opts, io.Discard, &notes)
		kept := s.pass(&notes)
		if moved, ok := errors.AsType[*rollover.NotMovedError](err); ok {
			r.Outcome = store.RunNeedsYear
			r.Detail = fmt.Sprintf("No plan was made: %s. If it has moved, go to the rollover page, confirm the school year and preview again.", moved.Why)
			return nil
		}
		if err != nil {
			return err
		}
		lines := []string{"There is nothing to change, so no plan was saved."}
		r.Outcome = store.RunNothing
		told := created.Approved
		if created.Aged != 0 && !slices.Contains(told, created.Aged) {
			told = append([]int64{created.Aged}, told...)
		}
		s.noteReplaced(created, told)
		if created.ID != 0 {
			p, err := plans.Get(ctx, created.ID)
			if err != nil {
				return err
			}
			r.PlanID, r.Outcome = p.ID, store.RunPlanReady
			lines[0] = fmt.Sprintf("Plan %d has %d changes. It can be used until %s.", p.ID, p.Changes, localTime(p.Expires(), s.settings))
			if p.State == planstore.StateNeedsApproval {
				r.Outcome = store.RunNeedsApproval
			}
			if created.Kept {
				lines[0] += " It is the same as before, so no new plan was saved."
			}
		}
		if made.Import.ImportedAt.Before(r.StartedAt) {
			lines = append(lines, fmt.Sprintf("There was no new export, or it was the same as the last one. The students are from the import on %s.", localTime(made.Import.ImportedAt, s.settings)))
		}
		if opts.rollover && !made.Rollover.Comparable {
			lines = append(lines, "There is no import from before the summer. So the plan can't list the students who were retained, skipped a grade, changed school or graduated.")
		}
		if opts.rollover && s.settings.Rollover.ResetPasswords && len(opts.resetGrades) == 0 {
			lines = append(lines, "The settings have rollover.reset_passwords, but this plan gives nobody a new password for the rollover. To choose the grades, preview the rollover again.")
		}
		if len(kept) > mostNotes {
			kept = append(slices.Clone(kept[:mostNotes]), "The messages of the service have more warnings.")
		}
		r.Detail = strings.Join(append(lines, kept...), "\n")
		return nil
	}
}
