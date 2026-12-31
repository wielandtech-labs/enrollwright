// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ErrNoStudents means nothing has ever been imported.
var ErrNoStudents = errors.New("no students have been imported into this database yet")

// ErrGroups means that the settings name a group that must not or can't be
// changed. It is the same for every student, so there is no preview until a
// person changes the settings or the group.
var ErrGroups = errors.New("the settings use groups that Enrollwright can't change")

// GroupChecker is implemented by a Reader whose target has groups that only
// something else may change, such as a rule in the directory.
type GroupChecker interface {
	// CheckGroups returns why students can't be put in these groups, by name. It
	// may add groups that the target itself needs. It leaves out a group that
	// doesn't exist, because a plan reports that.
	CheckGroups(ctx context.Context, names []string) (map[string]string, error)
}

// Input is what a preview is made from.
type Input struct {
	Settings *config.Settings
	Students *store.View
	Readers  map[config.Target]core.Reader // every target in the settings
	Today    time.Time
	// SchoolYearEnd is the year the last import's school year ends in, such as
	// 2027. Zero means to work it out from the date of that import.
	SchoolYearEnd int

	// Rollover asks for the changes that wait for the rollover too. A person has to
	// approve them.
	Rollover bool
	// ResetGrades holds the grades that get new passwords. It is only for a
	// rollover. A student who already got one in this year's rollover is left out.
	ResetGrades []core.Grade
}

// Preview is what a run would do now.
type Preview struct {
	Import  store.Import // the one the preview is based on
	Checked guard.Checked
	// Existing is what every target held.
	Existing map[config.Target]plan.Existing
	// Usernames holds the username of each student who should have an account.
	// The unsaved ones are only proposals.
	Usernames []rules.AssignedUsername
	// Waiting holds the students with an account that is due to be disabled
	// later, in student number order.
	Waiting []Waiting
	// Missing holds the students who were active, but are not in the last import.
	// Nothing changes for them yet.
	Missing []Missing

	// TargetNames holds the name that each connector gives its target.
	TargetNames map[config.Target]string
	// Servers holds the server that each target was read from, for connectors that
	// must use the same one to apply the plan.
	Servers map[config.Target]string
	// Groups holds the group names that the settings give now. Once the run has
	// happened, later ones need them. See plan.Input.
	Groups []string

	Rollover rollover.Status
	// Held holds the changes that wait for the rollover, without new OUs. It is
	// empty if HeldProblem says why they can't be worked out.
	Held        []plan.Step
	HeldProblem string
	// NeedSchoolYear is how many students wait because nobody has said which school
	// year it is. See rules.AccountResult.
	NeedSchoolYear int

	// Seen holds the account of each student who has exactly one in a target. Save
	// it with every plan, so that a later one notices if an account is gone.
	Seen []store.SeenAccount
	// GradYears holds the graduation years to save with every plan. See
	// KeepGradYears.
	GradYears []store.GradYear

	settings *config.Settings
	students map[string]core.Student
	known    []store.KnownAccount
	// cutOff holds the plan of each account that Enrollwright began and never
	// turned on.
	cutOff map[account]int64
}

type account struct{ connector, id, number string }

// Waiting is a student whose accounts will be disabled later.
type Waiting struct {
	StudentNumber string
	Due           time.Time // zero if there is no exit date to count from
	Reason        string
}

// Missing is a student who is not in the last import.
type Missing struct {
	StudentNumber string
	Imports       int // how many count toward lifecycle.missing_imports_before_inactive
}

// Make works out a preview. It fails with ErrNoStudents before the first import.
func Make(ctx context.Context, in Input) (*Preview, error) {
	p, err := prepare(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("make a preview: %w", err)
	}
	return p, nil
}

