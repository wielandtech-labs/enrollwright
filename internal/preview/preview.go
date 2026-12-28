// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"
	"errors"
	"fmt"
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
	// Waiting holds the students with an account that is on, but is due to be
	// disabled later, in student number order.
	Waiting []Waiting
	// Missing is how many students who were active are not in the last import.
	// Nothing changes for them.
	Missing int

	settings *config.Settings
	names    map[config.Target]string // as the connectors give them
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
		names: map[config.Target]string{}, students: map[string]core.Student{},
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
	hasActive := map[string]bool{}
	for _, list := range accounts {
		for _, a := range list {
			if a.Enabled && a.StudentNumber != "" {
				hasActive[a.StudentNumber] = true
			}
		}
	}
	var everyone []core.Student
	var numbers []string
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
			if hasActive[s.StudentNumber] {
				p.Waiting = append(p.Waiting, Waiting{s.StudentNumber, d.Due, d.Reason})
			}
		case lifecycle.StateMissing:
			p.Missing++
		case lifecycle.StateNone:
		}
	}

	desired, err := rules.DesiredAccounts(want)
	if err != nil {
		return nil, err
	}
	p.Usernames = desired.Usernames
	groups, err := rules.GroupNames(in.Settings, everyone, usernames, want.Today, want.SchoolYearEnd)
	if err != nil {
		return nil, err
	}
	// Enable and SetPassword stay empty: nothing records yet which accounts
	// Enrollwright turned off, so an account that is off is only reported.
	made, err := plan.Make(plan.Input{
		Targets: in.Settings.Targets, Existing: existing, Desired: desired.Accounts, Review: desired.Review,
		Students: numbers, Groups: groups, Reasons: reasons,
	})
	if err != nil {
		return nil, err
	}
	p.Checked, err = guard.Check(guard.Input{
		Plan: made, Existing: existing, Students: numbers,
		ManagedOUs: in.Settings.Placement.ManagedOUs, MaxDisablePercent: in.Settings.Limits.MaxDisablePercent,
	})
	if err != nil {
		return nil, err
	}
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
		p.names[target] = reader.Name()
		e := plan.Existing{Capabilities: reader.Capabilities()}
		var err error
		if e.Accounts, err = reader.List(ctx); err != nil {
			return nil, nil, fmt.Errorf("list the accounts in %s: %w", reader.Name(), err)
		}
		if lister, ok := reader.(core.OULister); ok {
			if e.OUs, err = lister.ListOUs(ctx); err != nil {
				return nil, nil, fmt.Errorf("list the OUs in %s: %w", reader.Name(), err)
			}
		}
		if lister, ok := reader.(core.GroupLister); ok {
			if e.Groups, err = lister.ListGroups(ctx); err != nil {
				return nil, nil, fmt.Errorf("list the groups in %s: %w", reader.Name(), err)
			}
			if e.Groups == nil {
				e.Groups = []string{} // it has none; nil would mean that it can't say
			}
		}
		existing[target], accounts[target] = e, e.Accounts
	}
	return existing, accounts, nil
}
