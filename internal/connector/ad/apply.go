// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	normalAccount = 0x200

	// maxStudentNumber is the most characters that employeeID can hold.
	maxStudentNumber = 16
)

// Apply carries out one change. If the account already matches it, nothing is
// written, so it is safe to send a change again whose answer was lost.
func (c Connector) Apply(ctx context.Context, change core.Change) (core.Result, error) {
	var result core.Result
	err := c.call(ctx, func() (err error) {
		if err := check(change); err != nil {
			return err
		}
		switch change.Kind {
		case core.ChangeCreateOU:
			return c.createOU(change.After[core.KeyPlacement])
		case core.ChangeCreate:
			result, err = c.create(ctx, change)
		default:
			result, err = c.edit(ctx, change)
		}
		return err
	})
	if err != nil {
		return core.Result{}, err
	}
	return result, nil
}

// check refuses a change that is incomplete, or asks for something its kind
// doesn't do. Ignoring the extra part would report a success that didn't happen.
func check(c core.Change) error {
	var required, optional []string
	values, fields := c.After, false
	switch c.Kind {
	case core.ChangeCreateOU, core.ChangeMove:
		required = []string{core.KeyPlacement}
	case core.ChangeCreate:
		required = []string{core.KeyStudentNumber, core.KeyUsername, core.KeyEnabled, core.KeyPlacement}
		optional, fields = []string{core.KeyEmail, core.KeyMustChangePassword}, true
	case core.ChangeUpdate:
		// The student number links the account, and nothing else may go with it.
		optional, fields = []string{core.KeyEmail, core.KeyStudentNumber}, true
	case core.ChangeDisable, core.ChangeEnable:
		required = []string{core.KeyEnabled}
	case core.ChangeAddGroup:
		required = []string{core.KeyGroup}
	case core.ChangeRemoveGroup:
		if len(c.After) > 0 {
			return errors.New("remove_group names its group in the before values")
		}
		required, values = []string{core.KeyGroup}, c.Before
	case core.ChangeSetPassword:
		optional = []string{core.KeyMustChangePassword}
	default:
		return errors.New("unknown kind of change")
	}
	for _, key := range required {
		if values[key] == "" {
			return fmt.Errorf("the change has no %s", key)
		}
	}
	for key, value := range values {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) && (!fields || attributeFor(key) == "") {
			return fmt.Errorf("this change can't set %q", key)
		}
		if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%q contains a control character or invalid text", key)
		}
	}
	if value, ok := values[core.KeyMustChangePassword]; ok && value != "true" {
		return fmt.Errorf("%s can only be true", core.KeyMustChangePassword)
	}

	if _, ok := c.After[core.KeyStudentNumber]; ok && utf8.RuneCountInString(c.StudentNumber) > maxStudentNumber {
		return fmt.Errorf("the student number is longer than %d characters, the limit of employeeID in AD", maxStudentNumber)
	}
	needsPassword := c.Kind == core.ChangeCreate || c.Kind == core.ChangeSetPassword
	if needsPassword == c.Password.IsZero() {
		return errors.New("the password is missing, or this kind of change can't set one")
	}
	if (c.Kind == core.ChangeCreateOU) != (c.StudentNumber == "") {
		return errors.New("the student number is missing, or this kind of change has none")
	}
	enabled := c.After[core.KeyEnabled]
	switch c.Kind {
	case core.ChangeCreate:
		if c.After[core.KeyStudentNumber] != c.StudentNumber {
			return errors.New("the change names two student numbers")
		}
		if enabled != "true" && enabled != "false" {
			return errors.New("enabled must be true or false")
		}
	case core.ChangeDisable, core.ChangeEnable:
		if enabled != strconv.FormatBool(c.Kind == core.ChangeEnable) {
			return errors.New("the enabled value contradicts the kind of change")
		}
	case core.ChangeUpdate:
		if len(values) == 0 {
			return errors.New("the change has nothing to update")
		}
		if number, ok := values[core.KeyStudentNumber]; ok && (number != c.StudentNumber || len(values) > 1) {
			return errors.New("a change that links an account must set only the student's own number")
		}
	}
	return nil
}

