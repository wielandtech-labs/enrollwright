// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

var _ connector.Checker = Connector{}

// AD works out these attributes for whoever asks. They hold what that account may
// create or change.
const (
	attrMayCreate = "allowedChildClassesEffective"
	attrMayChange = "allowedAttributesEffective"
)

// Check asks AD what the service account may do. Nothing is sent that could change
// something.
func (c Connector) Check(ctx context.Context) ([]connector.Check, error) {
	accounts, err := c.List(ctx)
	if err != nil {
		return nil, err // nothing else would work either
	}
	host, _, _ := strings.Cut(c.Server(), " ")
	checks := []connector.Check{{
		Permission: "Sign in and read users", State: connector.CheckOK,
		Detail: fmt.Sprintf("%d users, read from %s", len(accounts), host),
	}}
	add := func(permission string, ok bool, detail string) {
		check := connector.Check{Permission: permission, State: connector.CheckOK}
		if !ok {
			check.State, check.Detail = connector.CheckMissing, detail
		}
		checks = append(checks, check)
	}
	unconfirmed := func(permission, detail string) {
		checks = append(checks, connector.Check{Permission: permission, State: connector.CheckUnconfirmed, Detail: detail})
	}

	ous, err := c.ListOUs(ctx)
	if err != nil {
		return nil, err
	}
	err = c.call(ctx, func() error {
		for _, ou := range c.options.ManagedOUs {
			if !slices.ContainsFunc(ous, func(p string) bool { return core.FoldCase(p) == core.FoldCase(ou) }) {
				add("The managed OU "+ou, false, "it does not exist, or the service account can't see it")
				continue
			}
			dn, err := c.domain.ouName(ou)
			if err != nil {
				return err
			}
			may, err := c.allowed(dn, attrMayCreate)
			if err != nil {
				return err
			}
			const howTo = "see docs/active-directory-setup.md"
			add("Create users in "+ou, may("user"), howTo)
			add("Create OUs in "+ou, may("organizationalUnit"), howTo)

			i := slices.IndexFunc(accounts, func(a core.Account) bool { return !a.Privileged && isBelow(a.Placement, ou) })
			if i < 0 {
				unconfirmed("Change users in "+ou, "there is no user to look at")
				continue
			}
			f, err := c.get(ctx, accounts[i].TargetID) // fails if tokenGroups can't be read
			if err != nil {
				return err
			}
			if may, err = c.allowed(byID(f), attrMayChange); err != nil {
				return err
			}
			var missing []string
			for _, attribute := range changedAttributes() {
				if !may(attribute) {
					missing = append(missing, attribute)
				}
			}
			add("Change users in "+ou, len(missing) == 0, "no right to write "+strings.Join(missing, ", "))
		}

		open := 0
		if err := c.search(ctx, groups, []string{attrMayChange}, func(e *ldap.Entry) error {
			may, err := c.names(e, attrMayChange)
			if err == nil && may("member") {
				open++
			}
			return err
		}); err != nil {
			return err
		}
		if open > 0 {
			checks = append(checks, connector.Check{
				Permission: "Change the members of groups", State: connector.CheckOK, Detail: fmt.Sprintf("%d of %d groups", open, len(c.groups)),
			})
		} else {
			unconfirmed("Change the members of groups", "the service account can change none. It needs this only if the settings have groups")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	unconfirmed("Move users and reset their passwords", "AD doesn't say whether the rights to delete a user and to reset a password are there")
	return checks, nil
}

// allowed asks for one of the attributes above, and returns whether a name is in it.
func (c Connector) allowed(dn, attribute string) (func(string) bool, error) {
	e, err := base(c.conn, dn, attribute)
	if err != nil {
		return nil, err
	}
	return c.names(e, attribute)
}

func (c Connector) names(e *ldap.Entry, attribute string) (func(string) bool, error) {
	names, err := c.allValues(e, attribute)
	if err != nil {
		return nil, err
	}
	return func(name string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
	}, nil
}

// changedAttributes lists what an update, enable or disable can write.
func changedAttributes() []string {
	list := []string{attrEmail, attrSignIn, attrControl, attrPasswordSet}
	for _, attribute := range attributeOf {
		list = append(list, attribute)
	}
	slices.Sort(list)
	return list
}

// isBelow reports whether a placement is the OU or inside it.
func isBelow(placement, ou string) bool {
	inner, err := ldap.ParseDN(placement)
	if err != nil {
		return false
	}
	outer, err := ldap.ParseDN(ou)
	return err == nil && (outer.EqualFold(inner) || outer.AncestorOfFold(inner))
}
