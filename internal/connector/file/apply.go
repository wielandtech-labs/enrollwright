// SPDX-License-Identifier: AGPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Apply carries out one change and saves the file. If the account already
// matches the change, it succeeds without writing, so a retry is safe even when
// the first attempt succeeded and its response was lost.
func (d *Directory) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, err := d.apply(ctx, c)
	if err != nil {
		return core.Result{}, fmt.Errorf("%s in %s: %w", c.Kind, d.Name(), err)
	}
	return result, nil
}

func (d *Directory) apply(ctx context.Context, c core.Change) (core.Result, error) {
	if err := ctx.Err(); err != nil {
		return core.Result{}, err
	}
	if d.lock == nil {
		return core.Result{}, errors.New("the file is closed")
	}
	if !d.Capabilities().Supports(c.Kind) {
		return core.Result{}, errors.New("a file target does not support this change")
	}
	if err := checkChange(c); err != nil {
		return core.Result{}, err
	}
	// Read the file every time, to notice edits made by hand during a run.
	t, err := d.load()
	if err != nil {
		return core.Result{}, err
	}

	var rw *row
	if c.Kind == core.ChangeCreate {
		rw, err = t.create(c)
	} else {
		rw, err = t.change(c)
	}
	if err != nil {
		return core.Result{}, err
	}
	if rw.changed {
		if err := d.save(t); err != nil {
			return core.Result{}, err
		}
	}
	return core.Result{TargetID: t.get(rw, colTargetID), Version: t.version(rw)}, nil
}

// checkChange refuses a change that asks for something its kind doesn't do.
// Ignoring the extra part would report a success that didn't happen.
func checkChange(c core.Change) error {
	if c.StudentNumber == "" {
		return errors.New("the change has no student number")
	}
	hasPassword := !c.Password.IsZero()
	if hasPassword && c.Kind != core.ChangeCreate && c.Kind != core.ChangeSetPassword {
		return errors.New("this change can't set a password")
	}

	var allowed, required []string
	fields := false
	values := c.After
	switch c.Kind {
	case core.ChangeCreate:
		required = []string{core.KeyStudentNumber, core.KeyUsername, core.KeyEnabled}
		allowed = []string{core.KeyEmail, core.KeyPlacement, core.KeyMustChangePassword}
		fields = true
	case core.ChangeUpdate:
		allowed = []string{core.KeyStudentNumber, core.KeyEmail}
		fields = true
	case core.ChangeMove:
		required = []string{core.KeyPlacement}
	case core.ChangeDisable, core.ChangeEnable:
		required = []string{core.KeyEnabled}
	case core.ChangeSetPassword:
		if !hasPassword {
			return errors.New("the change has no password")
		}
		allowed = []string{core.KeyMustChangePassword}
	case core.ChangeAddGroup:
		required = []string{core.KeyGroup}
	case core.ChangeRemoveGroup:
		if len(c.After) > 0 {
			return errors.New("remove_group names its group in the before values")
		}
		required = []string{core.KeyGroup}
		values = c.Before
	}

	for _, key := range required {
		if values[key] == "" {
			return fmt.Errorf("the change has no %s", key)
		}
	}
	for key, value := range values {
		isField := fields && strings.HasPrefix(key, fieldPrefix) && key != fieldPrefix
		if !isField && !slices.Contains(required, key) && !slices.Contains(allowed, key) {
			return fmt.Errorf("this change can't set %q", key)
		}
		// Line breaks don't survive a CSV file unchanged, so the account would
		// look different on every run.
		if !cleanText(key) || !cleanText(value) {
			return fmt.Errorf("%q contains a control character or invalid text", key)
		}
	}
	if v, ok := values[core.KeyMustChangePassword]; ok && v != "true" {
		return fmt.Errorf("%s can only be true", core.KeyMustChangePassword)
	}

	switch c.Kind {
	case core.ChangeCreate:
		if values[core.KeyStudentNumber] != c.StudentNumber {
			return errors.New("the change names two student numbers")
		}
		if v := values[core.KeyEnabled]; v != "true" && v != "false" {
			return errors.New("enabled must be true or false")
		}
	case core.ChangeUpdate:
		if n, ok := values[core.KeyStudentNumber]; ok && n != c.StudentNumber {
			return errors.New("the change names two student numbers")
		}
		if len(values) == 0 {
			return errors.New("the change has nothing to update")
		}
	case core.ChangeDisable, core.ChangeEnable:
		if values[core.KeyEnabled] != strconv.FormatBool(c.Kind == core.ChangeEnable) {
			return errors.New("the enabled value contradicts the kind of change")
		}
	case core.ChangeAddGroup, core.ChangeRemoveGroup:
		group := values[core.KeyGroup]
		if strings.Contains(group, listSeparator) {
			return fmt.Errorf("a file target can't hold a group name with %q in it", listSeparator)
		}
		if strings.TrimSpace(group) != group {
			return errors.New("a file target can't hold a group name that starts or ends with a space")
		}
	}
	return nil
}

