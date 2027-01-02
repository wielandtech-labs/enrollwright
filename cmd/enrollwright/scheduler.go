// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/importer"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/schedule"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// checkEvery is how often the scheduler looks at the clock and the export folder.
const checkEvery = time.Minute

// scheduler starts runs by time, when an export arrives or when a person asks for one
// on the dashboard, one after the other.
// Its messages never say anything about a student.
type scheduler struct {
	files          serviceFiles
	person         string // for the audit log and the plans
	info, problems *log.Logger

	settings *config.Settings // the last ones without mistakes
	mistake  error            // why the settings file can't be used now
	planned  config.Schedule  // what handled belongs to
	zone     string           // empty until the first check
	handled  schedule.Slot    // the last one that needs no run any more
	unsaved  bool             // handled is not in the database yet
	resumed  bool             // a plan that was cut off has been looked for
	replaced []string         // what the run that is going has to say about plans it replaced

	seen, tried string // what importer.Waiting said at the last look and run
	complained  map[string]string

	requests chan *runRequest // from the dashboard
	ended    chan struct{}    // closed when run returns
	now      currentRun

	blocked bool // this check could not start a run
	beats   heartbeat
	watch   *monitor
}

func newScheduler(files serviceFiles, settings *config.Settings, account string, info, problems *log.Logger) *scheduler {
	s := &scheduler{
		files: files, settings: settings, person: "enrollwright service (" + account + ")",
		info: info, problems: problems, complained: map[string]string{},
		requests: make(chan *runRequest), ended: make(chan struct{}),
	}
	s.beats.at = time.Now()
	s.watch = newMonitor(files, settings, s, info, problems)
	return s
}

// run returns when the context ends, after the change that is being made.
func (s *scheduler) run(ctx context.Context) {
	defer close(s.ended)
	for {
		s.check(ctx)
		if !s.untilNextCheck(ctx) {
			return
		}
	}
}

// untilNextCheck does what people ask for meanwhile. It returns false if the context
// ended.
func (s *scheduler) untilNextCheck(ctx context.Context) bool {
	now := time.Now()
	timer := time.NewTimer(now.Truncate(checkEvery).Add(checkEvery).Sub(now))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case request := <-s.requests:
			s.answer(ctx, request)
		}
	}
}

// complain logs a problem, but not again every minute. An empty text means that
// the problem is over.
func (s *scheduler) complain(about, text string) {
	if text != "" && s.complained[about] != text {
		s.problems.Print(text)
	}
	s.complained[about] = text
}

// check starts the run that is due, if there is one, and tells the monitor about it.
func (s *scheduler) check(ctx context.Context) {
	s.blocked = false
	s.startDue(ctx)
	s.beats.beat(s.blocked || s.mistake != nil)
}

func (s *scheduler) startDue(ctx context.Context) {
	s.load()
	if s.settings.Schedule == nil {
		s.planned, s.zone = config.Schedule{}, s.settings.District.Timezone.String()
		return
	}
	if err := s.follow(ctx, time.Now()); err != nil {
		s.blocked = true
		s.complain("database", fmt.Sprintf("The schedule can't be used now: %v", err))
		return
	}
	s.complain("database", "")

	if !s.resumed {
		if !s.resume(ctx) {
			return // look again in a minute
		}
		s.resumed = true
	}
	if ctx.Err() != nil {
		return
	}
	export, err := importer.Waiting(s.settings.Source)
	if err != nil {
		s.complain("export", fmt.Sprintf("Can't look for a new export: %v", err))
	} else {
		s.complain("export", "")
	}
	s.watch.saw(export)
	settled := export != "" && export == s.seen // an export takes a while to copy
	s.seen = export

	slot, due := schedule.Due(s.planned.Times, s.settings.District.Timezone, s.handled, time.Now())
	switch {
	case due:
		if s.start(ctx, store.ServiceRun{Reason: store.RunSchedule, Slot: slot.String()}, s.makePlan) {
			s.handled, s.tried = slot, export
		}
	case s.planned.OnNewExport && settled && export != s.tried && s.mistake == nil:
		if s.start(ctx, store.ServiceRun{Reason: store.RunNewExport}, s.makePlan) {
			s.tried = export
		}
	}
}