// attributeFor returns the attribute of a key from core.FieldKey, or nothing.
func attributeFor(key string) string {
	for field, attribute := range attributeOf {
		if core.FieldKey(field) == key {
			return attribute
		}
	}
	return ""
}

func (c Connector) createOU(placement string) error {
	dn, err := c.domain.ouName(placement)
	if err != nil {
		return err
	}
	request := ldap.NewAddRequest(dn, nil)
	request.Attribute("objectClass", []string{"organizationalUnit"})
	err = c.conn.Add(request)
	switch {
	case ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists):
		// The name says OU, so it is one.
		return nil
	case ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject):
		return fmt.Errorf("the OU above it does not exist: %w", err)
	}
	return err
}

// create adds an account that is off, sets its password and turns it on. If an
// earlier attempt was cut off in between, it goes on with that account. The caller
// must know that there was one: a person may have turned the account off.
func (c Connector) create(ctx context.Context, change core.Change) (core.Result, error) {
	f, exists, err := c.linked(ctx, change.StudentNumber)
	if err != nil {
		return core.Result{}, err
	}
	wantEnabled := change.After[core.KeyEnabled] == "true"
	if exists {
		if err := refuseProtected(f); err != nil {
			return core.Result{}, err
		}
		if !f.matches(change, core.KeyEnabled) || f.Enabled && !wantEnabled {
			return core.Result{}, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
		}
		if f.Enabled {
			return core.Result{TargetID: f.TargetID, Version: f.Version}, nil // it is turned on last
		}
	} else if f, err = c.add(ctx, change); err != nil {
		return core.Result{}, err
	}

	if err := c.setPassword(f, change); err != nil {
		return core.Result{}, err
	}
	if wantEnabled {
		if err := c.setEnabled(f, true); err != nil {
			return core.Result{}, err
		}
	}
	return c.result(ctx, f.TargetID)
}

// linked finds the student's account.
func (c Connector) linked(ctx context.Context, studentNumber string) (f found, exists bool, err error) {
	var ids []string
	err = c.search(ctx, "(&"+users+"("+attrStudentNumber+"="+ldap.EscapeFilter(studentNumber)+"))",
		[]string{"objectGUID", attrStudentNumber}, func(e *ldap.Entry) error {
			if e.GetAttributeValue(attrStudentNumber) != studentNumber {
				return nil // AD ignores letter case
			}
			id, err := guidText(e.GetRawAttributeValue("objectGUID"))
			ids = append(ids, id)
			return err
		})
	switch {
	case err != nil || len(ids) == 0:
		return found{}, false, err
	case len(ids) > 1:
		return found{}, false, fmt.Errorf("several accounts have the student number: %w", core.ErrStaleVersion)
	}
	f, err = c.get(ctx, ids[0])
	return f, true, err
}

// add makes the account. It is off and has no password yet.
func (c Connector) add(ctx context.Context, change core.Change) (found, error) {
	ou, err := c.domain.ouName(change.After[core.KeyPlacement])
	if err != nil {
		return found{}, err
	}
	username, email := change.After[core.KeyUsername], change.After[core.KeyEmail]
	if err := c.free(ctx, "username", attrUsername, username); err != nil {
		return found{}, err
	}
	signIn := email
	if email == "" {
		signIn = username + "@" + c.domain.name
	}
	if err := c.freeAddress(ctx, signIn, ""); err != nil {
		return found{}, err
	}

	dn := "CN=" + escape(username) + "," + ou
	request := ldap.NewAddRequest(dn, nil)
	request.Attribute("objectClass", []string{"user"})
	request.Attribute(attrUsername, []string{username})
	request.Attribute(attrSignIn, []string{signIn})
	request.Attribute(attrStudentNumber, []string{change.StudentNumber})
	request.Attribute(attrControl, []string{strconv.Itoa(normalAccount | uacDisabled)})
	if email != "" {
		request.Attribute(attrEmail, []string{email})
	}
	for _, key := range slices.Sorted(maps.Keys(change.After)) {
		if attribute := attributeFor(key); attribute != "" && change.After[key] != "" {
			request.Attribute(attribute, []string{change.After[key]})
		}
	}
	switch err := c.conn.Add(request); {
	case ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists):
		return found{}, fmt.Errorf("the username is taken in the domain or the OU: %w", core.ErrStaleVersion)
	case ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject):
		return found{}, fmt.Errorf("the OU does not exist: %w", err)
	case err != nil:
		return found{}, err
	}
	added, err := base(c.conn, dn, "objectGUID")
	if err != nil {
		return found{}, err
	}
	id, err := guidText(added.GetRawAttributeValue("objectGUID"))
	if err != nil {
		return found{}, err
	}
	return c.get(ctx, id)
}

