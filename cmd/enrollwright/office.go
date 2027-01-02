// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

// eventsPerPage is how many events of the audit log a page shows.
const eventsPerPage = 100

// officeWork does the work of the dashboard's other pages. Like deskWork, it opens
// everything anew each time.
type officeWork struct {
	files serviceFiles
	runs  *scheduler // carries out the runs that people ask for
}

var _ web.Office = officeWork{}

// officeIn is what reading needs. Nothing in it can change anything.
type officeIn struct {
	settings *config.Settings
	view     *store.View
	plans    *planstore.Reader
}

func (in officeIn) local(t time.Time) time.Time { return t.In(in.settings.District.Timezone) }

func (in officeIn) today() time.Time { return lifecycle.Day(in.local(time.Now())) }

// read opens the database without its lock. Command shows the same thing.
func (o officeWork) read(ctx context.Context, command string, use func(officeIn) error) error {
	opts := planOptions{previewOptions: previewOptions{settings: o.files.settings, database: o.files.database, secrets: o.files.secrets}}
	return officeError(command, readPlans(ctx, opts, func(settings *config.Settings, view *store.View, plans *planstore.Reader) error {
		return use(officeIn{settings, view, plans})
	}))
}

// officeError leaves out what an error could say about a student. Command is the one
// that shows the whole error.
func officeError(command string, err error) error {
	err = single(err)
	if err == nil || errors.Is(err, web.ErrBusy) || errors.Is(err, store.ErrNoPlan) || errors.Is(err, web.ErrNoRun) || errors.Is(err, context.Canceled) {
		return err
	}
	if refusal, ok := errors.AsType[web.Refusal](err); ok {
		return refusal
	}
	if text, known := knownProblem(err); known {
		return errors.New(text)
	}
	return fmt.Errorf("something went wrong with a directory or the database. To see what, run \"enrollwright %s\" as the user that the dashboard runs as", command)
}

func (o officeWork) Home(ctx context.Context) (home *web.HomeData, err error) {
	err = o.read(ctx, "plan list", func(in officeIn) error {
		home = &web.HomeData{}
		latest, found, err := in.view.LatestImport(ctx)
		if err != nil {
			return err
		}
		if found {
			latest.ImportedAt = in.local(latest.ImportedAt)
			home.Import = &latest
		}
		plans, err := in.plans.List(ctx)
		if err != nil {
			return err
		}
		for _, p := range plans {
			switch {
			case p.Problem != nil || !p.State.Open():
			case p.State == planstore.StateNeedsApproval:
				home.Waiting = append(home.Waiting, in.localPlan(p.Plan))
			default:
				home.Open = append(home.Open, in.localPlan(p.Plan))
			}
		}
		runs, err := in.view.ServiceRuns(ctx, 1)
		if err != nil {
			return err
		}
		if len(runs) > 0 {
			run := o.row(in, runs[0])
			home.Run = &run
		}
		home.Now = o.runsNow(runs)
		home.Warnings, err = officeWarnings(ctx, in, home.Run)
		if o.runs != nil {
			for _, text := range o.runs.watch.alertWarnings(in.settings.District.Timezone) {
				home.Warnings = append(home.Warnings, web.Warning{Text: text})
			}
		}
		return err
	})
	return home, err
}

func officeWarnings(ctx context.Context, in officeIn, run *web.RunRow) ([]web.Warning, error) {
	var warnings []web.Warning
	add := func(text, link, label string) {
		warnings = append(warnings, web.Warning{Text: text, Link: link, LinkText: label})
	}
	if run != nil {
		switch run.Outcome {
		case store.RunFailed:
			add("The last run failed. The reason is below.", "", "")
		case store.RunRejected:
			add("The last run rejected the export. The reason is below.", "", "")
		case store.RunPartial:
			add("The last run did not make all of its changes.", "", "")
		case store.RunInterrupted:
			add("The last run was stopped before its end.", "", "")
		}
	}
	status, err := rollover.Load(ctx, in.view, in.settings, time.Now())
	if err != nil {
		return nil, err
	}
	if status.NeedsPerson() {
		add("A person has to do something about the rollover.", "/rollover", "Look at the rollover")
	}
	enabled, err := in.view.EnabledTargets(ctx)
	if err != nil {
		return nil, err
	}
	if len(enabled) == 0 {
		add("No target is turned on, so no account is changed. New usernames in a saved plan are permanent all the same.", "/targets", "Look at the targets")
	}
	resets, err := in.view.PasswordResets(ctx)
	if err != nil {
		return nil, err
	}
	unfinished := 0
	for _, r := range resets {
		if !r.Done() {
			unfinished++
		}
	}
	if unfinished > 0 {
		add(fmt.Sprintf("Password resets that did not reach every account: %d. The next run tries them again.", unfinished), "", "")
	}
	items, _, err := in.view.LatestReview(ctx)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 {
		add(fmt.Sprintf("Things that the last run or preview could not decide: %d.", len(items)), "/review", "Look at the review items")
	}
	return warnings, nil
}