func prepare(ctx context.Context, in Input) (*Preview, error) {
	latest, found, err := in.Students.LatestImport(ctx)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNoStudents
	}
	p := &Preview{
		Import: latest, settings: in.Settings,
		TargetNames: map[config.Target]string{}, Servers: map[config.Target]string{}, students: map[string]core.Student{},
	}
	if p.Rollover, err = rollover.Load(ctx, in.Students, in.Settings, in.Today); err != nil {
		return nil, err
	}
	schoolYearEnd := in.SchoolYearEnd
	if schoolYearEnd == 0 {
		schoolYearEnd, _ = p.Rollover.SchoolYearEnd(latest.ImportedAt)
	}
	existing, accounts, err := p.read(ctx, in)
	if err != nil {
		return nil, err
	}
	p.Existing = existing
	saved, err := in.Students.Students(ctx)
	if err != nil {
		return nil, err
	}
	if p.GradYears, err = KeepGradYears(ctx, in.Students, saved, schoolYearEnd, !p.Rollover.Hold); err != nil {
		return nil, err
	}
	reservations, err := in.Students.ReservedUsernames(ctx)
	if err != nil {
		return nil, err
	}
	usernames := make([]rules.Username, len(reservations))
	for i, r := range reservations {
		usernames[i] = rules.Username{StudentNumber: r.StudentNumber, Username: r.Username, First: r.First, Last: r.Last}
	}

	// The grades are as old as the import, so today's date could give a
	// school year that they don't belong to.
	want := rules.AccountInput{
		Settings: in.Settings, Today: latest.ImportedAt, SchoolYearEnd: schoolYearEnd,
		SavedUsernames: usernames, Accounts: accounts, Hold: p.Rollover.Hold && !in.Rollover,
	}
	if p.known, err = in.Students.KnownAccounts(ctx); err != nil {
		return nil, err
	}
	turnOn, err := p.turnedOff(ctx, in, existing)
	if err != nil {
		return nil, err
	}
	want.TurnOn = turnOn
	if want.Gone, err = p.compareSeen(ctx, in, existing, saved); err != nil {
		return nil, err
	}
	matches, err := FindMatches(ctx, MatchInput{
		Settings: in.Settings, Students: in.Students, Existing: existing, Names: p.TargetNames, SchoolYearEnd: schoolYearEnd,
	})
	if err != nil {
		return nil, err
	}
	scanned, err := Scanned(ctx, in.Students, p.TargetNames)
	if err != nil {
		return nil, err
	}
	records, err := p.history(ctx, in, saved)
	if err != nil {
		return nil, err
	}
	var everyone []core.Student
	var numbers, later, createOff []string
	var waiting []Waiting
	reasons := map[string]string{}
	mustChange := map[config.Target][]string{}
	reset, err := p.resets(ctx, in, turnOn)
	if err != nil {
		return nil, err
	}
	decisions := make([]lifecycle.Decision, len(saved))
	for i, s := range saved {
		everyone, numbers = append(everyone, s.Student), append(numbers, s.StudentNumber)
		p.students[s.StudentNumber] = s.Student
		d := lifecycle.Decide(records[i], in.Settings, in.Today)
		decisions[i] = d
		switch d.State {
		case lifecycle.StateOn:
			reset.add(s.Student)
			want.Enable = append(want.Enable, s.Student)
			for _, target := range in.Settings.Targets {
				if rules.MustChangePassword(in.Settings, target, s.Grade) {
					mustChange[target] = append(mustChange[target], s.StudentNumber)
				}
			}
		case lifecycle.StateOff:
			want.Disable = append(want.Disable, s.StudentNumber)
			reasons[s.StudentNumber] = d.Reason
		case lifecycle.StateWaiting:
			later = append(later, s.StudentNumber)
			waiting = append(waiting, Waiting{s.StudentNumber, d.Due, d.Reason})
		case lifecycle.StateMissing:
			p.Missing = append(p.Missing, Missing{s.StudentNumber, d.Missed})
		case lifecycle.StateCreateOff:
			want.CreateOff, createOff = append(want.CreateOff, s.Student), append(createOff, s.StudentNumber)
		case lifecycle.StateNone:
		}
	}

	var exceptions []rules.ReviewItem
	if in.Rollover {
		if exceptions, err = p.exceptions(ctx, in, saved, records, decisions); err != nil {
			return nil, err
		}
	}
	desired, err := rules.DesiredAccounts(want)
	if err != nil {
		return nil, err
	}
	desired.Review = append(desired.Review, exceptions...)
	p.Usernames, p.NeedSchoolYear = desired.Usernames, desired.NeedSchoolYear
	if err := checkGroups(ctx, in, desired.Accounts); err != nil {
		return nil, err
	}
	groups, err := rules.GroupNames(in.Settings, everyone, usernames, want.Today, want.SchoolYearEnd)
	if err != nil {
		return nil, err
	}
	// Those of proposed usernames are not among the names yet.
	p.Groups = slices.Clone(groups)
	for _, a := range desired.Accounts {
		p.Groups = append(p.Groups, a.Groups...)
	}
	slices.Sort(p.Groups)
	p.Groups = slices.Compact(p.Groups)
	earlier, err := in.Students.EarlierGroups(ctx)
	if err != nil {
		return nil, err
	}
	groups = append(groups, earlier...)
	var keepGroups []string
	if want.Hold {
		if keepGroups, err = rules.HeldGroups(in.Settings, everyone, usernames, want.Today, want.SchoolYearEnd, append(slices.Clone(groups), p.Groups...)); err != nil {
			return nil, err
		}
	}
	check := func(result rules.AccountResult, keepGroups []string) (guard.Checked, error) {
		// Every account gets a new password when it is turned on. An old one could be
		// known to others, and one from the creation of an account that was never on
		// may be erased and was never printed.
		made, err := plan.Make(plan.Input{
			Targets: in.Settings.Targets, Existing: existing, Desired: result.Accounts, Review: result.Review,
			Students: numbers, Groups: groups, KeepGroups: keepGroups, Reasons: reasons, MustChange: mustChange,
			Enable: turnOn, SetPassword: reset.students, CreateOff: createOff,
		})
		if err != nil {
			return guard.Checked{}, err
		}
		return guard.Check(guard.Input{
			Plan: made, Existing: existing, Students: numbers, Scanned: scanned, Undecided: matches.Undecided(), Rollover: in.Rollover,
			ManagedOUs: in.Settings.Placement.ManagedOUs, MaxDisablePercent: in.Settings.Limits.MaxDisablePercent,
		})
	}
	if p.Checked, err = check(desired, keepGroups); err != nil {
		return nil, err
	}
	if want.Hold {
		// What the same run would change if nothing had to wait.
		want.Hold = false
		all, err := rules.DesiredAccounts(want)
		if err != nil {
			return nil, err
		}
		if all.NeedSchoolYear > p.NeedSchoolYear {
			p.HeldProblem = "Changes that depend on the graduation year wait for the rollover. They can't be counted until the school year is known."
		} else {
			checked, err := check(all, nil)
			if err != nil {
				return nil, err
			}
			p.Held = heldSteps(checked.Steps(), p.Checked.Steps())
		}
		want.Hold = true
	}

	// Plan the later disables on their own, to find the accounts that would
	// really be disabled. The rest are off already or must not be touched.
	want.Enable, want.CreateOff, want.Disable = nil, nil, later
	if desired, err = rules.DesiredAccounts(want); err != nil {
		return nil, err
	}
	checked, err := check(desired, keepGroups)
	if err != nil {
		return nil, err
	}
	disabled := map[string]bool{}
	for _, step := range checked.Steps() {
		// Accounts that are off already may still be moved.
		if step.Change.Kind == core.ChangeDisable {
			disabled[step.Change.StudentNumber] = true
		}
	}
	p.Waiting = slices.DeleteFunc(waiting, func(w Waiting) bool { return !disabled[w.StudentNumber] })
	return p, nil
}