// free fails if any object of the domain has the value.
func (c Connector) free(ctx context.Context, what, attribute, value string) error {
	return c.search(ctx, "("+attribute+"="+ldap.EscapeFilter(value)+")", []string{"objectGUID"}, func(*ldap.Entry) error {
		return fmt.Errorf("the %s is taken: %w", what, core.ErrStaleVersion)
	})
}

// freeAddress fails if another object than the given one uses an address to sign in
// or for email.
func (c Connector) freeAddress(ctx context.Context, address, except string) error {
	value := ldap.EscapeFilter(address)
	filter := "(|(" + attrSignIn + "=" + value + ")(" + attrEmail + "=" + value + ")(proxyAddresses=smtp:" + value + "))"
	return c.search(ctx, filter, []string{"objectGUID"}, func(e *ldap.Entry) error {
		if id, err := guidText(e.GetRawAttributeValue("objectGUID")); err != nil || id == except {
			return err
		}
		return fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
	})
}

// edit changes an account that exists.
func (c Connector) edit(ctx context.Context, change core.Change) (core.Result, error) {
	f, err := c.get(ctx, change.TargetID)
	if err != nil {
		return core.Result{}, err
	}
	if err := refuseProtected(f); err != nil {
		return core.Result{}, err
	}
	switch f.StudentNumber {
	case change.StudentNumber:
	case "":
		if _, links := change.After[core.KeyStudentNumber]; links {
			break
		}
		return core.Result{}, fmt.Errorf("the account is not linked to a student: %w", core.ErrRefused)
	default:
		return core.Result{}, fmt.Errorf("the account is linked to another student: %w", core.ErrRefused)
	}

	stale := change.BaseVersion != f.Version
	done := f.matches(change, "")
	if change.Kind == core.ChangeSetPassword {
		// Only a sign-in shows whether an earlier attempt set it. A wrong password
		// counts toward a lockout, so don't try without a reason.
		if done = false; stale && f.mustChange() == mustChange(change) {
			if done, err = c.hasPassword(ctx, f, change.Password); err != nil {
				return core.Result{}, err
			}
		}
	}
	if done {
		return core.Result{TargetID: f.TargetID, Version: f.Version}, nil
	}
	if stale {
		return core.Result{}, core.ErrStaleVersion
	}
	if f.StudentNumber == "" {
		if _, exists, err := c.linked(ctx, change.StudentNumber); err != nil {
			return core.Result{}, err
		} else if exists {
			return core.Result{}, fmt.Errorf("the student already has another account: %w", core.ErrRefused)
		}
	}
	if err := c.write(ctx, f, change); err != nil {
		return core.Result{}, err
	}
	return c.result(ctx, f.TargetID)
}

func (c Connector) write(ctx context.Context, f found, change core.Change) error {
	switch change.Kind {
	case core.ChangeUpdate:
		return c.update(ctx, f, change.After)
	case core.ChangeMove:
		return c.move(f, change.After[core.KeyPlacement])
	case core.ChangeDisable, core.ChangeEnable:
		return c.setEnabled(f, change.Kind == core.ChangeEnable)
	case core.ChangeSetPassword:
		return c.setPassword(f, change)
	case core.ChangeAddGroup:
		return c.addGroup(ctx, f, change.After[core.KeyGroup])
	case core.ChangeRemoveGroup:
		return c.removeGroup(ctx, f, change.Before[core.KeyGroup])
	}
	return errors.New("unknown kind of change")
}

