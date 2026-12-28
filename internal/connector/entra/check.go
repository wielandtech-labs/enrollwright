// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const (
	graphAppID = "00000003-0000-0000-c000-000000000000" // Microsoft Graph itself, in every tenant

	// The role IDs are the same in every tenant:
	// https://learn.microsoft.com/en-us/entra/identity/role-based-access-control/permissions-reference
	userAdministrator   = "fe930be7-5e62-47db-91af-98c3a49a38b1"
	globalAdministrator = "62e90394-69f5-4237-9190-012177145e10"
)

// canRead lists the permissions that are enough to read each thing. The first is
// the one to ask for.
var canRead = []struct {
	what        string
	permissions []string
}{
	{"read accounts, groups, roles and the administrative unit", []string{"Directory.Read.All", "Directory.ReadWrite.All"}},
	{"notice admins whose role is only switched on when they need it", []string{"RoleEligibilitySchedule.Read.Directory",
		"RoleEligibilitySchedule.ReadWrite.Directory", "RoleManagement.Read.Directory", "RoleManagement.Read.All", "RoleManagement.ReadWrite.Directory"}},
}

// canCreate lists what only new accounts need.
var canCreate = [][]string{
	{"User.Create", "User.ReadWrite.All", "Directory.ReadWrite.All"},
	{"AdministrativeUnit.ReadWrite.All", "Directory.ReadWrite.All"},
}

// tooMuch lists permissions to change accounts or groups in the whole tenant.
var tooMuch = []string{
	"Directory.ReadWrite.All", "Group.ReadWrite.All", "GroupMember.ReadWrite.All", "RoleManagement.ReadWrite.Directory",
	"User.EnableDisableAccount.All", "User.ReadUpdate.All", "User.ReadWrite.All", "User-PasswordProfile.ReadWrite.All",
	"Application.ReadWrite.All", "AppRoleAssignment.ReadWrite.All",
}

// CheckAccess signs in and looks at what the app may do. It changes nothing.
// Problems must be fixed before a run, and notes are for a person to consider.
func (r *Reader) CheckAccess(ctx context.Context) (notes, problems []string, err error) {
	if _, err := r.client.auth.get(ctx, ""); err != nil {
		return nil, nil, err
	}
	notes = append(notes, "The sign-in works. The certificate is valid until "+r.client.auth.expires.UTC().Format("January 2, 2006")+".")

	var app struct{ ID string }
	err = r.client.read(ctx, "/servicePrincipals(appId='"+r.options.ClientID+"')?$select=id", &app)
	if hasStatus(err, http.StatusForbidden) {
		return notes, []string{"The app may not read the directory. Give it the application permission Directory.Read.All, and grant admin consent."}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the app: %w", err)
	}
	granted, err := r.permissions(ctx, app.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the app's permissions: %w", err)
	}
	has := func(any []string) bool {
		return slices.ContainsFunc(any, func(name string) bool { return granted[name] })
	}
	for _, need := range canRead {
		if !has(need.permissions) {
			problems = append(problems, fmt.Sprintf("The application permission %s is missing. It is needed to %s.", need.permissions[0], need.what))
		}
	}
	var missing []string
	for _, permissions := range canCreate {
		if !has(permissions) {
			missing = append(missing, permissions[0])
		}
	}
	if len(missing) > 0 {
		notes = append(notes, "The app can't create accounts. That needs "+strings.Join(missing, " and ")+". Everything else works without.")
	}
	var wide []string
	for _, name := range tooMuch {
		if granted[name] {
			wide = append(wide, name)
		}
	}
	if len(wide) > 0 {
		notes = append(notes, "The app can change accounts or groups in the whole tenant, staff included, because it has "+
			strings.Join(wide, ", ")+". Enrollwright doesn't need that, so remove it.")
	}

	roles, err := readAll[assignment](ctx, r.client, assignments+"?"+equals("principalId", app.ID))
	switch {
	case hasStatus(err, http.StatusForbidden): // reported above
	case err != nil:
		return nil, nil, fmt.Errorf("read the app's roles: %w", err)
	default:
		note, problem := r.checkRole(roles)
		notes, problems = appendText(notes, note), appendText(problems, problem)
	}

	found, err := r.checkUnit(ctx)
	if err != nil {
		return nil, nil, err
	}
	problems = append(problems, found...)
	if len(found) > 0 {
		return notes, problems, nil
	}
	groups, err := r.CheckGroups(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		problems = append(problems, fmt.Sprintf("The placement group %q can't be used: %s.", name, groups[name]))
	}
	c, err := r.groups(ctx)
	if err != nil {
		return nil, nil, err
	}
	notes = append(notes, fmt.Sprintf("The administrative unit has %d accounts, and %d groups that Enrollwright can use.", len(c.unitUsers), len(c.usable)))
	return notes, problems, nil
}