// waiting returns what importer.Waiting says, or nothing if it fails.
func (s *scheduler) waiting() string {
	export, err := importer.Waiting(s.settings.Source)
	if err != nil {
		return ""
	}
	s.watch.saw(export)
	return export
}

// load reads the settings again.
func (s *scheduler) load() {
	loaded, err := config.Load(s.files.settings)
	if s.mistake = err; err == nil {
		s.settings = loaded
		s.complain("settings", "")
	} else {
		s.complain("settings", fmt.Sprintf("The settings can't be used, so runs will fail: %v", err))
	}
}

// follow takes over a schedule that is new or has changed. At the start, a time
// that was missed since the last run is due. A time that had passed already when
// someone changed the schedule is not.
func (s *scheduler) follow(ctx context.Context, now time.Time) error {
	next, zone := *s.settings.Schedule, s.settings.District.Timezone
	changed := !slices.Equal(s.planned.Times, next.Times) || s.zone != zone.String()
	first := s.zone == ""
	pending := false
	if changed && !first {
		old, err := time.LoadLocation(s.zone)
		if err != nil {
			return err
		}
		_, pending = schedule.Due(s.planned.Times, old, s.handled, now)
	}
	latest, found := schedule.Latest(next.Times, zone, now)
	switch {
	case first && found:
		saved, err := s.savedSlot(ctx)
		if err != nil {
			return err
		}
		s.handled = latest
		if saved == "" {
			s.unsaved = true
			break
		}
		slot, err := schedule.Parse(saved)
		if err != nil {
			return err
		}
		if schedule.FromTheFuture(slot, zone, now) {
			s.problems.Printf("The last scheduled run was at %s, which is still to come. The clock of this server must have been wrong. Missed runs are not made up for.", saved)
			s.unsaved = true
			break
		}
		s.handled = slot
	case changed && found && !pending && latest.After(s.handled):
		s.handled, s.unsaved = latest, true
	case found && schedule.FromTheFuture(s.handled, zone, now):
		s.problems.Print("The clock of this server was set back by more than a day. The schedule goes on from the new time.")
		s.handled, s.unsaved = latest, true
	}
	s.planned, s.zone = next, zone.String()
	if !s.unsaved {
		return nil
	}
	db, err := store.OpenExisting(ctx, s.files.database)
	if errors.Is(err, store.ErrAlreadyRunning) {
		return nil // try again at the next check
	}
	if err != nil {
		return err
	}
	err = errors.Join(db.SetHandledSlot(ctx, s.handled.String()), db.Close())
	s.unsaved = err != nil
	return err
}

func (s *scheduler) savedSlot(ctx context.Context) (slot string, err error) {
	view, err := store.OpenReadOnly(ctx, s.files.database)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	return view.HandledSlot(ctx)
}

// work does what a run is for. It fills in the outcome, the detail and the plan.
type work func(context.Context, *store.Store, *store.ServiceRun) error

// start does one run by itself, from taking the database's lock to giving it back. It
// returns false if the run could not begin, so
// that it is tried again.
func (s *scheduler) start(ctx context.Context, r store.ServiceRun, do work) bool {
	// Look without the lock first, so that this doesn't get in the way of the
	// commands for the rollover each minute.
	if s.rolloverOpen(ctx) {
		return false
	}
	db, err := store.OpenExisting(ctx, s.files.database)
	s.blocked = err != nil
	if errors.Is(err, store.ErrAlreadyRunning) {
		s.complain("lock", "A run is due, but another Enrollwright command is using the database. The run starts when that has finished.")
		return false
	}
	if err != nil {
		if ctx.Err() == nil {
			s.complain("lock", fmt.Sprintf("A run is due, but the database can't be used: %v", err))
		}
		return false
	}
	s.complain("lock", "")
	defer func() {
		if err := db.Close(); err != nil {
			s.problems.Printf("Closing the database failed: %v", err)
		}
	}()
	if s.waitForRollover(planstore.CheckNoRollover(ctx, &db.View, s.settings, time.Now())) {
		return false // it was approved just now
	}
	if r.Reason == store.RunSchedule {
		// A second copy of the service may have done it.
		saved, err := db.HandledSlot(ctx)
		if err != nil {
			s.blocked = true
			s.complain("lock", err.Error())
			return false
		}
		if saved != "" && saved == r.Slot {
			return true
		}
	}
	if err := s.carryOut(ctx, db, r, do, func(int64) {}); err != nil {
		s.blocked = true
		s.complain("lock", err.Error())
		return false
	}
	return true
}