// result reads the account again, for the version that the next change needs.
func (c Connector) result(ctx context.Context, id string) (core.Result, error) {
	f, err := c.get(ctx, id)
	if err != nil {
		return core.Result{}, fmt.Errorf("read the account after the change: %w", err)
	}
	return core.Result{TargetID: f.TargetID, Version: f.Version}, nil
}

func refuseProtected(f found) error {
	if f.Privileged {
		return fmt.Errorf("the account is in a protected group, was in one before (adminCount), or is in a group that can't be read: %w", core.ErrRefused)
	}
	return nil
}

// matches reports whether the account already looks as the change wants it,
// without looking at one of the values.
func (f found) matches(c core.Change, except string) bool {
	switch c.Kind {
	case core.ChangeAddGroup:
		return f.inGroup(c.After[core.KeyGroup])
	case core.ChangeRemoveGroup:
		return !f.inGroup(c.Before[core.KeyGroup])
	}
	for key, want := range c.After {
		var same bool
		switch key {
		case except, core.KeyMustChangePassword: // it goes with the password
			same = true
		case core.KeyStudentNumber:
			same = f.StudentNumber == want
		case core.KeyUsername:
			same = f.Username == want
		case core.KeyEmail:
			same = f.Email == want
		case core.KeyEnabled:
			same = strconv.FormatBool(f.Enabled) == want
		case core.KeyPlacement:
			same = core.FoldCase(f.Placement) == core.FoldCase(want)
		default:
			for field := range attributeOf {
				same = same || core.FieldKey(field) == key && f.Fields[field] == want
			}
		}
		if !same {
			return false
		}
	}
	return true
}

func (f found) inGroup(name string) bool {
	return slices.ContainsFunc(f.Groups, func(g string) bool { return core.FoldCase(g) == core.FoldCase(name) })
}

func (c Connector) update(ctx context.Context, f found, after map[string]string) error {
	request := modify(f)
	set := func(attribute, value string) {
		if value == "" {
			request.Replace(attribute, nil) // clears it
			return
		}
		request.Replace(attribute, []string{value})
	}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		value := after[key]
		if key == core.KeyStudentNumber {
			set(attrStudentNumber, value)
			continue
		}
		if key != core.KeyEmail {
			set(attributeFor(key), value)
			continue
		}
		set(attrEmail, value)
		if value != "" {
			if err := c.freeAddress(ctx, value, f.TargetID); err != nil {
				return err
			}
			set(attrSignIn, value) // students sign in with their email
		}
	}
	return c.conn.Modify(request)
}

func (c Connector) move(f found, placement string) error {
	ou, err := c.domain.ouName(placement)
	if err != nil {
		return err
	}
	rdns, ok := c.domain.inside(f.dn)
	if !ok || len(rdns) == 0 {
		return errors.New("the account's name in the directory can't be read")
	}
	err = c.conn.ModifyDN(ldap.NewModifyDNRequest(byID(f), spell(rdns[:1]), true, ou))
	switch {
	case ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists):
		return fmt.Errorf("the OU already has an object with the account's name: %w", err)
	case ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject):
		return fmt.Errorf("the OU does not exist: %w", err)
	}
	return err
}

// setEnabled changes one bit of userAccountControl and keeps the others.
func (c Connector) setEnabled(f found, on bool) error {
	control := f.control | uacDisabled
	if on {
		control = f.control &^ uacDisabled
	}
	request := modify(f)
	// AD writes it as a signed number of 32 bits.
	request.Replace(attrControl, []string{strconv.Itoa(int(int32(control)))}) //nolint:gosec // see above
	return c.conn.Modify(request)
}

func mustChange(c core.Change) bool { return c.After[core.KeyMustChangePassword] == "true" }

// mustChange reports whether the student has to choose a new password at the next
// sign-in.
func (f found) mustChange() bool { return f.passwordSet == "0" }