func appendText(list []string, text string) []string {
	if text == "" {
		return list
	}
	return append(list, text)
}

// permissions returns the names of the app's Graph permissions.
func (r *Reader) permissions(ctx context.Context, appObjectID string) (map[string]bool, error) {
	var graph struct {
		ID       string
		AppRoles []struct{ ID, Value string }
	}
	if err := r.client.read(ctx, "/servicePrincipals(appId='"+graphAppID+"')?$select=id,appRoles", &graph); err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, role := range graph.AppRoles {
		names[role.ID] = role.Value
	}
	if !guid.MatchString(appObjectID) {
		return nil, errors.New("the answer from Microsoft Graph has no ID for the app")
	}
	grants, err := readAll[struct{ AppRoleID, ResourceID string }](ctx, r.client, "/servicePrincipals/"+appObjectID+"/appRoleAssignments")
	if err != nil {
		return nil, err
	}
	granted := map[string]bool{}
	for _, g := range grants {
		if name := names[g.AppRoleID]; g.ResourceID == graph.ID && name != "" {
			granted[name] = true
		}
	}
	return granted, nil
}

// checkRole looks for the role that password resets and all other changes need.
func (r *Reader) checkRole(roles []assignment) (note, problem string) {
	inUnit, everywhere := false, false
	for _, a := range roles {
		switch {
		case a.RoleID == globalAdministrator:
			everywhere = true
		case a.RoleID != userAdministrator:
		case strings.EqualFold(a.Scope, "/administrativeUnits/"+r.options.Unit):
			inUnit = true
		case a.Scope == "/":
			everywhere = true
		}
	}
	const wide = "The app has an admin role in the whole tenant, staff included. Give it User Administrator on the administrative unit only."
	switch {
	case everywhere:
		return wide, ""
	case inUnit:
		return "The app has the User Administrator role on the administrative unit.", ""
	}
	return "", "The app does not have the User Administrator role on the administrative unit. " +
		"It is needed to change accounts and groups, and to reset passwords. Assign it to the app itself, not through a group."
}

func (r *Reader) checkUnit(ctx context.Context) (problems []string, err error) {
	var unit struct{ MembershipType, Visibility string }
	err = r.client.read(ctx, "/directory/administrativeUnits/"+r.options.Unit, &unit)
	switch {
	case hasStatus(err, http.StatusNotFound):
		return []string{"The administrative unit in entra.administrative_unit does not exist."}, nil
	case hasStatus(err, http.StatusForbidden):
		return []string{"The app may not read the administrative unit."}, nil
	case err != nil:
		return nil, fmt.Errorf("read the administrative unit: %w", err)
	}
	if strings.EqualFold(unit.MembershipType, "dynamic") {
		problems = append(problems, "The administrative unit has dynamic membership, so new accounts can't be added to it. Use one with assigned membership.")
	}
	if unit.Visibility == "HiddenMembership" {
		problems = append(problems, "The administrative unit hides its members, so the app can't list them. Use one that doesn't.")
	}
	return problems, nil
}