func (in officeIn) localPlan(p planstore.Plan) planstore.Plan {
	p.CreatedAt = in.local(p.CreatedAt)
	if !p.ApprovedAt.IsZero() {
		p.ApprovedAt = in.local(p.ApprovedAt)
	}
	return p
}

func (o officeWork) Plans(ctx context.Context) (plans []planstore.Listed, err error) {
	err = o.read(ctx, "plan list", func(in officeIn) error {
		plans, err = in.plans.List(ctx)
		for i := range plans {
			plans[i].Plan = in.localPlan(plans[i].Plan)
		}
		return err
	})
	return plans, err
}

func (o officeWork) Plan(ctx context.Context, id int64) (data *web.PlanData, err error) {
	err = o.read(ctx, fmt.Sprintf("plan show %d", id), func(in officeIn) error {
		p, err := in.plans.Get(ctx, id)
		if errors.Is(err, planstore.ErrEdited) || errors.Is(err, planstore.ErrOtherKey) {
			return refusePlan(id, err)
		}
		if err != nil {
			return err
		}
		report, err := planReport(ctx, in.view, in.settings, p, true)
		if err != nil {
			return err
		}
		report.Import.At = in.local(report.Import.At)
		runs, err := in.view.ServiceRuns(ctx, 1)
		if err != nil {
			return err
		}
		data = &web.PlanData{Plan: in.localPlan(p.Plan), Report: report, Now: o.runsNow(runs)}
		made, err := in.plans.Progress(ctx, p)
		if errors.Is(err, planstore.ErrEdited) {
			return refusePlan(id, err)
		}
		if err != nil {
			return err
		}
		if len(made) > 0 || p.State == planstore.StateApplying || p.State == planstore.StatePartial || p.State == planstore.StateApplied {
			data.Made = make([]bool, len(p.Steps))
			for i, step := range p.Steps {
				_, data.Made[i] = made[step.Change.ID]
			}
		}
		return nil
	})
	return data, err
}

func refusePlan(id int64, err error) web.Refusal {
	known := planstore.ErrEdited
	if errors.Is(err, planstore.ErrOtherKey) {
		known = planstore.ErrOtherKey
	}
	return web.Refusal(fmt.Sprintf("Plan %d can't be shown or used: %v. Make a new plan on the home page.", id, known))
}

func (o officeWork) Decide(ctx context.Context, d web.Decision) error {
	return officeError(fmt.Sprintf("plan show %d", d.Plan), o.decide(ctx, d))
}

