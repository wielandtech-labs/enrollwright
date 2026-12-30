// SPDX-License-Identifier: AGPL-3.0-or-later

package apply

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

var (
	// ErrTargetsOff means that every target with changes left is turned off.
	ErrTargetsOff = errors.New("every target that the plan has changes for is turned off")
	// ErrNeedsApproval means the plan is over a limit and nobody approved it. It
	// can be over one only now, because the directory changed.
	ErrNeedsApproval = errors.New("the plan needs a person's approval")
)

// Input is what a run needs. The database's lock must be held.
type Input struct {
	Settings *config.Settings
	DB       *store.Store
	Plans    *planstore.Store
	Log      *audit.Log
	// Passwords gives new accounts their first password.
	Passwords *passwords.Keeper
	// Connectors holds the targets that are turned on. See TargetsOn.
	Connectors map[config.Target]core.Connector
	Person     string // who started the run
	Now        func() time.Time
}

// Report is what a run did.
type Report struct {
	Plan    *planstore.FullPlan
	Earlier int // changes that earlier runs made
	Made    int // changes that this run made
	// Skipped holds the accounts and OUs that something was not done for.
	Skipped []Skip
	// Off holds the targets that are turned off, although the plan has changes
	// left for them.
	Off []config.Target
	// Stopped says why the run ended early, or is empty.
	Stopped string
}

// Done reports whether every change of the plan has been made.
func (r *Report) Done() bool { return r.Earlier+r.Made == len(r.Plan.Steps) }

// Skip says why changes for one account or OU were not made.
type Skip struct {
	Target        config.Target
	StudentNumber string          // empty for an OU
	Kind          core.ChangeKind // the first change that was not made
	Why           string          // has no student's name in it
	// Detail is the connector's own error, without the password. It can contain
	// names, so it must not be logged.
	Detail  string
	Changes int // how many changes were not made
}

// TargetsOn returns the targets that changes may be written to. A target counts
// as on only if it still is what it was when a person turned it on: turning on a
// file that stands in for Google doesn't turn on Google.
func TargetsOn(enabled []store.EnabledTarget, names map[config.Target]string) map[config.Target]bool {
	on := map[config.Target]bool{}
	for _, t := range enabled {
		name, ok := names[config.Target(t.Target)]
		on[config.Target(t.Target)] = ok && name == t.Connector
	}
	return on
}

// Run applies a plan, or goes on with one that was cut off. If the error matches
// ErrTargetsOff, ErrNeedsApproval or one of those of planstore.Store.Start,
// nothing was done, and the plan can be applied later if its state allows it.
//
// There can be both a report and an error. The run was then cut short because
// something could not be saved, and running it again goes on from there.
func Run(ctx context.Context, in Input, planID int64) (*Report, error) {
	p, err := in.Plans.Check(ctx, planID)
	if err != nil {
		return nil, err
	}
	if p.RolloverYear != 0 && p.ApprovedBy == "" { // its state doesn't allow this either
		return nil, fmt.Errorf("plan %d: %w: it is for a rollover", planID, ErrNeedsApproval)
	}
	r := &run{Input: in, report: &Report{Plan: p}, skipped: map[account]int{}, failedOUs: map[config.Target][]string{}}
	if r.results, err = in.Plans.Progress(ctx, p); err != nil {
		return nil, err
	}
	r.report.Earlier = len(r.results)
	checked, err := r.check(ctx)
	if err != nil {
		return nil, fmt.Errorf("plan %d: %w", planID, err)
	}
	if _, err := in.Plans.Start(ctx, planID); err != nil {
		return nil, err
	}
	r.by = audit.By{Run: audit.NewRunID(in.Now()), PlanID: planID, Person: in.Person, Approver: p.ApprovedBy}
	if err := r.apply(ctx, checked); err != nil {
		return r.report, err
	}
	return r.report, in.Plans.Finish(context.WithoutCancel(ctx), planID, r.report.Done())
}

type account struct {
	target config.Target
	number string // or an OU's path, after "ou "
}

func accountOf(step plan.Step) account {
	if step.Change.Kind == core.ChangeCreateOU {
		return account{step.Target, "ou " + step.Change.After[core.KeyPlacement]}
	}
	return account{step.Target, step.Change.StudentNumber}
}