// setPassword resets a password. AD wants it in quotes, as UTF-16.
func (c Connector) setPassword(f found, change core.Change) error {
	var encoded []byte
	for _, unit := range utf16.Encode([]rune(`"` + change.Password.Reveal() + `"`)) {
		encoded = binary.LittleEndian.AppendUint16(encoded, unit)
	}
	request := modify(f)
	request.Replace("unicodePwd", []string{string(encoded)})
	// AD takes only these two: the student must change it, or it was set just now.
	set := "-1"
	if mustChange(change) {
		set = "0"
	}
	request.Replace(attrPasswordSet, []string{set})
	err := c.conn.Modify(request)
	if ldap.IsErrorAnyOf(err, ldap.LDAPResultConstraintViolation, ldap.LDAPResultUnwillingToPerform) {
		return fmt.Errorf("the domain does not accept the password, for example because it is too short or too simple: %w", err)
	}
	return err
}

// hasPassword tries to sign in as the student, once. For a while after a change, AD
// accepts the password before it too. Then the attempt was made, and someone else
// has changed the password since.
func (c Connector) hasPassword(ctx context.Context, f found, password core.Secret) (bool, error) {
	student, err := c.dial(ctx, c.at.host)
	if err != nil {
		return false, err
	}
	defer func() { _ = student.Close() }() // nothing was written there
	err = student.Bind(f.dn, password.Reveal())
	if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
		return rightPassword(err), nil
	}
	return err == nil, err
}

// rightPassword reports whether AD refused a sign-in for another reason than the
// password. It gives these reasons only if the password is right.
func rightPassword(err error) bool {
	return slices.ContainsFunc([]string{
		"data 530,", // not at this time of day
		"data 531,", // not from this computer
		"data 532,", // the password is too old
		"data 533,", // the account is disabled
		"data 701,", // the account has expired
		"data 773,", // the password must be changed
	}, func(code string) bool { return strings.Contains(err.Error(), code) })
}

func (c Connector) addGroup(ctx context.Context, f found, name string) error {
	g, err := c.findGroup(ctx, name)
	if err != nil {
		return err
	}
	if g.protected {
		return fmt.Errorf("the group gives admin rights: %w", core.ErrRefused)
	}
	request := ldap.NewModifyRequest(g.dn, nil)
	request.Add("member", []string{f.dn})
	err = c.conn.Modify(request)
	if ldap.IsErrorAnyOf(err, ldap.LDAPResultEntryAlreadyExists, ldap.LDAPResultAttributeOrValueExists) {
		return nil
	}
	return err
}

func (c Connector) removeGroup(ctx context.Context, f found, name string) error {
	g, err := c.findGroup(ctx, name)
	if err != nil {
		return err
	}
	request := ldap.NewModifyRequest(g.dn, nil)
	request.Delete("member", []string{f.dn})
	return c.conn.Modify(request)
}

// findGroup reads a group as it is now, and every group that it is in.
func (c Connector) findGroup(ctx context.Context, name string) (*group, error) {
	var g *group
	err := c.search(ctx, "(&"+groups+"("+attrUsername+"="+ldap.EscapeFilter(name)+"))", groupAttributes, func(e *ldap.Entry) (err error) {
		g, err = c.group(e)
		return err
	})
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, errors.New("the group does not exist")
	}
	set := groupSet{c.fold(g.dn): g}
	for next := g.parents; len(next) > 0; {
		dn := next[0]
		next = next[1:]
		if set[dn] != nil {
			continue
		}
		e, err := base(c.conn, dn, groupAttributes...)
		if err != nil {
			return nil, fmt.Errorf("read a group that the group is in: %w", err)
		}
		if set[dn], err = c.group(e); err != nil {
			return nil, err
		}
		next = append(next, set[dn].parents...)
	}
	set.mark()
	return g, nil
}

// byID names an account by its lasting ID, so that a change can't hit another one
// that got its old name.
func byID(f found) string {
	name, _ := guidName(f.TargetID) // it came from guidText
	return name
}

func modify(f found) *ldap.ModifyRequest { return ldap.NewModifyRequest(byID(f), nil) }