// carryOut does one run in an open database. Every run goes through here. It calls
// began with the run's ID once that is saved. If there is an error, nothing was done.
func (s *scheduler) carryOut(ctx context.Context, db *store.Store, r store.ServiceRun, do work, began func(id int64)) (err error) {
	r.StartedAt = time.Now()
	if r.ID, err = db.StartServiceRun(ctx, r); err != nil {
		return err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	s.now.begin(r.ID, cancel)
	defer s.now.end()
	s.beats.beat(s.mistake != nil)
	began(r.ID)
	name := map[store.RunReason]string{
		store.RunSchedule: "Run for " + r.Slot, store.RunNewExport: "Run for a new export", store.RunResume: "Going on after a stop",
		store.RunPerson: "Run started on the dashboard",
	}[r.Reason]
	s.info.Printf("%s: started.", name)

	s.replaced = nil
	err = do(run, db, &r)
	stopper := s.now.stoppedBy()
	switch {
	case err != nil && run.Err() != nil:
		r.Outcome, r.Detail = store.RunInterrupted, ""
	case err != nil:
		r.Outcome, r.Detail = failure(err)
	}
	// Also if the run failed later on, because the old plans are gone.
	r.Detail = strings.TrimSpace(strings.Join(append([]string{r.Detail}, s.replaced...), "\n"))
	if r.Outcome == store.RunInterrupted {
		why := "The service was stopped."
		switch {
		case stopper != "":
			r.Outcome, why = store.RunStopped, "Someone stopped the run."
		case r.Reason != store.RunPerson && r.PlanID != 0:
			why += " It goes on with the rest when it starts again."
		}
		r.Detail = strings.TrimSpace(r.Detail + " " + why)
	}
	r.FinishedAt = time.Now()
	logger := s.problems
	switch r.Outcome {
	case store.RunPreviewed, store.RunNothing, store.RunPlanReady, store.RunApplied, store.RunInterrupted, store.RunStopped:
		logger = s.info
	}
	logger.Printf("%s: %s. %s", name, strings.ReplaceAll(string(r.Outcome), "_", " "), r.Detail)
	// Stopping the service must not lose how the run ended.
	ctx = context.WithoutCancel(ctx)
	if stopper != "" {
		if err := s.record(ctx, db, audit.Event{Kind: kindStopRun, PlanID: r.PlanID, Person: stopper, Reason: fmt.Sprintf("Run %d of the service.", r.ID)}); err != nil {
			s.problems.Print(reasonOf(err))
		}
	}
	if err := db.FinishServiceRun(ctx, r); err != nil {
		s.problems.Print(err)
	}
	return nil
}

// rolloverOpen reports whether a run has to wait, because an import, a plan or a
// password reset would get in the way of a rollover that a person approved.
func (s *scheduler) rolloverOpen(ctx context.Context) bool {
	view, err := store.OpenReadOnly(ctx, s.files.database)
	if err != nil {
		return false // taking the lock says what is wrong
	}
	defer func() { _ = view.Close() }()
	return s.waitForRollover(planstore.CheckNoRollover(ctx, view, s.settings, time.Now()))
}

func (s *scheduler) waitForRollover(err error) bool {
	if !errors.Is(err, planstore.ErrRolloverOpen) {
		s.complain("rollover", "")
		return false // the run itself reports any other error
	}
	s.complain("rollover", fmt.Sprintf("A run is due, but it waits: %v", err))
	return true
}

// makePlan imports the export, makes a plan and applies it if that is allowed.
func (s *scheduler) makePlan(ctx context.Context, db *store.Store, r *store.ServiceRun) error {
	if s.mistake != nil {
		return s.mistake
	}
	keys, err := secrets.Open(s.files.secrets)
	if err != nil {
		return err
	}
	on, err := s.anyTargetOn(ctx, db)
	if err != nil {
		return err
	}
	opts := previewOptions{secrets: s.files.secrets}
	var notes bytes.Buffer
	defer func() { s.pass(&notes) }()
	if !on {
		// Saving a plan would make usernames permanent, while the templates may
		// still be tried out.
		made, _, err := previewIn(ctx, db, s.settings, opts, true, io.Discard, &notes)
		if err != nil {
			return err
		}
		r.Outcome = store.RunPreviewed
		r.Detail = fmt.Sprintf("A run would make %d changes. No target is turned on, so no plan was saved. Look at \"enrollwright preview\", then run \"enrollwright target enable NAME\".",
			len(made.Checked.Steps()))
		return nil
	}

	// Before the plan, because a change to an account, such as a move, ends its retry.
	s.retryResets(ctx, db, keys)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	plans, err := planstore.Open(ctx, db, keys, s.settings, time.Now)
	if err != nil {
		return err
	}
	_, created, err := savePlan(ctx, planInput{db, keys, s.settings, plans, s.person}, opts, io.Discard, &notes)
	if err != nil {
		return err
	}
	// Plans that nobody approved come and go each day.
	s.noteReplaced(created, created.Approved)
	if created.ID == 0 {
		r.Outcome, r.Detail = store.RunNothing, "There is nothing to change."
		return nil
	}
	p, err := plans.Get(ctx, created.ID)
	if err != nil {
		return err
	}
	r.PlanID = p.ID
	until := localTime(p.Expires(), s.settings)
	switch {
	case p.State == planstore.StateNeedsApproval:
		r.Outcome = store.RunNeedsApproval
		r.Detail = fmt.Sprintf("Plan %d has %d changes and is over a limit. Look at \"enrollwright plan show %d\", then approve or reject it. It can be used until %s.", p.ID, p.Changes, p.ID, until)
		return nil
	case p.State != planstore.StateReady || !s.settings.Schedule.AutoApply:
		// A plan that a person approved is theirs to apply.
		r.Outcome = store.RunPlanReady
		r.Detail = fmt.Sprintf("Plan %d has %d changes. To make them, run \"enrollwright apply %d\". It can be used until %s.", p.ID, p.Changes, p.ID, until)
		return nil
	}
	return s.apply(ctx, db, r)
}

// noteReplaced keeps what to say at the end of the run about some of the plans that it
// replaced.
func (s *scheduler) noteReplaced(created planstore.Created, ids []int64) {
	for _, id := range ids {
		s.replaced = append(s.replaced, replacedNote(created, id))
	}
}

// retryResets finishes password resets that did not reach every account. A person
// asked for each of them, so this doesn't depend on auto_apply. If it fails, the run
// goes on.
func (s *scheduler) retryResets(ctx context.Context, db *store.Store, keys *secrets.Store) {
	failed := func(err error) {
		if ctx.Err() == nil {
			s.problems.Printf("Trying password resets again failed. %s", reasonOf(err))
		}
	}
	resets, err := db.PasswordResets(ctx)
	if err != nil {
		failed(err)
		return
	}
	if !slices.ContainsFunc(resets, func(r store.PasswordReset) bool { return !r.Done() && len(r.Ciphertext) > 0 }) {
		return // don't read the directories for nothing
	}
	var notes bytes.Buffer
	defer func() { s.pass(&notes) }()
	var list []reset.Retried
	err = resetIn(ctx, db, keys, s.settings, s.files.secrets, s.person, &notes, func(in reset.Input) (err error) {
		list, err = reset.Retry(ctx, in)
		return err
	})
	done := 0
	for _, r := range list {
		if r.Done() {
			done++
		}
	}
	if done > 0 {
		s.info.Printf("Password resets that are finished now: %d.", done)
	}
	if left := len(list) - done; left > 0 {
		s.problems.Printf("Password resets that did not reach every account: %d. To see them, run \"enrollwright passwords status\".", left)
	}
	if err != nil {
		failed(err)
	}
}

// apply carries out the run's plan, which must be one that needs no approval, or that
// a person asked for.
func (s *scheduler) apply(ctx context.Context, db *store.Store, r *store.ServiceRun) error {
	keys, err := secrets.Open(s.files.secrets)
	if err != nil {
		return err
	}
	// Saved first, so that the service can go on with it after a crash.
	if err := db.SetServiceRunPlan(ctx, r.ID, r.PlanID); err != nil {
		return err
	}
	person, opts := s.person, applyOptions{settings: s.files.settings, database: s.files.database, secrets: s.files.secrets, id: r.PlanID}
	byPerson := r.Reason == store.RunPerson
	if byPerson {
		person = r.Person
		p, err := db.Plan(ctx, r.PlanID)
		if err != nil {
			return err
		}
		opts.rollover = p.RolloverYear != 0
	}
	report, schools, err := applyIn(ctx, db, keys, s.settings, person, opts)
	if report != nil {
		// Even if the run was cut short.
		skips := make([]store.RunSkip, len(report.Skipped))
		for i, skip := range report.Skipped {
			skips[i] = store.RunSkip{StudentNumber: skip.StudentNumber, Target: report.Plan.TargetNames[skip.Target],
				Kind: string(skip.Kind), Reason: skip.Why, Changes: skip.Changes}
		}
		err = errors.Join(err, db.SaveRunSkips(context.WithoutCancel(ctx), r.ID, skips))
	}
	switch {
	case errors.Is(err, apply.ErrTargetsOff):
		r.Outcome = store.RunPlanReady
		r.Detail = fmt.Sprintf("Plan %d has changes only for targets that are turned off.", r.PlanID)
		return nil
	case errors.Is(err, apply.ErrNeedsApproval):
		r.Outcome = store.RunNeedsApproval
		r.Detail = fmt.Sprintf("Plan %d is now over a limit, because the directory changed. Nothing was changed. Run \"enrollwright plan create\", then approve that plan.", r.PlanID)
		if byPerson {
			r.Detail = fmt.Sprintf("Plan %d is now over a limit, because the directory changed. Nothing was changed. Make a new plan, then approve that one.", r.PlanID)
		}
		return nil
	case err != nil:
		return err
	}
	r.Detail = fmt.Sprintf("Plan %d: %d of %d changes are made.", r.PlanID, report.Earlier+report.Made, len(report.Plan.Steps))
	switch {
	case report.Done():
		r.Outcome = store.RunApplied
	case ctx.Err() != nil:
		r.Outcome = store.RunInterrupted
	default:
		r.Outcome = store.RunPartial
		if report.Stopped != "" {
			r.Detail += fmt.Sprintf(" The run stopped early, because %s.", report.Stopped)
		}
		if len(report.Off) > 0 {
			r.Detail += " Some targets are turned off."
		}
		if !byPerson {
			r.Detail += fmt.Sprintf(" To try the rest again, run \"enrollwright apply %d\".", r.PlanID)
		}
	}
	if year := report.Plan.RolloverYear; year != 0 && report.Done() {
		r.Detail += fmt.Sprintf(" The rollover of %d is finished. Later runs handle grade changes as usual.", year)
	}
	if len(schools) > 0 {
		r.Detail += "\nSome students have new passwords. To print them for each school, run these on the server:\n" + strings.Join(exportCommands(opts, schools), "\n")
	}
	return nil
}

// resume goes on with a plan that the service itself was applying when it was
// stopped. Only the same plan can finish an account that was made halfway. It
// returns false if it has to be tried again.
func (s *scheduler) resume(ctx context.Context) bool {
	if s.mistake != nil || !s.settings.Schedule.AutoApply {
		return true
	}
	planID, err := s.cutOff(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.problems.Printf("Can't look for a plan that was cut off. %s", reasonOf(err))
		}
		return true
	}
	return planID == 0 || s.start(ctx, store.ServiceRun{Reason: store.RunResume, PlanID: planID}, s.apply)
}

