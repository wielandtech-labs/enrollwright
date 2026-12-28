// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	admin "google.golang.org/api/admin/directory/v1"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// settleTime is how long Google may go on showing an account as it was before
// Enrollwright's own change.
const settleTime = 20 * time.Second

type made struct {
	version string
	at      time.Time
}

// Apply carries out one change. If the account already matches it, nothing is
// sent, so a retry is safe even when the first attempt succeeded and its answer was
// lost. A password can't be read back, so that one is set again.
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
	if err := checkChange(c); err != nil {
		return core.Result{}, err
	}
	if c.Kind == core.ChangeCreateOU {
		return core.Result{}, d.createOU(ctx, c.After[core.KeyPlacement])
	}
	var acct core.Account
	var err error
	if c.Kind == core.ChangeCreate {
		acct, err = d.create(ctx, c)
	} else {
		acct, err = d.change(ctx, c)
	}
	if err != nil {
		return core.Result{}, err
	}
	d.made[acct.TargetID] = made{acct.Version, time.Now()}
	return core.Result{TargetID: acct.TargetID, Version: acct.Version}, nil
}

// values says which values a kind of change must have, and which it may have.
var values = map[core.ChangeKind]struct {
	required, allowed []string
	fields            bool
}{
	core.ChangeCreate: {
		required: []string{core.KeyStudentNumber, core.KeyUsername, core.KeyEmail, core.KeyEnabled, core.KeyPlacement},
		allowed:  []string{core.KeyMustChangePassword}, fields: true,
	},
	core.ChangeUpdate:      {allowed: []string{core.KeyStudentNumber, core.KeyEmail}, fields: true},
	core.ChangeMove:        {required: []string{core.KeyPlacement}},
	core.ChangeDisable:     {required: []string{core.KeyEnabled}},
	core.ChangeEnable:      {required: []string{core.KeyEnabled}},
	core.ChangeSetPassword: {allowed: []string{core.KeyMustChangePassword}},
	core.ChangeAddGroup:    {required: []string{core.KeyGroup}},
	core.ChangeRemoveGroup: {required: []string{core.KeyGroup}},
	core.ChangeCreateOU:    {required: []string{core.KeyPlacement}},
}

// checkChange refuses a change that asks for something its kind doesn't do.
// Ignoring the extra part would report a success that didn't happen.
func checkChange(c core.Change) error {
	rule, ok := values[c.Kind]
	if !ok {
		return errors.New("the Google connector does not support this change")
	}
	if c.StudentNumber == "" && c.Kind != core.ChangeCreateOU {
		return errors.New("the change has no student number")
	}
	if needs := c.Kind == core.ChangeCreate || c.Kind == core.ChangeSetPassword; needs == c.Password.IsZero() {
		if needs {
			return errors.New("the change has no password")
		}
		return errors.New("this change can't set a password")
	}
	given := c.After
	if c.Kind == core.ChangeRemoveGroup {
		if len(c.After) > 0 {
			return errors.New("remove_group names its group in the before values")
		}
		given = c.Before
	}
	for _, key := range rule.required {
		if given[key] == "" {
			return fmt.Errorf("the change has no %s", key)
		}
	}
	for key := range given {
		if !slices.Contains(rule.required, key) && !slices.Contains(rule.allowed, key) && (!rule.fields || !isField(key)) {
			return fmt.Errorf("this change can't set %q", key)
		}
	}
	if n, ok := given[core.KeyStudentNumber]; ok && n != c.StudentNumber {
		return errors.New("the change names two student numbers")
	}
	if email, ok := given[core.KeyEmail]; ok && email == "" {
		return errors.New("a Google account can't be without an email address")
	}
	if v, ok := given[core.KeyMustChangePassword]; ok && v != "true" {
		return fmt.Errorf("%s can only be true", core.KeyMustChangePassword)
	}
	enabled := given[core.KeyEnabled]
	switch c.Kind {
	case core.ChangeCreate:
		if enabled != "true" && enabled != "false" {
			return errors.New("enabled must be true or false")
		}
	case core.ChangeUpdate:
		if len(given) == 0 {
			return errors.New("the change has nothing to update")
		}
	case core.ChangeDisable, core.ChangeEnable:
		if enabled != strconv.FormatBool(c.Kind == core.ChangeEnable) {
			return errors.New("the enabled value contradicts the kind of change")
		}
	}
	return nil
}