type run struct {
	Input
	by        audit.By
	report    *Report
	results   map[string]core.Result // of every change made, by change ID
	latest    map[account]core.Result
	skipped   map[account]int // where each is in report.Skipped
	failedOUs map[config.Target][]string
	failures  int // in a row

	students map[string]core.Student // with graduation years, by student number
	// schoolYear is the year that the last import's school year ends in, or zero.
	schoolYear int
	existing   map[config.Target]plan.Existing // of the targets with changes left
	// By student number: who has an account in one of these targets, and who gets a
	// new password for one.
	hasAccount, resets map[string]bool
	allListed          bool // existing has every target

	reset    map[account]bool // staff reset the password after the plan was made
	disables map[account]bool // the accounts that the plan disables
	ours     map[account]bool // those that are off because of Enrollwright
}

// check looks at the changes that are left, with the directory as it is now.
func (r *run) check(ctx context.Context) (_ guard.Checked, err error) {
	var left []plan.Step
	r.latest = map[account]core.Result{}
	for _, step := range r.report.Plan.Steps {
		if result, made := r.results[step.Change.ID]; made {
			r.latest[accountOf(step)] = result
			continue
		}
		if r.Connectors[step.Target] == nil {
			if !slices.Contains(r.report.Off, step.Target) {
				r.report.Off = append(r.report.Off, step.Target)
			}
			continue
		}
		left = append(left, r.withResult(step))
	}
	if len(left) == 0 && len(r.report.Off) > 0 {
		return guard.Checked{}, ErrTargetsOff
	}
	if left, err = r.withoutHeld(ctx, left); err != nil {
		return guard.Checked{}, err
	}

	existing := map[config.Target]plan.Existing{}
	for _, step := range left {
		if _, ok := existing[step.Target]; ok {
			continue
		}
		err := RetryReading(ctx, func(ctx context.Context) (err error) {
			existing[step.Target], err = preview.ReadTarget(ctx, r.Connectors[step.Target])
			return err
		})
		if err != nil {
			return guard.Checked{}, err
		}
	}
	r.existing, r.allListed = existing, len(existing) == len(r.Settings.Targets)
	r.hasAccount, r.resets = map[string]bool{}, map[string]bool{}
	for _, e := range existing {
		for _, a := range e.Accounts {
			r.hasAccount[a.StudentNumber] = true
		}
	}
	resets, err := r.DB.PasswordResets(ctx)
	if err != nil {
		return guard.Checked{}, err
	}
	r.reset = map[account]bool{}
	for _, reset := range resets {
		for _, a := range reset.Accounts {
			r.reset[account{config.Target(a.Target), reset.StudentNumber}] = !reset.At.Before(r.report.Plan.CreatedAt)
		}
	}
	off, err := r.DB.TurnedOff(ctx)
	if err != nil {
		return guard.Checked{}, err
	}
	neverOn := map[account]bool{}
	r.ours, r.disables = map[account]bool{}, map[account]bool{}
	for _, a := range off {
		for target, name := range r.report.Plan.TargetNames {
			if a.Connector == name {
				id := account{target, a.StudentNumber}
				neverOn[id], r.ours[id] = a.Created, true
			}
		}
	}
	for _, step := range r.report.Plan.Steps {
		if step.Change.Kind == core.ChangeDisable {
			r.disables[accountOf(step)] = true
		}
		// An account that was never on has no password that has to stop working.
		if step.Change.Kind == core.ChangeSetPassword && !neverOn[accountOf(step)] {
			r.resets[step.Change.StudentNumber] = true
		}
	}
	numbers, err := r.readStudents(ctx)
	if err != nil {
		return guard.Checked{}, err
	}
	started, err := r.startedCreates(ctx, left)
	if err != nil {
		return guard.Checked{}, err
	}
	matches, err := preview.FindMatches(ctx, preview.MatchInput{
		Settings: r.Settings, Students: &r.DB.View, Existing: existing, Names: r.report.Plan.TargetNames, SchoolYearEnd: r.schoolYear,
	})
	if err != nil {
		return guard.Checked{}, err
	}
	scanned, err := preview.Scanned(ctx, &r.DB.View, r.report.Plan.TargetNames)
	if err != nil {
		return guard.Checked{}, err
	}
	checked, err := guard.Check(guard.Input{
		Plan: plan.Plan{Steps: left}, Existing: existing, Students: numbers, Started: started,
		Scanned: scanned, Undecided: matches.Undecided(),
		ManagedOUs: r.Settings.Placement.ManagedOUs, MaxDisablePercent: r.Settings.Limits.MaxDisablePercent,
	})
	if err != nil {
		return guard.Checked{}, err
	}
	if checked.NeedsApproval() && r.report.Plan.ApprovedBy == "" {
		var limits []string
		for _, trip := range checked.Trips() {
			limits = append(limits, trip.String())
		}
		return guard.Checked{}, fmt.Errorf("%w, because the directory changed since it was made: %s", ErrNeedsApproval, strings.Join(limits, "; "))
	}
	r.reportRefused(left, checked)
	return checked, nil
}