// cutOff returns the plan to go on with, or zero.
func (s *scheduler) cutOff(ctx context.Context) (id int64, err error) {
	view, err := store.OpenReadOnly(ctx, s.files.database)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	last, err := view.ServiceRuns(ctx, 1)
	if err != nil || len(last) == 0 || last[0].PlanID == 0 || last[0].Reason == store.RunPerson ||
		last[0].Outcome != "" && last[0].Outcome != store.RunInterrupted {
		return 0, err
	}
	keys, err := secrets.Open(s.files.secrets)
	if err != nil {
		return 0, err
	}
	plans, err := planstore.NewReader(view, keys, s.settings, time.Now)
	if err != nil {
		return 0, err
	}
	p, err := plans.Get(ctx, last[0].PlanID)
	if err != nil || p.ApprovedBy != "" {
		return 0, err
	}
	switch p.State {
	case planstore.StateReady, planstore.StateApplying, planstore.StatePartial:
		return p.ID, nil
	}
	return 0, nil // such as expired
}

func (s *scheduler) anyTargetOn(ctx context.Context, db *store.Store) (on bool, err error) {
	enabled, err := db.EnabledTargets(ctx)
	if err != nil || len(enabled) == 0 {
		return false, err
	}
	readers, err := openReaders(s.settings, s.files.secrets)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	names := map[config.Target]string{}
	for target, reader := range readers {
		names[target] = reader.Name()
	}
	for _, isOn := range apply.TargetsOn(enabled, names) {
		on = on || isOn
	}
	return on, nil
}