func isField(key string) bool {
	for _, name := range []string{core.FieldFirstName, core.FieldLastName, core.FieldDisplayName} {
		if key == core.FieldKey(name) {
			return true
		}
	}
	for name := range organizationKeys {
		if key == core.FieldKey(name) {
			return true
		}
	}
	return false
}

func refuseProtected(acct core.Account) error {
	if acct.Privileged {
		return fmt.Errorf("the account has an admin role: %w", core.ErrRefused)
	}
	if acct.ReadOnly {
		return fmt.Errorf("the account is a guest or has two student numbers: %w", core.ErrRefused)
	}
	return nil
}

// change edits an account that exists.
func (d *Directory) change(ctx context.Context, c core.Change) (core.Account, error) {
	last, changed := d.made[c.TargetID]
	settling := changed && last.version == c.BaseVersion && time.Since(last.at) < settleTime
	u, acct, err := d.find(ctx, c.TargetID)
	if settling && errors.Is(err, core.ErrNotFound) {
		return acct, &core.RetryableError{Err: errors.New("the new account does not show in Google yet")}
	}
	if err != nil {
		return acct, err
	}
	if err := refuseProtected(acct); err != nil {
		return acct, err
	}
	_, linking := c.After[core.KeyStudentNumber]
	switch {
	case acct.StudentNumber == "" && !linking:
		return acct, fmt.Errorf("the account is not linked to a student: %w", core.ErrRefused)
	case acct.StudentNumber != "" && acct.StudentNumber != c.StudentNumber:
		return acct, fmt.Errorf("the account is linked to another student: %w", core.ErrRefused)
	case u.Archived && c.Kind == core.ChangeEnable:
		return acct, fmt.Errorf("the account is archived, and only a person may change that: %w", core.ErrRefused)
	}
	if c.Kind != core.ChangeSetPassword && matches(acct, c) {
		return acct, nil
	}
	if c.BaseVersion != acct.Version {
		if settling {
			return acct, &core.RetryableError{Err: errors.New("the last change to the account does not show in Google yet")}
		}
		return acct, core.ErrStaleVersion
	}

	switch c.Kind {
	case core.ChangeAddGroup:
		err = d.addMember(ctx, c.After[core.KeyGroup], acct)
		acct.Groups = append(acct.Groups, c.After[core.KeyGroup])
	case core.ChangeRemoveGroup:
		err = d.removeMember(ctx, c.Before[core.KeyGroup], acct)
		acct.Groups = slices.DeleteFunc(acct.Groups, func(g string) bool { return strings.EqualFold(g, c.Before[core.KeyGroup]) })
	default:
		var body *admin.User
		if body, err = edit(u, &acct, c); err != nil {
			return acct, err
		}
		_, err = call(ctx, d.Reader, func() (*admin.User, error) {
			return d.service.Users.Update(acct.TargetID, body).Fields("id").Context(ctx).Do()
		})
		err = d.placementError(accountError(err), c)
		if hasCode(err, http.StatusConflict) {
			err = fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
		}
	}
	acct.Version = version(acct)
	return acct, err
}

// matches reports whether the account already looks as the change wants it.
func matches(acct core.Account, c core.Change) bool {
	inGroup := func(group string) bool {
		return slices.ContainsFunc(acct.Groups, func(g string) bool { return strings.EqualFold(g, group) })
	}
	switch c.Kind {
	case core.ChangeAddGroup:
		return inGroup(c.After[core.KeyGroup])
	case core.ChangeRemoveGroup:
		return !inGroup(c.Before[core.KeyGroup])
	}
	for key, want := range c.After {
		same := false
		switch key {
		case core.KeyStudentNumber:
			same = acct.StudentNumber == want
		case core.KeyUsername:
			same = acct.Username == want
		case core.KeyEmail:
			same = strings.EqualFold(acct.Email, want)
		case core.KeyEnabled:
			same = strconv.FormatBool(acct.Enabled) == want
		case core.KeyPlacement:
			same = strings.EqualFold(acct.Placement, want)
		case core.KeyMustChangePassword:
			same = true // the student may have chosen a new password since
		default:
			same = acct.Fields[strings.TrimPrefix(key, core.FieldKey(""))] == want
		}
		if !same {
			return false
		}
	}
	return true
}