func (o officeWork) decide(ctx context.Context, d web.Decision) (err error) {
	settings, err := config.Load(o.files.settings)
	if err != nil {
		return err
	}
	keys, err := secrets.Open(o.files.secrets)
	if err != nil {
		return err
	}
	db, err := openWhenFree(ctx, o.files.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	plans, err := planstore.Open(ctx, db, keys, settings, time.Now)
	if err != nil {
		return err
	}
	word := "rejected"
	if d.Approve {
		word = "approved"
		p, err := plans.Get(ctx, d.Plan)
		if err != nil {
			return refuseDecision(ctx, plans, d.Plan, word, err)
		}
		off := 0
		for _, step := range p.Steps {
			if step.Change.Kind == core.ChangeDisable {
				off++
			}
		}
		if p.State == planstore.StateNeedsApproval && off > 0 && d.AccountsToTurnOff != off {
			return web.Refusal("The number of accounts that you typed is not the number that this plan turns off. The plan is not approved. Check the plan, then type its number.")
		}
		err = plans.Approve(ctx, d.Plan, d.Person, d.Reason)
		return refuseDecision(ctx, plans, d.Plan, word, err)
	}
	return refuseDecision(ctx, plans, d.Plan, word, plans.Reject(ctx, d.Plan, d.Person, d.Reason))
}

// refuseDecision explains why a plan was not approved or rejected.
func refuseDecision(ctx context.Context, plans *planstore.Store, id int64, word string, err error) error {
	switch {
	case errors.Is(err, planstore.ErrEdited), errors.Is(err, planstore.ErrOtherKey):
		return refusePlan(id, err)
	case !errors.Is(err, planstore.ErrExpired) && !errors.Is(err, planstore.ErrWrongState):
		return err
	}
	p, getErr := plans.Get(ctx, id)
	if getErr != nil {
		return errors.Join(err, getErr)
	}
	if p.State != planstore.StateExpired {
		return web.Refusal(fmt.Sprintf("Plan %d was not %s, because its state has changed. It is shown below.", id, word))
	}
	return refuseExpired(p.Plan, word)
}

// refuseExpired says why an expired plan was not approved, rejected or applied.
func refuseExpired(p planstore.Plan, word string) web.Refusal {
	where := "home page"
	if p.RolloverYear != 0 {
		where = "rollover page"
	}
	return web.Refusal(fmt.Sprintf("Plan %d was not %s, because it has expired: %s. No account was changed. Make a new plan on the %s.", p.ID, word, p.ClosedReason, where))
}

// lines looks up the names and schools of students, for a list with one line for each.
func (in officeIn) lines(ctx context.Context, contents preview.Contents) (preview.Report, error) {
	students, err := in.view.Students(ctx)
	if err != nil {
		return preview.Report{}, err
	}
	contents.Settings, contents.Students = in.settings, make(map[string]core.Student, len(students))
	for _, s := range students {
		contents.Students[s.StudentNumber] = s.Student
	}
	return preview.NewReport(contents, true)
}

func (o officeWork) Pending(ctx context.Context) (rows []web.PendingRow, err error) {
	err = o.read(ctx, "preview --details", func(in officeIn) error {
		pending, err := in.view.PendingDisables(ctx)
		if err != nil {
			return err
		}
		holds, err := in.view.Holds(ctx, in.today())
		if err != nil {
			return err
		}
		held := map[string]string{}
		for _, h := range holds {
			held[h.StudentNumber] = h.Until.Format(time.DateOnly)
		}
		// The soonest first, and those without a date last.
		slices.SortStableFunc(pending, func(x, y store.PendingDisable) int {
			if x.Due.IsZero() != y.Due.IsZero() {
				return y.Due.Compare(x.Due)
			}
			return x.Due.Compare(y.Due)
		})
		var contents preview.Contents
		for _, p := range pending {
			contents.Waiting = append(contents.Waiting, preview.Waiting{StudentNumber: p.StudentNumber, Due: p.Due, Reason: p.Reason})
		}
		report, err := in.lines(ctx, contents)
		for _, w := range report.Waiting {
			rows = append(rows, web.PendingRow{WaitReport: w, HoldUntil: held[w.Number]})
		}
		return err
	})
	return rows, err
}

func (o officeWork) Holds(ctx context.Context) (data *web.HoldsData, err error) {
	err = o.read(ctx, "hold list", func(in officeIn) error {
		today := in.today()
		data = &web.HoldsData{Earliest: today.Format(time.DateOnly), Latest: today.AddDate(1, 0, 0).Format(time.DateOnly)}
		holds, err := in.view.Holds(ctx, today)
		if err != nil {
			return err
		}
		off, err := in.view.TurnedOff(ctx)
		if err != nil {
			return err
		}
		turnedOff := map[string]bool{}
		for _, a := range off {
			turnedOff[a.StudentNumber] = turnedOff[a.StudentNumber] || !a.Created
		}
		var contents preview.Contents
		for _, h := range holds {
			contents.Waiting = append(contents.Waiting, preview.Waiting{StudentNumber: h.StudentNumber})
		}
		report, err := in.lines(ctx, contents)
		if err != nil {
			return err
		}
		for i, h := range holds {
			data.Holds = append(data.Holds, web.HoldRow{
				Student: report.Waiting[i].Student, Until: h.Until.Format(time.DateOnly), Reason: h.Reason,
				Person: h.Person, At: in.local(h.At), Off: turnedOff[h.StudentNumber],
			})
		}
		return nil
	})
	return data, err
}

func (o officeWork) AddHold(ctx context.Context, form web.HoldForm) error {
	return o.changeHold(ctx, form, func(opts holdOptions, today time.Time) error {
		until, problem := holdUntil(form.Until, today)
		if problem != "" {
			return web.Refusal("The last day " + problem + ". Nothing was changed.")
		}
		return holdAdd(ctx, opts, today, until, io.Discard)
	})
}

func (o officeWork) EndHold(ctx context.Context, form web.HoldForm) error {
	return o.changeHold(ctx, form, func(opts holdOptions, today time.Time) error {
		return holdRemove(ctx, opts, today, io.Discard)
	})
}

func (o officeWork) changeHold(ctx context.Context, form web.HoldForm, change func(holdOptions, time.Time) error) error {
	settings, err := config.Load(o.files.settings)
	if err == nil {
		err = change(holdOptions{
			settings: o.files.settings, database: o.files.database, secrets: o.files.secrets,
			student: form.Number, reason: form.Reason, actor: actor{form.Person, openWhenFree},
		}, lifecycle.Day(time.Now().In(settings.District.Timezone)))
	}
	switch {
	case errors.Is(err, store.ErrHoldExists):
		return web.Refusal("This student already has a hold. To change it, end it first and add a new one. Nothing was changed.")
	case errors.Is(err, store.ErrNoHold):
		return web.Refusal("This student has no hold any more. Nothing was changed.")
	case errors.Is(err, store.ErrNoStudent):
		return web.Refusal("No student with this number was ever imported. Nothing was changed.")
	}
	return officeError("hold list", err)
}

func (o officeWork) Review(ctx context.Context) (data *web.ReviewData, err error) {
	err = o.read(ctx, "preview --details", func(in officeIn) error {
		items, at, err := in.view.LatestReview(ctx)
		if err != nil {
			return err
		}
		data = &web.ReviewData{}
		if !at.IsZero() {
			data.At = in.local(at)
		}
		var contents preview.Contents
		for _, i := range items {
			contents.Review = append(contents.Review, rules.ReviewItem{StudentNumber: i.StudentNumber, Kind: rules.ReviewKind(i.Kind), Detail: i.Detail})
		}
		report, err := in.lines(ctx, contents)
		data.Items = report.Review
		return err
	})
	return data, err
}

func (o officeWork) Rollover(ctx context.Context) (data *web.RolloverData, err error) {
	err = o.read(ctx, "rollover status", func(in officeIn) error {
		status, err := rollover.Load(ctx, in.view, in.settings, time.Now())
		if err != nil {
			return err
		}
		runs, err := in.view.ServiceRuns(ctx, 1)
		if err != nil {
			return err
		}
		data = &web.RolloverData{
			Year: status.Year, NeedsHelp: status.NeedsPerson(), Now: o.runsNow(runs), CanPreview: status.Problem() == "",
			CanFinish: status.State == lifecycle.RolloverApplying, ResetGrades: status.Plans.ResetGrades, WantsPasswords: in.settings.Rollover.ResetPasswords,
		}
		// Ask only after a preview has shown that it is needed.
		if last, found, err := in.view.LastRunOf(ctx, store.JobRolloverPlan); err != nil {
			return err
		} else if found && last.Outcome == store.RunNeedsYear {
			if moved, ok := errors.AsType[*rollover.NotMovedError](status.CheckSchoolYear(0)); ok {
				data.NotMoved, data.SchoolYear = moved.Why, moved.SchoolYear
			}
		}
		for line := range strings.Lines(status.Explain("preview the rollover below", func(plan int64) string { return fmt.Sprintf("open plan %d", plan) })) {
			if line = strings.TrimSpace(line); line != "" {
				data.Text = append(data.Text, line)
			}
		}
		plans, err := in.plans.List(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(plans, func(p planstore.Listed) bool { return p.Problem == nil && p.RolloverYear == status.Year })
		if i < 0 {
			return nil
		}
		p, err := in.plans.Get(ctx, plans[i].ID)
		if err != nil {
			return err
		}
		newest := in.localPlan(p.Plan)
		data.Plan = &newest
		report, err := in.lines(ctx, preview.Contents{Review: slices.DeleteFunc(p.Review, func(i rules.ReviewItem) bool {
			return !slices.Contains([]rules.ReviewKind{rollover.ReviewRetained, rollover.ReviewSkippedGrade, rollover.ReviewSchoolChanged, rollover.ReviewGraduate}, i.Kind)
		})})
		data.Exceptions = report.Review
		return err
	})
	return data, err
}

func (o officeWork) Audit(ctx context.Context, form web.AuditForm) (data *web.AuditData, err error) {
	err = o.read(ctx, "audit search", func(in officeIn) error {
		search := store.AuditSearch{StudentNumber: form.Number, BeforeID: form.Before, Limit: eventsPerPage + 1}
		day := func(text string, more int) (time.Time, error) {
			if text == "" {
				return time.Time{}, nil
			}
			t, err := time.ParseInLocation(time.DateOnly, text, in.settings.District.Timezone)
			return t.AddDate(0, 0, more), err
		}
		if search.Since, err = day(form.From, 0); err != nil {
			return err
		}
		if search.Until, err = day(form.To, 1); err != nil {
			return err
		}
		events, err := in.view.AuditEvents(ctx, search)
		if err != nil {
			return err
		}
		data = &web.AuditData{More: len(events) > eventsPerPage}
		for _, e := range events[:min(len(events), eventsPerPage)] {
			at, err := store.ParseTime(e.At)
			if err != nil {
				return err
			}
			details, err := auditDetails(e)
			if err != nil {
				return err
			}
			data.Events = append(data.Events, web.AuditRow{AuditEvent: e, Time: in.local(at), Details: details})
		}
		return nil
	})
	return data, err
}

// auditDetails says what an event changed, as "audit search" does.
func auditDetails(e store.AuditEvent) ([]string, error) {
	var fields []string
	var before, after map[string]string
	if err := cmp.Or(json.Unmarshal([]byte(e.Fields), &fields), json.Unmarshal([]byte(e.Before), &before), json.Unmarshal([]byte(e.After), &after)); err != nil {
		return nil, fmt.Errorf("event %d of the audit log can't be read", e.ID)
	}
	for i, field := range fields {
		old, hadOld := before[field]
		now, hasNew := after[field]
		switch {
		case hadOld && hasNew:
			fields[i] = field + ": " + old + " -> " + now
		case hadOld:
			fields[i] = field + ": was " + old
		case hasNew:
			fields[i] = field + ": " + now
		}
	}
	return fields, nil
}

func (o officeWork) Targets(ctx context.Context) (data *web.TargetsData, err error) {
	err = o.read(ctx, "target list", func(in officeIn) (err error) {
		enabled, err := in.view.EnabledTargets(ctx)
		if err != nil {
			return err
		}
		readers, err := openReaders(in.settings, o.files.secrets)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, closeReaders(readers)) }()
		names := map[config.Target]string{}
		for target, reader := range readers {
			names[target] = reader.Name()
		}
		on := apply.TargetsOn(enabled, names)
		data = &web.TargetsData{AutoApply: in.settings.Schedule != nil && in.settings.Schedule.AutoApply}
		for _, target := range in.settings.Targets {
			row := web.TargetRow{Target: target, Name: names[target], On: on[target]}
			if row.On {
				i := slices.IndexFunc(enabled, func(e store.EnabledTarget) bool { return e.Target == string(target) })
				row.By, row.At = enabled[i].Person, in.local(enabled[i].At)
			}
			data.Targets = append(data.Targets, row)
		}
		return nil
	})
	return data, err
}

