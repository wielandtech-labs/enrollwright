// SPDX-License-Identifier: AGPL-3.0-or-later

// Package memory is a directory kept in memory, for tests. It has OUs and groups,
// and is fast enough for a whole district. Nothing outside tests can choose it.
package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// Directory stands in for AD, Entra or Google. It is not safe for concurrent use.
type Directory struct {
	target   config.Target
	accounts []*account // in the order they were made
	byID     map[string]*account
	byNumber map[string]*account
	// Usernames and email addresses in lower case, each with its account.
	usernames, emails map[string]*account
	ous               []string
	hasOU             map[string]bool
	groups            []string
	writes            int // the source of target IDs and versions
}

type account struct {
	core.Account
	password   core.Secret
	mustChange bool
}

var (
	_ core.Connector     = (*Directory)(nil)
	_ core.OULister      = (*Directory)(nil)
	_ core.GroupLister   = (*Directory)(nil)
	_ core.StudentFinder = (*Directory)(nil)
)

// New returns a directory without accounts. The OUs are in the spelling of
// rules.Placement for this target.
func New(target config.Target, ous, groups []string) *Directory {
	d := &Directory{
		target: target, byID: map[string]*account{}, byNumber: map[string]*account{},
		usernames: map[string]*account{}, emails: map[string]*account{},
		ous: slices.Clone(ous), hasOU: map[string]bool{}, groups: append([]string{}, groups...),
	}
	for _, ou := range ous {
		d.hasOU[ou] = true
	}
	return d
}

// Add puts in an account that Enrollwright didn't make, such as an admin's.
func (d *Directory) Add(a core.Account) {
	d.add(&account{Account: clone(a)})
}

func (d *Directory) add(a *account) {
	d.accounts = append(d.accounts, a)
	d.byID[a.TargetID] = a
	if a.StudentNumber != "" {
		d.byNumber[a.StudentNumber] = a
	}
	d.usernames[strings.ToLower(a.Username)] = a
	if a.Email != "" {
		d.emails[strings.ToLower(a.Email)] = a
	}
}

// Name returns the target's name marked as memory, so that nobody mistakes it for
// a real directory.
func (d *Directory) Name() string { return string(d.target) + " (memory)" }

// Capabilities has every kind of change.
func (d *Directory) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: []core.ChangeKind{
		core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeDisable, core.ChangeEnable,
		core.ChangeSetPassword, core.ChangeAddGroup, core.ChangeRemoveGroup, core.ChangeCreateOU,
	}}
}

// ListOUs returns the path of every OU.
func (d *Directory) ListOUs(context.Context) ([]string, error) { return slices.Clone(d.ous), nil }

// ListGroups returns the name of every group.
func (d *Directory) ListGroups(context.Context) ([]string, error) { return slices.Clone(d.groups), nil }

// List returns every account.
func (d *Directory) List(context.Context) ([]core.Account, error) {
	list := make([]core.Account, len(d.accounts))
	for i, a := range d.accounts {
		list[i] = clone(a.Account)
	}
	return list, nil
}

// FindStudent returns the accounts that have the student number.
func (d *Directory) FindStudent(_ context.Context, studentNumber string) ([]core.Account, error) {
	list := []core.Account{}
	for _, a := range d.accounts {
		if a.StudentNumber == studentNumber {
			list = append(list, clone(a.Account))
		}
	}
	return list, nil
}

// Get returns one account.
func (d *Directory) Get(_ context.Context, id string) (core.Account, error) {
	a, ok := d.byID[id]
	if !ok {
		return core.Account{}, core.ErrNotFound
	}
	return clone(a.Account), nil
}

// CheckPassword reports whether an account has this password.
func (d *Directory) CheckPassword(_ context.Context, id string, password core.Secret) (bool, error) {
	a, ok := d.byID[id]
	if !ok {
		return false, core.ErrNotFound
	}
	return a.password.Reveal() == password.Reveal(), nil
}

// CheckMustChange reports whether the student must choose a new password at the
// next sign-in.
func (d *Directory) CheckMustChange(_ context.Context, id string) (bool, error) {
	a, ok := d.byID[id]
	if !ok {
		return false, core.ErrNotFound
	}
	return a.mustChange, nil
}