// edit returns what to send, with only what the change sets, and changes acct to
// match. Google replaces a list or a name as a whole, so those start from what is
// there. U is the account as it is now, or an empty one for a create.
func edit(u *admin.User, acct *core.Account, c core.Change) (*admin.User, error) {
	body := &admin.User{}
	if !c.Password.IsZero() {
		body.Password = c.Password.Reveal()
		body.ChangePasswordAtNextLogin = c.After[core.KeyMustChangePassword] == "true"
		// Otherwise a flag that was set earlier would stay.
		body.ForceSendFields = append(body.ForceSendFields, "ChangePasswordAtNextLogin")
	}
	if enabled, ok := c.After[core.KeyEnabled]; ok {
		acct.Enabled = enabled == "true"
		body.Suspended = !acct.Enabled
		body.ForceSendFields = append(body.ForceSendFields, "Suspended")
	}
	if placement, ok := c.After[core.KeyPlacement]; ok {
		acct.Placement, body.OrgUnitPath = placement, placement
	}

	ids, err := entries(u.ExternalIds)
	if err != nil {
		return nil, err
	}
	if number, ok := c.After[core.KeyStudentNumber]; ok {
		acct.StudentNumber = number
		ids = withExternalID(ids, typeStudentNumber, number)
		body.ExternalIds = ids
	}
	if email, ok := c.After[core.KeyEmail]; ok {
		if username := c.After[core.KeyUsername]; username != "" {
			acct.Username = username
		}
		// Without it, the username would seem to change with the address.
		ids = withExternalID(ids, typeUsername, acct.Username)
		acct.Email, body.PrimaryEmail, body.ExternalIds = email, email, ids
	}

	fields := map[string]string{}
	for key, value := range c.After {
		if name, ok := strings.CutPrefix(key, core.FieldKey("")); ok {
			fields[name] = value
		}
	}
	name := admin.UserName{}
	if u.Name != nil {
		name.GivenName, name.FamilyName, name.DisplayName = u.Name.GivenName, u.Name.FamilyName, u.Name.DisplayName
	}
	setName := func(field string, to *string) {
		if value, ok := fields[field]; ok {
			*to = value
			body.Name = &name
			delete(fields, field)
		}
	}
	setName(core.FieldFirstName, &name.GivenName)
	setName(core.FieldLastName, &name.FamilyName)
	setName(core.FieldDisplayName, &name.DisplayName)
	if body.Name != nil {
		display := name.DisplayName
		if display == "" {
			display = strings.TrimSpace(name.GivenName + " " + name.FamilyName)
		}
		acct.Fields[core.FieldFirstName], acct.Fields[core.FieldLastName] = name.GivenName, name.FamilyName
		acct.Fields[core.FieldDisplayName] = display
	}

	if len(fields) > 0 { // the rest are about the organization
		organizations, err := entries(u.Organizations)
		if err != nil {
			return nil, err
		}
		i := primary(organizations)
		if i < 0 {
			organizations, i = []entry{{"primary": true}}, 0
		}
		organizations[i] = maps.Clone(organizations[i])
		for field, value := range fields {
			acct.Fields[field] = value
			if organizations[i][organizationKeys[field]] = value; value == "" {
				delete(organizations[i], organizationKeys[field])
			}
		}
		body.Organizations = organizations
	}
	return body, nil
}

func (d *Directory) addMember(ctx context.Context, group string, acct core.Account) error {
	address, err := d.groupAddress(group)
	if err != nil {
		return err
	}
	_, err = call(ctx, d.Reader, func() (*admin.Member, error) {
		return d.service.Members.Insert(address, &admin.Member{Email: acct.Email, Role: "MEMBER"}).Context(ctx).Do()
	})
	if hasCode(err, http.StatusConflict) { // already a member
		return nil
	}
	return err
}

func (d *Directory) removeMember(ctx context.Context, group string, acct core.Account) error {
	address, err := d.groupAddress(group)
	if err != nil {
		return err
	}
	_, err = call(ctx, d.Reader, func() (struct{}, error) {
		return struct{}{}, d.service.Members.Delete(address, acct.TargetID).Context(ctx).Do()
	})
	if hasCode(err, http.StatusNotFound) { // no longer a member
		return nil
	}
	return err
}