// heldSteps returns the changes in all that are not in now. An update is held if
// any part of it is.
func heldSteps(all, now []plan.Step) []plan.Step {
	planned := make(map[string]bool, len(now))
	for _, step := range now {
		planned[step.Change.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(all), func(step plan.Step) bool {
		return planned[step.Change.ID] || step.Change.Kind == core.ChangeCreateOU
	})
}

// history returns what is known about each saved student, in the same order.
func (p *Preview) history(ctx context.Context, in Input, saved []store.SavedStudent) ([]lifecycle.Record, error) {
	holds, err := in.Students.Holds(ctx, lifecycle.Day(in.Today.In(in.Settings.District.Timezone)))
	if err != nil {
		return nil, err
	}
	until := make(map[string]time.Time, len(holds))
	for _, h := range holds {
		until[h.StudentNumber] = h.Until
	}
	oldest := int64(math.MaxInt64)
	for _, s := range saved {
		oldest = min(oldest, s.LastImportID)
	}
	newer, err := in.Students.ImportsAfter(ctx, oldest)
	if err != nil {
		return nil, err
	}
	imports := make([]lifecycle.Import, len(newer))
	for i, imp := range newer {
		imports[i] = lifecycle.Import{At: imp.ImportedAt, FileHash: imp.FileHash}
	}
	before := map[string]core.Grade{}
	if p.Rollover.Comparable {
		if before, err = in.Students.RolloverGrades(ctx); err != nil {
			return nil, err
		}
	}
	records := make([]lifecycle.Record, len(saved))
	for i, s := range saved {
		missed, _ := slices.BinarySearchFunc(newer, s.LastImportID+1, func(imp store.Import, id int64) int { return cmp.Compare(imp.ID, id) })
		records[i] = lifecycle.Record{
			Student: s.Student, InactiveSince: s.InactiveSince, Missed: imports[missed:], HeldUntil: until[s.StudentNumber],
		}
		if grade, ok := before[s.StudentNumber]; ok {
			records[i].GradeBefore, records[i].GradeBeforeYear = grade, p.Rollover.Year
		}
	}
	return records, nil
}

// turnedOff returns the students whose account Enrollwright turned off, created
// turned off, or began and never finished, for each target. Accounts that are on
// are left out.
func (p *Preview) turnedOff(ctx context.Context, in Input, existing map[config.Target]plan.Existing) (map[config.Target][]string, error) {
	saved, err := in.Students.TurnedOff(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.findCutOff(ctx, in, existing[config.TargetAD]); err != nil {
		return nil, err
	}
	ours := make(map[account]bool, len(saved))
	for _, a := range saved {
		ours[account{a.Connector, a.TargetID, a.StudentNumber}] = true
	}
	off := map[config.Target][]string{}
	for target, e := range existing {
		for _, a := range e.Accounts {
			id := account{p.TargetNames[target], a.TargetID, a.StudentNumber}
			if !a.Enabled && (ours[id] || p.cutOff[id] != 0) {
				off[target] = append(off[target], a.StudentNumber)
			}
		}
	}
	return off, nil
}

// findCutOff fills in cutOff. Only in AD does an account exist for a while before it
// is turned on. A plan that has seen the account before has decided about it, so if
// it is off later, a person turned it off.
func (p *Preview) findCutOff(ctx context.Context, in Input, existing plan.Existing) error {
	creates, err := in.Students.CutOffCreates(ctx)
	if err != nil {
		return err
	}
	name := p.TargetNames[config.TargetAD]
	begun := map[string]store.CutOffCreate{}
	for _, c := range creates {
		if c.Connector == name {
			begun[c.StudentNumber] = c // the last one
		}
	}
	seen := map[account]bool{}
	for _, a := range p.known {
		seen[account{a.Connector, a.TargetID, a.StudentNumber}] = true
	}
	p.cutOff = map[account]int64{}
	for _, a := range existing.Accounts {
		id := account{name, a.TargetID, a.StudentNumber}
		c, ok := begun[a.StudentNumber]
		if ok && !a.Enabled && !seen[id] && a.Username == c.Username && a.Email == c.Email {
			p.cutOff[id] = c.PlanID
		}
	}
	return nil
}

// compareSeen fills in Seen. It returns the ID of each account that a student had
// when an earlier plan was made, if they have none in that target now.
func (p *Preview) compareSeen(ctx context.Context, in Input, existing map[config.Target]plan.Existing, students []store.SavedStudent) (map[config.Target]map[string]string, error) {
	earlier := map[string]map[string]string{} // by connector and student number
	for _, a := range p.known {
		if earlier[a.Connector] == nil {
			earlier[a.Connector] = map[string]string{}
		}
		earlier[a.Connector][a.StudentNumber] = a.TargetID
	}
	gone := map[config.Target]map[string]string{}
	for _, target := range in.Settings.Targets {
		name := p.TargetNames[target]
		linked := map[string][]core.Account{}
		for _, a := range existing[target].Accounts {
			linked[a.StudentNumber] = append(linked[a.StudentNumber], a)
		}
		gone[target] = map[string]string{}
		for _, s := range students {
			accounts, id := linked[s.StudentNumber], earlier[name][s.StudentNumber]
			switch {
			case len(accounts) == 1:
				p.Seen = append(p.Seen, store.SeenAccount{
					KnownAccount: store.KnownAccount{Connector: name, Target: string(target), StudentNumber: s.StudentNumber, TargetID: accounts[0].TargetID},
					Enabled:      accounts[0].Enabled,
					CutOff:       p.cutOff[account{name, accounts[0].TargetID, s.StudentNumber}],
				})
			case len(accounts) == 0 && id != "":
				gone[target][s.StudentNumber] = id
			}
		}
	}
	return gone, nil
}

// read lists what every target holds now.
func (p *Preview) read(ctx context.Context, in Input) (map[config.Target]plan.Existing, map[config.Target][]core.Account, error) {
	existing := map[config.Target]plan.Existing{}
	accounts := map[config.Target][]core.Account{}
	for _, target := range in.Settings.Targets {
		reader := in.Readers[target]
		if reader == nil {
			return nil, nil, fmt.Errorf("there is no connection to %s", target)
		}
		p.TargetNames[target] = reader.Name()
		e, err := ReadTarget(ctx, reader)
		if err != nil {
			return nil, nil, err
		}
		if s, ok := reader.(interface{ Server() string }); ok {
			p.Servers[target] = s.Server()
		}
		existing[target], accounts[target] = e, e.Accounts
	}
	return existing, accounts, nil
}

// checkGroups fails with ErrGroups if students should be in a group that a target
// can't change.
func checkGroups(ctx context.Context, in Input, accounts []core.DesiredAccount) error {
	shown, err := ShownKeys(in.Settings, false)
	if err != nil {
		return err
	}
	var problems []string
	for _, target := range in.Settings.Targets {
		checker, ok := in.Readers[target].(GroupChecker)
		if !ok {
			continue
		}
		var names []string
		for _, a := range accounts {
			if a.Target == string(target) {
				names = append(names, a.Groups...)
			}
		}
		slices.Sort(names)
		names = slices.Compact(names)
		found, err := checker.CheckGroups(ctx, names)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(found)) {
			label := strconv.Quote(name)
			if slices.Contains(names, name) && !shown(core.KeyGroup) {
				label = "a group whose name can contain a student's name"
			}
			problems = append(problems, fmt.Sprintf("%s in %s: %s", label, in.Readers[target].Name(), found[name]))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%w:\n  %s", ErrGroups, strings.Join(slices.Compact(problems), "\n  "))
}

// ReadTarget lists what a target holds now.
func ReadTarget(ctx context.Context, reader core.Reader) (plan.Existing, error) {
	e := plan.Existing{Capabilities: reader.Capabilities()}
	var err error
	if e.Accounts, err = reader.List(ctx); err != nil {
		return plan.Existing{}, fmt.Errorf("list the accounts in %s: %w", reader.Name(), err)
	}
	if lister, ok := reader.(core.OULister); ok {
		if e.OUs, err = lister.ListOUs(ctx); err != nil {
			return plan.Existing{}, fmt.Errorf("list the OUs in %s: %w", reader.Name(), err)
		}
	}
	if lister, ok := reader.(core.GroupLister); ok {
		if e.Groups, err = lister.ListGroups(ctx); err != nil {
			return plan.Existing{}, fmt.Errorf("list the groups in %s: %w", reader.Name(), err)
		}
		if e.Groups == nil {
			e.Groups = []string{} // it has none; nil would mean that it can't say
		}
	}
	if numbers, ok := reader.(NumberReader); ok {
		e.OtherNumbers = numbers.OtherNumbers()
	}
	return e, nil
}