func cleanText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// create adds an account, or finds the one an earlier attempt added.
func (t *table) create(c core.Change) (*row, error) {
	var existing []*row
	for _, rw := range t.rows {
		if t.get(rw, colStudentNumber) == c.StudentNumber {
			existing = append(existing, rw)
		}
	}
	if len(existing) > 0 {
		rw := existing[0]
		if err := refuseProtected(t.account(rw)); err != nil {
			return nil, err
		}
		if len(existing) == 1 && t.matches(rw, c) {
			return rw, nil
		}
		return nil, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
	}

	for _, rw := range t.rows {
		names := append(splitList(t.get(rw, colAliases)), t.get(rw, colUsername))
		if slices.ContainsFunc(names, func(name string) bool {
			return strings.EqualFold(name, c.After[core.KeyUsername])
		}) {
			return nil, fmt.Errorf("the username is taken: %w", core.ErrStaleVersion)
		}
		if email := c.After[core.KeyEmail]; email != "" && strings.EqualFold(t.get(rw, colEmail), email) {
			return nil, fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
		}
	}

	rw := t.addRow()
	t.set(rw, colTargetID, t.newID(c.StudentNumber))
	t.set(rw, colPrivileged, "false")
	return rw, t.write(rw, c)
}

// newID is based on the student number, so that the same run always gives the
// same file.
func (t *table) newID(studentNumber string) string {
	id := "file-" + studentNumber
	for n := 2; ; n++ {
		if _, err := t.find(id); err != nil {
			return id
		}
		id = fmt.Sprintf("file-%s-%d", studentNumber, n)
	}
}

// change edits an account that exists.
func (t *table) change(c core.Change) (*row, error) {
	rw, err := t.find(c.TargetID)
	if err != nil {
		return nil, err
	}
	acct := t.account(rw)
	if err := refuseProtected(acct); err != nil {
		return nil, err
	}
	_, linking := c.After[core.KeyStudentNumber]
	switch {
	case acct.StudentNumber == "" && !linking:
		return nil, fmt.Errorf("the account is not linked to a student: %w", core.ErrRefused)
	case acct.StudentNumber != "" && acct.StudentNumber != c.StudentNumber:
		return nil, fmt.Errorf("the account is linked to another student: %w", core.ErrRefused)
	}
	if t.matches(rw, c) {
		return rw, nil
	}
	if c.BaseVersion != acct.Version {
		return nil, core.ErrStaleVersion
	}
	if email := c.After[core.KeyEmail]; email != "" {
		for _, other := range t.rows {
			if other != rw && strings.EqualFold(t.get(other, colEmail), email) {
				return nil, fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
			}
		}
	}
	return rw, t.write(rw, c)
}

func refuseProtected(acct core.Account) error {
	if acct.Privileged {
		return fmt.Errorf("the account has an admin role: %w", core.ErrRefused)
	}
	if acct.ReadOnly {
		return fmt.Errorf("the account is managed by another system: %w", core.ErrRefused)
	}
	return nil
}

// matches reports whether the account already looks as the change wants it.
func (t *table) matches(rw *row, c core.Change) bool {
	switch c.Kind {
	case core.ChangeAddGroup:
		return slices.Contains(splitList(t.get(rw, colGroups)), c.After[core.KeyGroup])
	case core.ChangeRemoveGroup:
		return !slices.Contains(splitList(t.get(rw, colGroups)), c.Before[core.KeyGroup])
	}
	for key, want := range c.After {
		got := t.get(rw, key) // the keys are also the column names
		if key == core.KeyEnabled || key == core.KeyMustChangePassword {
			got = strings.ToLower(got)
		}
		if got != want {
			return false
		}
	}
	if c.Kind == core.ChangeSetPassword && c.After[core.KeyMustChangePassword] == "" && t.mustChange(rw) {
		return false
	}
	return c.Password.IsZero() || passwordMatches(t.get(rw, colPasswordHash), c.Password)
}

func (t *table) write(rw *row, c core.Change) error {
	groups := splitList(t.get(rw, colGroups))
	switch c.Kind {
	case core.ChangeAddGroup:
		groups = append(groups, c.After[core.KeyGroup])
		t.set(rw, colGroups, strings.Join(groups, listSeparator))
		return nil
	case core.ChangeRemoveGroup:
		groups = slices.DeleteFunc(groups, func(g string) bool { return g == c.Before[core.KeyGroup] })
		t.set(rw, colGroups, strings.Join(groups, listSeparator))
		return nil
	}
	if c.Kind == core.ChangeSetPassword {
		t.set(rw, colMustChange, "") // unless the change sets it below
	}
	// In order, so that new columns always come out the same way.
	for _, key := range slices.Sorted(maps.Keys(c.After)) {
		t.set(rw, key, c.After[key])
	}
	if !c.Password.IsZero() && !passwordMatches(t.get(rw, colPasswordHash), c.Password) {
		hash, err := hashPassword(c.Password)
		if err != nil {
			return err
		}
		t.set(rw, colPasswordHash, hash)
	}
	return nil
}
