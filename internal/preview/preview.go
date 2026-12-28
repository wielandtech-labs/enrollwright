// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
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
}

// Preview is what a run would do now.
type Preview struct {
	Import  store.Import // the one the preview is based on
	Checked guard.Checked
	// Usernames holds the username of each student who should have an account.
	// The unsaved ones are only proposals.
	Usernames []rules.AssignedUsername
	// Waiting holds the students with an account that is due to be disabled
	// later, in student number order.
	Waiting []Waiting
	// Missing holds the numbers of students who were active, but are not in the
	// last import. Nothing changes for them.
	Missing []string

	// TargetNames holds the name that each connector gives its target.
	TargetNames map[config.Target]string
	// Groups holds the group names that the settings give now. Once the run has
	// happened, later ones need them. See plan.Input.
	Groups []string

	settings *config.Settings
	students map[string]core.Student
}

// Waiting is a student whose accounts will be disabled later.
type Waiting struct {
	StudentNumber string
	Due           time.Time // zero if there is no exit date to count from
	Reason        string
}

// Make works out a preview. It fails with ErrNoStudents before the first import,
// and with rules.ErrSchoolYearUnknown if it needs to be told the school year.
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
		TargetNames: map[config.Target]string{}, students: map[string]core.Student{},
	}
	existing, accounts, err := p.read(ctx, in)
	if err != nil {
		return nil, err
	}
	saved, err := in.Students.Students(ctx)
	if err != nil {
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
		Settings: in.Settings, Today: latest.ImportedAt, SchoolYearEnd: in.SchoolYearEnd,
		SavedUsernames: usernames, Accounts: accounts,
	}
	var everyone []core.Student
	var numbers, later []string
	var waiting []Waiting
	reasons := map[string]string{}
	for _, s := range saved {
		everyone, numbers = append(everyone, s.Student), append(numbers, s.StudentNumber)
		p.students[s.StudentNumber] = s.Student
		d := lifecycle.Decide(s.Student, s.LastImportID != latest.ID, in.Settings, in.Today)
		switch d.State {
		case lifecycle.StateOn:
			want.Enable = append(want.Enable, s.Student)
		case lifecycle.StateOff:
			want.Disable = append(want.Disable, s.StudentNumber)
			reasons[s.StudentNumber] = d.Reason
		case lifecycle.StateWaiting:
			later = append(later, s.StudentNumber)
			waiting = append(waiting, Waiting{s.StudentNumber, d.Due, d.Reason})
		case lifecycle.StateMissing:
			p.Missing = append(p.Missing, s.StudentNumber)
		case lifecycle.StateNone:
		}
	}

	desired, err := rules.DesiredAccounts(want)
	if err != nil {
		return nil, err
	}
	p.Usernames = desired.Usernames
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
	check := func(result rules.AccountResult) (guard.Checked, error) {
		// Enable and SetPassword stay empty until returning students get a new
		// password, so an account that is off is only reported.
		made, err := plan.Make(plan.Input{
			Targets: in.Settings.Targets, Existing: existing, Desired: result.Accounts, Review: result.Review,
			Students: numbers, Groups: groups, Reasons: reasons,
		})
		if err != nil {
			return guard.Checked{}, err
		}
		return guard.Check(guard.Input{
			Plan: made, Existing: existing, Students: numbers,
			ManagedOUs: in.Settings.Placement.ManagedOUs, MaxDisablePercent: in.Settings.Limits.MaxDisablePercent,
		})
	}
	if p.Checked, err = check(desired); err != nil {
		return nil, err
	}

	// Plan the later disables on their own, to find the accounts that would
	// really be disabled. The rest are off already or must not be touched.
	want.Enable, want.Disable = nil, later
	if desired, err = rules.DesiredAccounts(want); err != nil {
		return nil, err
	}
	checked, err := check(desired)
	if err != nil {
		return nil, err
	}
	disabled := map[string]bool{}
	for _, step := range checked.Steps() {
		disabled[step.Change.StudentNumber] = true
	}
	p.Waiting = slices.DeleteFunc(waiting, func(w Waiting) bool { return !disabled[w.StudentNumber] })
	return p, nil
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
		existing[target], accounts[target] = e, e.Accounts
	}
	return existing, accounts, nil
}

// checkGroups fails with ErrGroups if students should be in a group that a target
// can't change.
func checkGroups(ctx context.Context, in Input, accounts []core.DesiredAccount) error {
	shown, err := shownKeys(in.Settings, false)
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
	return e, nil
}