// create adds an account, or finds the one an earlier attempt added.
func (d *Directory) create(ctx context.Context, c core.Change) (core.Account, error) {
	if acct, found, err := d.earlier(ctx, c); found || err != nil {
		return acct, err
	}
	acct := core.Account{Fields: map[string]string{}}
	body, err := edit(&admin.User{}, &acct, c)
	if err != nil {
		return acct, err
	}
	if err := wait(ctx, d.creates); err != nil {
		return acct, err
	}
	u, err := call(ctx, d.Reader, func() (*admin.User, error) {
		return d.service.Users.Insert(body).Fields("id").Context(ctx).Do()
	})
	if hasCode(err, http.StatusConflict) {
		// Either someone else has the address, or Google didn't show the account
		// of an earlier attempt yet.
		acct, found, err := d.earlier(ctx, c)
		if !found && err == nil {
			err = fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
		}
		return acct, err
	}
	if err != nil {
		return acct, d.placementError(err, c)
	}
	if u.Id == "" {
		return acct, errors.New("the new account came back from Google without an ID")
	}
	acct.TargetID, acct.Version = u.Id, version(acct)
	return acct, nil
}

// earlier looks for the account that the change would create. An error means that
// the student or the address has another one.
func (d *Directory) earlier(ctx context.Context, c core.Change) (acct core.Account, found bool, err error) {
	_, acct, err = d.find(ctx, c.After[core.KeyEmail])
	switch {
	case errors.Is(err, core.ErrNotFound):
	case err != nil:
		return acct, false, err
	case acct.StudentNumber != c.StudentNumber:
		return acct, false, fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
	default:
		if err := refuseProtected(acct); err != nil {
			return acct, false, err
		}
		if !matches(acct, c) {
			return acct, false, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
		}
		return acct, true, nil
	}

	// The student may have an account with another address.
	var others []*admin.User
	query := "externalId='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(c.StudentNumber) + "'"
	err = pages(ctx, d.Reader, func(token string) (string, error) {
		page, err := d.service.Users.List().Customer(d.options.CustomerID).ViewType("admin_view").Projection("full").
			Query(query).MaxResults(usersPerPage).PageToken(token).Fields("nextPageToken", "users("+userFields+")").Context(ctx).Do()
		if err != nil {
			return "", err
		}
		others = append(others, page.Users...)
		return page.NextPageToken, nil
	})
	if err != nil {
		return core.Account{}, false, err
	}
	for _, u := range others {
		// The search also finds other kinds of external ID.
		other, err := account(u, nil)
		if err != nil {
			return core.Account{}, false, err
		}
		if other.StudentNumber == c.StudentNumber {
			return core.Account{}, false, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
		}
	}
	return core.Account{}, false, nil
}

// createOU makes one OU. Its parent must exist.
func (d *Directory) createOU(ctx context.Context, path string) error {
	cut := strings.LastIndex(path, "/")
	if cut < 0 || path[0] != '/' || path[cut+1:] == "" || strings.Contains(path, "//") {
		return errors.New("the path of an OU must be like /Students/North")
	}
	parent, name := path[:cut], path[cut+1:]
	paths, err := d.ListOUs(ctx)
	if err != nil {
		return err
	}
	exists := func(path string) bool {
		return d.newOUs[core.FoldCase(path)] ||
			slices.ContainsFunc(paths, func(p string) bool { return strings.EqualFold(p, path) })
	}
	switch {
	case exists(path):
		return nil
	case parent == "":
		parent = "/"
	case !exists(parent):
		return errors.New("the parent OU does not exist")
	}
	if err := wait(ctx, d.ous); err != nil {
		return err
	}
	_, err = call(ctx, d.Reader, func() (*admin.OrgUnit, error) {
		return d.service.Orgunits.Insert(d.options.CustomerID, &admin.OrgUnit{Name: name, ParentOrgUnitPath: parent}).
			Fields("orgUnitPath").Context(ctx).Do()
	})
	if err = d.settlingOU(err, parent); err != nil {
		return err
	}
	d.newOUs[core.FoldCase(path)] = true
	return nil
}

// placementError is settlingOU for a change that puts an account in an OU.
func (d *Directory) placementError(err error, c core.Change) error {
	return d.settlingOU(err, c.After[core.KeyPlacement])
}

// settlingOU makes an error temporary if it is probably about an OU that this run
// made a moment ago, and that Google doesn't show everywhere yet.
func (d *Directory) settlingOU(err error, path string) error {
	if d.newOUs[core.FoldCase(path)] && hasCode(err, http.StatusBadRequest, http.StatusNotFound) {
		return &core.RetryableError{Err: err}
	}
	return err
}