// pass logs the warnings of a run, and returns them. They name files, rows and
// settings, but no student.
func (s *scheduler) pass(notes *bytes.Buffer) []string {
	var kept []string
	for line := range strings.Lines(notes.String()) {
		line = strings.TrimRight(line, "\n")
		if line != "" && line != config.ExperimentalNotice && !strings.HasPrefix(line, waitingNotice) {
			kept = append(kept, strings.TrimPrefix(line, "enrollwright: "))
		}
	}
	if len(kept) > 0 {
		s.problems.Print(strings.Join(kept, "\n"))
	}
	return kept
}

func failure(err error) (store.RunOutcome, string) {
	if _, rejected := errors.AsType[*importer.Rejection](err); rejected {
		return store.RunRejected, reasonOf(err)
	}
	return store.RunFailed, reasonOf(err)
}

// reasonOf says why something failed. Only errors that can't have a student in them
// are repeated: a directory's own message can hold a name.
func reasonOf(err error) string {
	if rejection, ok := errors.AsType[*importer.Rejection](err); ok {
		return rejection.Error()
	}
	if problems, ok := errors.AsType[config.Problems](err); ok {
		return "The settings can't be used: " + problems.Error()
	}
	for _, known := range []error{
		preview.ErrNoStudents, planstore.ErrExpired, planstore.ErrEdited, planstore.ErrOtherKey, planstore.ErrWrongState,
		audit.ErrNotSent, audit.ErrResultNotSaved, core.ErrNewPlan,
	} {
		if errors.Is(err, known) {
			return known.Error() + "."
		}
	}
	for _, known := range []error{
		secrets.ErrExposed, secrets.ErrNotFound, secrets.ErrUnusable, errNoConnector, errWrongSchoolYear, preview.ErrGroups,
	} {
		if errors.Is(err, known) {
			return err.Error()
		}
	}
	if file, ok := errors.AsType[*fs.PathError](err); ok {
		return file.Error()
	}
	return "Something went wrong with a directory or the database. To see what, run \"enrollwright preview\" as the user that the service runs as."
}