func (o officeWork) SwitchTarget(ctx context.Context, person string, target config.Target, name string, on bool) error {
	settings, err := config.Load(o.files.settings)
	if err != nil {
		return officeError("target list", err)
	}
	if !slices.Contains(settings.Targets, target) || name == "" {
		return web.Refusal("The settings have no such target now. Nothing was changed.")
	}
	err = targetSwitch(ctx, settings, o.files.database, o.files.secrets, target, on, name, actor{person, openWhenFree}, io.Discard)
	if errors.Is(err, errOtherTarget) {
		return web.Refusal("The settings name another directory now than the one that the page showed. Nothing was changed. Look at the target again.")
	}
	return officeError("target list", err)
}

func (o officeWork) runsNow(newest []store.ServiceRun) web.RunsNow {
	var now web.RunsNow
	if len(newest) > 0 {
		now.Newest = newest[0].ID
	}
	if o.runs != nil {
		now.Going = o.runs.now.ID()
	}
	return now
}

func (o officeWork) row(in officeIn, r store.ServiceRun) web.RunRow {
	r.StartedAt = in.local(r.StartedAt)
	if !r.FinishedAt.IsZero() {
		r.FinishedAt = in.local(r.FinishedAt)
	}
	return web.RunRow{ServiceRun: r, Going: r.Outcome == "" && o.runs != nil && o.runs.now.ID() == r.ID}
}

