// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// memory is a small directory with OUs and groups. It is not safe for concurrent use.
type memory struct {
	accounts   []core.Account
	passwords  map[string]core.Secret // by target ID
	mustChange map[string]bool
	ous        []string
	groups     []string
	writes     int // the source of target IDs and versions
}

var (
	_ core.OULister    = (*memory)(nil)
	_ core.GroupLister = (*memory)(nil)
)

func openMemory(t *testing.T) Target {
	t.Helper()
	m := &memory{
		accounts:   []core.Account{{TargetID: "admin", Username: "itadmin", Placement: "/Staff", Privileged: true, Version: "0"}},
		passwords:  map[string]core.Secret{},
		mustChange: map[string]bool{},
		ous:        []string{"/Staff", "/Students", "/Students/A", "/Students/B"},
		groups:     []string{"group-a", "group-b", "group-c", "group-d"},
	}
	return Target{
		Connector:    m,
		Prefix:       "ct",
		EmailDomain:  "students.example.org",
		Placements:   [2]string{"/Students/A", "/Students/B"},
		Groups:       [2]string{"group-a", "group-b"},
		MoreGroups:   []string{"group-c", "group-d"},
		Field:        "first_name",
		NewOUs:       [2]string{"/Students/New", "/Students/New/Grade 9"},
		ManyAccounts: 5,
		CheckPassword: func(_ context.Context, id string, password core.Secret) (bool, error) {
			return m.passwords[id].Reveal() == password.Reveal(), nil
		},
		CheckMustChange: func(_ context.Context, id string) (bool, error) { return m.mustChange[id], nil },
		Protected:       []string{"admin"},
	}
}

func TestMemoryPassesTheSuite(t *testing.T) { Run(t, openMemory) }

func (m *memory) Name() string { return "memory" }

func (m *memory) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: append(slices.Clone(kinds), core.ChangeCreateOU)}
}

func (m *memory) ListOUs(context.Context) ([]string, error) { return slices.Clone(m.ous), nil }

func (m *memory) ListGroups(context.Context) ([]string, error) { return slices.Clone(m.groups), nil }

func (m *memory) List(context.Context) ([]core.Account, error) {
	list := make([]core.Account, 0, len(m.accounts))
	for _, a := range m.accounts {
		list = append(list, clone(a))
	}
	return list, nil
}

func (m *memory) Get(_ context.Context, id string) (core.Account, error) {
	for _, a := range m.accounts {
		if a.TargetID == id {
			return clone(a), nil
		}
	}
	return core.Account{}, core.ErrNotFound
}

func (m *memory) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	switch c.Kind {
	case core.ChangeCreateOU:
		return core.Result{}, m.createOU(c.After[core.KeyPlacement])
	case core.ChangeCreate:
		return m.create(c)
	}

	old, err := m.Get(ctx, c.TargetID)
	if err != nil {
		return core.Result{}, err
	}
	if old.Privileged {
		return core.Result{}, core.ErrRefused
	}
	changed := clone(old)
	if err := m.set(&changed, c); err != nil {
		return core.Result{}, err
	}
	password, mustChange := m.passwords[old.TargetID], m.mustChange[old.TargetID]
	if c.Kind == core.ChangeSetPassword {
		password, mustChange = c.Password, c.After[core.KeyMustChangePassword] == "true"
	}
	if same(old, changed) && mustChange == m.mustChange[old.TargetID] && password.Reveal() == m.passwords[old.TargetID].Reveal() {
		return core.Result{TargetID: old.TargetID, Version: old.Version}, nil
	}
	if c.BaseVersion != old.Version {
		return core.Result{}, core.ErrStaleVersion
	}
	changed.Version = m.next()
	i := slices.IndexFunc(m.accounts, func(a core.Account) bool { return a.TargetID == old.TargetID })
	m.accounts[i] = changed
	m.passwords[old.TargetID], m.mustChange[old.TargetID] = password, mustChange
	return core.Result{TargetID: changed.TargetID, Version: changed.Version}, nil
}

func (m *memory) createOU(ou string) error {
	if slices.Contains(m.ous, ou) {
		return nil
	}
	if parent := path.Dir(ou); parent != "/" && !slices.Contains(m.ous, parent) {
		return fmt.Errorf("no parent OU %q", parent)
	}
	m.ous = append(m.ous, ou)
	return nil
}

func (m *memory) create(c core.Change) (core.Result, error) {
	for _, a := range m.accounts {
		if a.StudentNumber == c.StudentNumber {
			return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
		}
	}
	a := core.Account{
		StudentNumber: c.StudentNumber,
		Username:      c.After[core.KeyUsername],
		Fields:        map[string]string{},
	}
	if err := m.set(&a, c); err != nil {
		return core.Result{}, err
	}
	a.TargetID, a.Version = "id-"+m.next(), m.next()
	m.accounts = append(m.accounts, a)
	m.passwords[a.TargetID], m.mustChange[a.TargetID] = c.Password, c.After[core.KeyMustChangePassword] == "true"
	return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
}

// set copies a change's values to the account.
func (m *memory) set(a *core.Account, c core.Change) error {
	for key, value := range c.After {
		switch key {
		case core.KeyEmail:
			a.Email = value
		case core.KeyEnabled:
			a.Enabled = value == "true"
		case core.KeyPlacement:
			if !slices.Contains(m.ous, value) {
				return errors.New("no such OU")
			}
			a.Placement = value
		case core.KeyGroup:
			if !slices.Contains(m.groups, value) {
				return errors.New("no such group")
			}
			if !slices.Contains(a.Groups, value) {
				a.Groups = append(a.Groups, value)
			}
		case core.FieldKey("first_name"):
			a.Fields["first_name"] = value
		}
	}
	if c.Kind == core.ChangeRemoveGroup {
		a.Groups = slices.DeleteFunc(a.Groups, func(g string) bool { return g == c.Before[core.KeyGroup] })
	}
	return nil
}

func (m *memory) next() string {
	m.writes++
	return strconv.Itoa(m.writes)
}

func clone(a core.Account) core.Account {
	a.Groups, a.Fields = slices.Clone(a.Groups), maps.Clone(a.Fields)
	return a
}

// same compares what a change can alter.
func same(a, b core.Account) bool {
	return a.Email == b.Email && a.Enabled == b.Enabled && a.Placement == b.Placement &&
		slices.Equal(a.Groups, b.Groups) && maps.Equal(a.Fields, b.Fields)
}