// startedCreates returns the students whose account an earlier run of the plan may
// have made, or made in part.
func (r *run) startedCreates(ctx context.Context, steps []plan.Step) (map[config.Target][]string, error) {
	started := map[config.Target][]string{}
	for _, step := range steps {
		if step.Change.Kind != core.ChangeCreate {
			continue
		}
		sent, err := r.DB.MayHaveMade(ctx, r.report.Plan.ID, step.Change.StudentNumber, step.Change.ID)
		if err != nil {
			return nil, err
		}
		if sent {
			started[step.Target] = append(started[step.Target], step.Change.StudentNumber)
		}
	}
	return started, nil
}

// readStudents returns the numbers of all students.
func (r *run) readStudents(ctx context.Context) ([]string, error) {
	students, err := r.DB.Students(ctx)
	if err != nil {
		return nil, err
	}
	// As when the plan was made: the grades are as old as the import.
	year := r.report.Plan.SchoolYear
	if year == 0 {
		imported, err := r.DB.Import(ctx, r.report.Plan.ImportID)
		if err != nil {
			return nil, err
		}
		year, _ = rules.SchoolYearEnd(imported.ImportedAt, r.Settings)
	}
	r.schoolYear = year
	// The plan has saved the ones it used. This only reads them.
	if _, err := preview.KeepGradYears(ctx, &r.DB.View, students, year, false); err != nil {
		return nil, err
	}
	numbers := make([]string, len(students))
	r.students = make(map[string]core.Student, len(students))
	for i, s := range students {
		numbers[i] = s.StudentNumber
		// Without a year, only a password template that needs it fails.
		s.GradYear, _ = rules.GraduationYear(s.Student, year)
		r.students[s.StudentNumber] = s.Student
	}
	return numbers, nil
}

// withPassword fills in the password of a change that needs one, and says who has
// to know about it once the change is made. Use is nil for other changes, and for an
// account that is created turned off.
func (r *run) withPassword(ctx context.Context, step plan.Step) (_ plan.Step, use *store.PasswordUse, err error) {
	c := &step.Change
	if c.Kind != core.ChangeCreate && c.Kind != core.ChangeSetPassword {
		return step, nil, nil
	}
	use = &store.PasswordUse{
		Connector: r.Connectors[step.Target].Name(), Username: c.After[core.KeyUsername], Email: c.After[core.KeyEmail],
	}
	if c.Kind == core.ChangeSetPassword {
		accounts := r.existing[step.Target].Accounts
		if i := slices.IndexFunc(accounts, func(a core.Account) bool { return a.StudentNumber == c.StudentNumber }); i >= 0 {
			use.Username, use.Email = accounts[i].Username, accounts[i].Email
		}
	}
	request := passwords.Request{
		PlanID: r.report.Plan.ID, Student: r.students[c.StudentNumber], Username: use.Username,
		New: r.resets[c.StudentNumber], RolloverYear: r.report.Plan.RolloverYear, NoAccount: r.allListed && !r.hasAccount[c.StudentNumber],
	}
	// Ctrl+C lets the change finish, and this is a part of it.
	ctx = context.WithoutCancel(ctx)
	c.Password, use.PasswordID, err = r.Passwords.For(ctx, request)
	if c.Kind == core.ChangeCreate && c.After[core.KeyEnabled] != strconv.FormatBool(true) {
		use = nil // nobody can use it, and turning the account on sets another one
	}
	return step, use, err
}

// withResult gives a change the ID and version that the change before it, to the
// same account, returned.
func (r *run) withResult(step plan.Step) plan.Step {
	if result, ok := r.latest[accountOf(step)]; ok && step.Change.Kind != core.ChangeCreateOU {
		step.Change.TargetID, step.Change.BaseVersion = result.TargetID, result.Version
	}
	return step
}