func (o officeWork) Runs(ctx context.Context) (rows []web.RunRow, err error) {
	err = o.read(ctx, "plan list", func(in officeIn) error {
		runs, err := in.view.ServiceRuns(ctx, -1)
		for _, r := range runs {
			rows = append(rows, o.row(in, r))
		}
		return err
	})
	return rows, err
}

func (o officeWork) Run(ctx context.Context, id int64) (data *web.RunData, err error) {
	err = o.read(ctx, "plan list", func(in officeIn) error {
		// Before the run is read: if it ends in between, the page shows its end.
		going := o.runs != nil && o.runs.now.ID() == id
		r, found, err := in.view.ServiceRun(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return web.ErrNoRun
		}
		data = &web.RunData{RunRow: o.row(in, r)}
		data.Going = going && r.Outcome == ""
		newest, err := in.view.ServiceRuns(ctx, 1)
		if err != nil {
			return err
		}
		data.Now = o.runsNow(newest)
		if r.PlanID == 0 {
			return nil
		}
		if data.Made, data.Total, err = in.view.PlanCounts(ctx, r.PlanID); err != nil || data.Going {
			return err
		}
		// Reading all of a large plan takes a while, so not while the page updates itself.
		p, err := in.plans.Get(ctx, r.PlanID)
		switch {
		case errors.Is(err, planstore.ErrEdited), errors.Is(err, planstore.ErrOtherKey):
			return nil // the plan's own page says so
		case err != nil:
			return err
		}
		data.PlanState = p.State
		if r.Job != store.JobPlan && r.Job != store.JobRolloverPlan {
			schools, err := passwordSchools(ctx, in.view, in.plans, p)
			if err != nil {
				return err
			}
			data.NewPasswords = len(schools) > 0
		}
		skips, err := in.view.RunSkips(ctx, id)
		if err != nil || len(skips) == 0 {
			return err
		}
		items := make([]rules.ReviewItem, len(skips))
		for i, skip := range skips {
			items[i].StudentNumber = skip.StudentNumber
		}
		report, err := in.lines(ctx, preview.Contents{Review: items})
		if err != nil {
			return err
		}
		for i, skip := range skips {
			data.Skips = append(data.Skips, web.SkipRow{Student: report.Review[i].Student, RunSkip: skip})
		}
		return nil
	})
	return data, err
}

func (o officeWork) StartRun(ctx context.Context, form web.RunForm) (web.StartedRun, error) {
	if o.runs == nil {
		return web.StartedRun{}, errStopping
	}
	started, err := o.runs.ask(ctx, form)
	return started, officeError("plan list", err)
}

func (o officeWork) StopRun(_ context.Context, person string, id int64) error {
	if o.runs == nil || !o.runs.now.stop(id, person) {
		return web.Refusal("This run has ended already.")
	}
	return nil
}

func (o officeWork) FinishRollover(ctx context.Context, person, reason string) error {
	return officeError("rollover status", o.finishRollover(ctx, person, reason))
}

func (o officeWork) finishRollover(ctx context.Context, person, reason string) (err error) {
	settings, err := config.Load(o.files.settings)
	if err != nil {
		return err
	}
	keys, err := secrets.Open(o.files.secrets)
	if err != nil {
		return err
	}
	db, err := openWhenFree(ctx, o.files.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = finishIn(ctx, db, keys, settings, person, reason)
	if errors.Is(err, errCannotFinish) {
		return web.Refusal("Only a rollover that has started and is not finished can be ended. Nothing was changed.")
	}
	return err
}
