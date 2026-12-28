// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"strings"

	admin "google.golang.org/api/admin/directory/v1"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
)

var _ connector.Checker = (*Directory)(nil)

// Check reads a little of everything. To test the permissions to write, it sends
// requests that can't succeed, because something they need is left out or doesn't
// exist. Google then answers either that they are wrong or that they are not
// allowed.
func (d *Directory) Check(ctx context.Context) ([]connector.Check, error) {
	var checks []connector.Check
	var signIn error
	add := func(permission string, err error, detail string) connector.CheckState {
		if errors.Is(err, errSignIn) || ctx.Err() != nil {
			signIn = err
		}
		state := connector.CheckOK
		if err != nil {
			state = connector.CheckUnconfirmed
			if hasCode(err, http.StatusForbidden) {
				state = connector.CheckMissing
			}
			detail = err.Error()
		}
		checks = append(checks, connector.Check{Permission: permission, State: state, Detail: detail})
		return state
	}
	// The answer to a request that can't succeed.
	probe := func(permission string, err error, expected ...int) connector.CheckState {
		switch {
		case err == nil:
			err = errors.New("a request that can't succeed was accepted by Google. Report this, and look in the Admin console for a new user or OU")
		case hasCode(err, expected...):
			err = nil
		}
		return add(permission, err, "")
	}
	probeName := "enrollwright-check-" + strings.ToLower(rand.Text())

	_, err := call(ctx, d.Reader, func() (*admin.Users, error) {
		return d.service.Users.List().Customer(d.options.CustomerID).ViewType("admin_view").MaxResults(1).Fields("users(id)").Context(ctx).Do()
	})
	add("Users > Read, for the whole organization", err, "")
	if signIn != nil {
		return nil, signIn // nothing else would work either
	}

	paths, err := d.ListOUs(ctx)
	add("Organizational Units > Read, for the whole organization", err, "")
	var managed []string
	for _, names := range d.options.ManagedOUs {
		path := "/" + strings.Join(names, "/")
		if err != nil || slices.ContainsFunc(paths, func(p string) bool { return strings.EqualFold(p, path) }) {
			managed = append(managed, path)
		} else {
			checks = append(checks, connector.Check{
				Permission: "The managed OU " + path, State: connector.CheckMissing, Detail: "it does not exist in Google",
			})
		}
	}

	groups, err := call(ctx, d.Reader, func() (*admin.Groups, error) {
		return d.service.Groups.List().Customer(d.options.CustomerID).MaxResults(1).Fields("groups(id)").Context(ctx).Do()
	})
	if err == nil && len(groups.Groups) > 0 {
		_, err = call(ctx, d.Reader, func() (*admin.Members, error) {
			return d.service.Members.List(groups.Groups[0].Id).MaxResults(1).Fields("members(id)").Context(ctx).Do()
		})
	}
	add("Groups > Read", err, "")

	for _, path := range managed {
		// Without an address, a name and a password, no account can be made.
		if err := wait(ctx, d.creates); err != nil {
			return nil, err
		}
		_, err := call(ctx, d.Reader, func() (*admin.User, error) {
			return d.service.Users.Insert(&admin.User{OrgUnitPath: path}).Fields("id").Context(ctx).Do()
		})
		create := probe("Users > Create, in "+path, err, http.StatusBadRequest, http.StatusConflict, http.StatusPreconditionFailed)

		_, err = call(ctx, d.Reader, func() (*admin.User, error) {
			return d.service.Users.Update(probeName+"@"+probeName+".invalid", &admin.User{OrgUnitPath: path}).Fields("id").Context(ctx).Do()
		})
		if create == connector.CheckOK && hasCode(err, http.StatusForbidden) {
			// Google may answer so because the user is in no OU of the role.
			checks = append(checks, connector.Check{
				Permission: "Users > Update, in " + path, State: connector.CheckUnconfirmed,
				Detail: "Google's answer doesn't show it. The Admin console grants Update together with Create",
			})
		} else {
			probe("Users > Update, in "+path, err, http.StatusNotFound, http.StatusBadRequest)
		}

		// Without a name, no OU can be made.
		if err := wait(ctx, d.ous); err != nil {
			return nil, err
		}
		_, err = call(ctx, d.Reader, func() (*admin.OrgUnit, error) {
			return d.service.Orgunits.Insert(d.options.CustomerID, &admin.OrgUnit{ParentOrgUnitPath: path}).Fields("orgUnitPath").Context(ctx).Do()
		})
		probe("Organizational Units > Create, in "+path, err, http.StatusBadRequest)
	}

	if d.options.GroupDomain != "" {
		address := probeName + "@" + d.options.GroupDomain
		_, err = call(ctx, d.Reader, func() (*admin.Member, error) {
			return d.service.Members.Insert(address, &admin.Member{Email: address, Role: "MEMBER"}).Fields("id").Context(ctx).Do()
		})
		probe("Groups > Update", err, http.StatusNotFound)
	}
	if signIn != nil {
		return nil, signIn
	}
	return checks, ctx.Err()
}