// withoutHeld leaves out the disables of students who are on hold now, and what
// goes with them: the account keeps its OU and groups too. The hold can be newer
// than the plan. If the account was disabled already, the rest goes on.
func (r *run) withoutHeld(ctx context.Context, steps []plan.Step) ([]plan.Step, error) {
	holds, err := r.DB.Holds(ctx, lifecycle.Day(r.Now().In(r.Settings.District.Timezone)))
	if err != nil {
		return nil, err
	}
	until := make(map[string]time.Time, len(holds))
	for _, h := range holds {
		until[h.StudentNumber] = h.Until
	}
	disables := map[account]bool{}
	for _, step := range steps {
		if step.Change.Kind == core.ChangeDisable {
			disables[accountOf(step)] = true
		}
	}
	return slices.DeleteFunc(steps, func(step plan.Step) bool {
		day, held := until[step.Change.StudentNumber]
		if !held || !disables[accountOf(step)] {
			return false
		}
		r.skip(step, "the student is on hold through "+day.Format(time.DateOnly), nil)
		return true
	}), nil
}

// reportRefused reports what the guard left out.
func (r *run) reportRefused(steps []plan.Step, checked guard.Checked) {
	allowed := map[string]bool{}
	for _, step := range checked.Steps() {
		allowed[step.Change.ID] = true
	}
	why := map[string][]rules.ReviewItem{} // by student number
	for _, item := range checked.Review() {
		why[item.StudentNumber] = append(why[item.StudentNumber], item)
	}
	for _, step := range steps {
		if allowed[step.Change.ID] {
			continue
		}
		reason := "no account needs it any more, or it is outside placement.managed_ous"
		if step.Change.Kind != core.ChangeCreateOU {
			reason = "Enrollwright refuses to touch the account"
			for _, item := range slices.Concat(why[""], why[step.Change.StudentNumber]) {
				if item.Kind == guard.ReviewScanNeeded && step.Change.Kind != core.ChangeCreate {
					continue
				}
				if strings.Contains(item.Detail, " in "+string(step.Target)+" ") {
					reason = string(item.Kind) + ": " + item.Detail
				}
			}
		}
		r.skip(step, reason, nil)
	}
}

func (r *run) skip(step plan.Step, why string, err error) {
	id := accountOf(step)
	if i, ok := r.skipped[id]; ok {
		r.report.Skipped[i].Changes++
		return
	}
	s := Skip{Target: step.Target, StudentNumber: step.Change.StudentNumber, Kind: step.Change.Kind, Why: why, Changes: 1}
	if err != nil {
		s.Detail = err.Error()
		if password := step.Change.Password.Reveal(); password != "" {
			s.Detail = strings.ReplaceAll(s.Detail, password, "[redacted]")
		}
	}
	r.skipped[id] = len(r.report.Skipped)
	r.report.Skipped = append(r.report.Skipped, s)
}

// apply makes the changes in order. It takes only what the guard has checked. An
// error means that something could not be saved.
func (r *run) apply(ctx context.Context, checked guard.Checked) error {
	positions := make(map[string]int, len(r.report.Plan.Steps))
	for i, step := range r.report.Plan.Steps {
		positions[step.Change.ID] = i + 1
	}
	for _, step := range checked.Steps() {
		if _, failed := r.skipped[accountOf(step)]; failed {
			r.skip(step, "", nil)
			continue
		}
		if id := accountOf(step); r.disables[id] && !r.ours[id] && step.Change.Kind != core.ChangeDisable {
			// It has to stay where they left it.
			r.skip(step, "someone else turned the account off first", nil)
			continue
		}
		if step.Change.Kind == core.ChangeSetPassword && r.reset[accountOf(step)] {
			r.skip(step, "staff reset the student's password after the plan was made", nil)
			continue
		}
		if r.needsFailedOU(step) {
			r.skip(step, "an OU that it needs could not be created", nil)
			continue
		}
		if ctx.Err() != nil {
			r.report.Stopped = "it was interrupted"
			return nil
		}
		step, password, err := r.withPassword(ctx, r.withResult(step))
		if problem, ok := errors.AsType[passwords.Problem](err); ok {
			r.skip(step, problem.Error(), nil)
			continue
		}
		if err != nil {
			return fmt.Errorf("the change was not made, because the student's first password could not be saved or read: %w", err)
		}
		result, turned, err := r.change(ctx, step)
		switch {
		case errors.Is(err, audit.ErrNotSent), errors.Is(err, audit.ErrResultNotSaved), errors.Is(err, errNotRead):
			return hideDetail(err)
		case err == nil:
			// The change is made, so save that even if someone presses Ctrl+C now.
			if err := r.Plans.Made(context.WithoutCancel(ctx), r.report.Plan.ID, step.Change.ID, positions[step.Change.ID], result, turned, password); err != nil {
				return err
			}
			r.latest[accountOf(step)] = result
			if step.Change.Kind == core.ChangeDisable {
				r.ours[accountOf(step)] = turned != nil
			}
			r.report.Made++
			r.failures = 0
			continue
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			r.report.Stopped = "it was interrupted"
			return nil
		}
		r.skip(step, ReasonFor(err), err)
		if errors.Is(err, core.ErrNewPlan) {
			r.report.Stopped = fmt.Sprintf("the plan no longer fits %s. Make a new plan", step.Target)
			return nil
		}
		if step.Change.Kind == core.ChangeCreateOU {
			r.failedOUs[step.Target] = append(r.failedOUs[step.Target], step.Change.After[core.KeyPlacement])
		}
		if r.failures++; r.failures >= r.Settings.Limits.StopAfterFailures {
			r.report.Stopped = fmt.Sprintf("%d changes in a row failed", r.failures)
			return nil
		}
	}
	return nil
}

