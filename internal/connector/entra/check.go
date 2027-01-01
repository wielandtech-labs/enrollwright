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

	"github.com/wielandtech-labs/enrollwright/internal/connector"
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

var _ connector.Checker = (*Reader)(nil)

func ok(permission, detail string) connector.Check {
	return connector.Check{Permission: permission, State: connector.CheckOK, Detail: detail}
}

func missing(permission, detail string) connector.Check {
	return connector.Check{Permission: permission, State: connector.CheckMissing, Detail: detail}
}

func note(permission, detail string) connector.Check {
	return connector.Check{Permission: permission, State: connector.CheckNote, Detail: detail}
}

// Check signs in and reads what the app may do. It sends no request that could
// change something.
func (r *Reader) Check(ctx context.Context) ([]connector.Check, error) {
	if _, err := r.client.auth.get(ctx, ""); err != nil {
		return nil, err
	}
	checks := []connector.Check{ok("Sign-in with the certificate", "it is valid until "+r.client.auth.expires.UTC().Format("January 2, 2006"))}

	var app struct{ ID string }
	err := r.client.read(ctx, "/servicePrincipals(appId='"+r.options.ClientID+"')?$select=id", &app)
	if hasStatus(err, http.StatusForbidden) {
		return append(checks, missing(canRead[0].permissions[0], "the app may not read the directory. Add this application permission, and grant admin consent")), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the app: %w", err)
	}
	granted, err := r.permissions(ctx, app.ID)
	if err != nil {
		return nil, fmt.Errorf("read the app's permissions: %w", err)
	}
	checks = append(checks, checkPermissions(granted)...)

	roles, err := readAll[assignment](ctx, r.client, assignments+"?"+equals("principalId", app.ID))
	switch {
	case hasStatus(err, http.StatusForbidden): // reported above
	case err != nil:
		return nil, fmt.Errorf("read the app's roles: %w", err)
	default:
		checks = append(checks, r.checkRole(roles))
	}

	unit, err := r.checkUnit(ctx)
	if err != nil {
		return nil, err
	}
	checks = append(checks, unit)
	if unit.State != connector.CheckOK {
		return checks, nil
	}
	groups, err := r.CheckGroups(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		checks = append(checks, missing(fmt.Sprintf("The placement group %q", name), "it can't be used: "+groups[name]))
	}
	c, err := r.groups(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := r.unitUsers(ctx)
	if err != nil {
		return nil, err
	}
	return append(checks, ok("Members of the unit", fmt.Sprintf("%d accounts, and %d groups that Enrollwright can use", len(accounts), len(c.usable)))), nil
}

func checkPermissions(granted map[string]bool) []connector.Check {
	var checks []connector.Check
	has := func(any []string) bool {
		return slices.ContainsFunc(any, func(name string) bool { return granted[name] })
	}
	for _, need := range canRead {
		if has(need.permissions) {
			checks = append(checks, ok(need.permissions[0], ""))
		} else {
			checks = append(checks, missing(need.permissions[0], "needed to "+need.what))
		}
	}
	for _, permissions := range canCreate {
		if has(permissions) {
			checks = append(checks, ok(permissions[0], ""))
		} else {
			checks = append(checks, note(permissions[0], "the app doesn't have it, so it can't create accounts. Everything else works without"))
		}
	}
	for _, name := range tooMuch {
		if granted[name] {
			checks = append(checks, note(name, "remove it. The app can use it in the whole tenant, staff included, and Enrollwright doesn't need it"))
		}
	}
	return checks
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
func (r *Reader) checkRole(roles []assignment) connector.Check {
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
	const role = "The User Administrator role on the administrative unit"
	switch {
	case everywhere:
		return note(role, "the app has an admin role in the whole tenant, staff included. Give it this role on the unit only")
	case inUnit:
		return ok(role, "")
	}
	return missing(role, "needed to change accounts and groups, and to reset passwords. Assign it to the app itself, not through a group")
}

func (r *Reader) checkUnit(ctx context.Context) (connector.Check, error) {
	const name = "The administrative unit"
	var unit struct{ MembershipType, Visibility string }
	err := r.client.read(ctx, "/directory/administrativeUnits/"+r.options.Unit, &unit)
	switch {
	case hasStatus(err, http.StatusNotFound):
		return missing(name, "the one in entra.administrative_unit does not exist"), nil
	case hasStatus(err, http.StatusForbidden):
		return missing(name, "the app may not read it"), nil
	case err != nil:
		return connector.Check{}, fmt.Errorf("read the administrative unit: %w", err)
	case unit.Visibility == "HiddenMembership":
		return missing(name, "it hides its members, so the app can't list them. Use one that doesn't"), nil
	case strings.EqualFold(unit.MembershipType, "dynamic"):
		return missing(name, "it has dynamic membership, so new accounts can't be added to it. Use one with assigned membership"), nil
	}
	return ok(name, ""), nil
}