// Apply carries out one change. A change that was made already succeeds.
func (d *Directory) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	if err := ctx.Err(); err != nil {
		return core.Result{}, err
	}
	switch c.Kind {
	case core.ChangeCreateOU:
		return core.Result{}, d.createOU(c.After[core.KeyPlacement])
	case core.ChangeCreate:
		return d.create(c)
	}
	a, ok := d.byID[c.TargetID]
	if !ok {
		return core.Result{}, core.ErrNotFound
	}
	if a.Privileged || a.ReadOnly || a.StudentNumber != c.StudentNumber {
		return core.Result{}, core.ErrRefused
	}
	changed := &account{Account: clone(a.Account), password: a.password, mustChange: a.mustChange}
	if err := d.set(changed, c); err != nil {
		return core.Result{}, err
	}
	if same(a, changed) {
		return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
	}
	if c.BaseVersion != a.Version {
		return core.Result{}, core.ErrStaleVersion
	}
	if err := d.free(changed); err != nil {
		return core.Result{}, err
	}
	delete(d.emails, strings.ToLower(a.Email))
	changed.Version = d.next()
	*a = *changed
	if a.Email != "" {
		d.emails[strings.ToLower(a.Email)] = a
	}
	return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
}

func (d *Directory) createOU(ou string) error {
	if d.hasOU[ou] {
		return nil
	}
	parent := ""
	parts := rules.SplitPlacement(d.target, ou)
	if len(parts) == 0 {
		return errors.New("the change has no OU")
	}
	for _, part := range parts[:len(parts)-1] {
		parent = rules.JoinPlacement(d.target, parent, part)
	}
	if parent != "" && !d.hasOU[parent] {
		return fmt.Errorf("no parent OU %q", parent)
	}
	d.ous = append(d.ous, ou)
	d.hasOU[ou] = true
	return nil
}

func (d *Directory) create(c core.Change) (core.Result, error) {
	a := &account{Account: core.Account{
		StudentNumber: c.StudentNumber, Username: c.After[core.KeyUsername], Fields: map[string]string{},
	}}
	if a.StudentNumber == "" || a.Username == "" || c.Password.IsZero() {
		return core.Result{}, errors.New("a new account needs a student number, a username and a password")
	}
	if err := d.set(a, c); err != nil {
		return core.Result{}, err
	}
	if old, ok := d.byNumber[c.StudentNumber]; ok {
		if !same(old, a) {
			return core.Result{}, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
		}
		return core.Result{TargetID: old.TargetID, Version: old.Version}, nil
	}
	if err := d.free(a); err != nil {
		return core.Result{}, err
	}
	a.TargetID = "id-" + d.next()
	a.Version = d.next()
	d.add(a)
	return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
}

// free fails if another account has the username or the email address.
func (d *Directory) free(a *account) error {
	if other, ok := d.usernames[strings.ToLower(a.Username)]; ok && other.TargetID != a.TargetID {
		return fmt.Errorf("the username is taken: %w", core.ErrStaleVersion)
	}
	if other, ok := d.emails[strings.ToLower(a.Email)]; ok && other.TargetID != a.TargetID {
		return fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
	}
	return nil
}

// set copies a change's values to the account.
func (d *Directory) set(a *account, c core.Change) error {
	for key, value := range c.After {
		switch key {
		case core.KeyStudentNumber, core.KeyUsername, core.KeyMustChangePassword:
			// Create reads the first two, and the last goes with the password.
		case core.KeyEmail:
			a.Email = value
		case core.KeyEnabled:
			a.Enabled = value == strconv.FormatBool(true)
		case core.KeyPlacement:
			if !d.hasOU[value] {
				return errors.New("no such OU")
			}
			a.Placement = value
		case core.KeyGroup:
			if !slices.Contains(d.groups, value) {
				return errors.New("no such group")
			}
			if !slices.Contains(a.Groups, value) {
				a.Groups = append(a.Groups, value)
			}
		default:
			name, ok := strings.CutPrefix(key, core.FieldKey(""))
			if !ok {
				return fmt.Errorf("a change can't set %q", key)
			}
			if value == "" {
				delete(a.Fields, name)
			} else {
				a.Fields[name] = value
			}
		}
	}
	if c.Kind == core.ChangeRemoveGroup {
		a.Groups = slices.DeleteFunc(a.Groups, func(g string) bool { return g == c.Before[core.KeyGroup] })
	}
	if c.Kind == core.ChangeCreate || c.Kind == core.ChangeSetPassword {
		a.password, a.mustChange = c.Password, c.After[core.KeyMustChangePassword] == strconv.FormatBool(true)
	}
	return nil
}

func (d *Directory) next() string {
	d.writes++
	return strconv.Itoa(d.writes)
}

func clone(a core.Account) core.Account {
	a.Groups, a.Aliases, a.Fields = slices.Clone(a.Groups), slices.Clone(a.Aliases), maps.Clone(a.Fields)
	if a.Fields == nil {
		a.Fields = map[string]string{}
	}
	return a
}

// same compares what a change can alter.
func same(a, b *account) bool {
	return a.Username == b.Username && a.Email == b.Email && a.Enabled == b.Enabled && a.Placement == b.Placement &&
		slices.Equal(a.Groups, b.Groups) && maps.Equal(a.Fields, b.Fields) &&
		a.password.Reveal() == b.password.Reveal() && a.mustChange == b.mustChange
}