var errNotRead = errors.New("the change was not made, because the database could not be read")

// change makes one change, with retries. Turned is not nil if Enrollwright turned
// the account on or off.
func (r *run) change(ctx context.Context, step plan.Step) (result core.Result, turned *store.Switch, err error) {
	target, c := r.Connectors[step.Target], step.Change
	ours := true
	if c.Kind == core.ChangeDisable {
		if ours, err = r.disableIsOurs(ctx, step); err != nil {
			return core.Result{}, nil, err
		}
	}
	err = Retry(ctx, func(ctx context.Context) (err error) {
		result, err = r.Log.Change(ctx, r.by, target, c)
		return err
	})
	if err != nil {
		return core.Result{}, nil, err
	}
	if enabled, ok := c.After[core.KeyEnabled]; ok && ours {
		turned = &store.Switch{Connector: target.Name(), Target: string(step.Target), StudentNumber: c.StudentNumber,
			On: enabled == strconv.FormatBool(true), Created: c.Kind == core.ChangeCreate}
	}
	return result, turned, nil
}

// disableIsOurs reports whether the account will be off because of Enrollwright.
// If a person got there first, it must never be turned on again for them.
func (r *run) disableIsOurs(ctx context.Context, step plan.Step) (bool, error) {
	var now core.Account
	err := Retry(ctx, func(ctx context.Context) (err error) {
		now, err = r.Connectors[step.Target].Get(ctx, step.Change.TargetID)
		return err
	})
	if err != nil || now.Enabled {
		return true, err
	}
	ours, err := r.DB.MayHaveMade(ctx, r.report.Plan.ID, step.Change.StudentNumber, step.Change.ID)
	if err != nil {
		err = fmt.Errorf("%w: %w", errNotRead, err)
	}
	return ours, err
}

// needsFailedOU reports whether a change needs an OU that could not be created.
func (r *run) needsFailedOU(step plan.Step) bool {
	placement, ok := step.Change.After[core.KeyPlacement]
	return ok && slices.ContainsFunc(r.failedOUs[step.Target], func(ou string) bool {
		return within(step.Target, placement, ou)
	})
}

// within reports whether an OU is another one or below it.
func within(target config.Target, path, ou string) bool {
	names, above := rules.SplitPlacement(target, path), rules.SplitPlacement(target, ou)
	return len(names) >= len(above) && slices.EqualFunc(names[:len(above)], above, func(x, y string) bool {
		return core.FoldCase(x) == core.FoldCase(y)
	})
}

// ReasonFor says why a change failed in words of our own, because a directory's
// message can contain a student's name.
func ReasonFor(err error) string {
	_, again := temporary(err)
	switch {
	case errors.Is(err, core.ErrStaleVersion):
		return "it changed after the plan was made"
	case errors.Is(err, core.ErrNewPlan):
		return "the plan no longer fits the directory"
	case errors.Is(err, core.ErrNotFound):
		return "it no longer exists"
	case errors.Is(err, core.ErrRefused):
		return "the connector refuses to touch it"
	case again:
		return "the directory was not available, even after several tries"
	default:
		return "the directory reported an error"
	}
}

// hideDetail removes a connector's own error, which can contain a student's name,
// from one that says that the result could not be saved.
func hideDetail(err error) error {
	if errors.Is(err, audit.ErrResultNotSaved) {
		return fmt.Errorf("%w. Check that the disk is not full, then apply the plan again", audit.ErrResultNotSaved)
	}
	return err
}
