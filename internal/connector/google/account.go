// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	admin "google.golang.org/api/admin/directory/v1"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// The custom types of the external IDs that belong to Enrollwright. Changing one
// would unlink every account.
const (
	typeStudentNumber = "enrollwright_student_number"
	typeUsername      = "enrollwright_username"
)

const userFields = "id,primaryEmail,name,isAdmin,isDelegatedAdmin,isGuestUser,suspended,archived," +
	"orgUnitPath,aliases,nonEditableAliases,externalIds,organizations"

// organizationKeys says where the fields of a job go. Google keeps them in a list
// of organizations.
var organizationKeys = map[string]string{
	core.FieldDepartment: "department",
	core.FieldTitle:      "title",
	core.FieldOffice:     "location",
	core.FieldCompany:    "name",
}

// entry is one item of a list that Google's client leaves undecoded. It keeps the
// keys that Enrollwright doesn't know, because a list is always replaced whole.
type entry = map[string]any

var errList = errors.New("unexpected answer from Google: a list in an unknown form")

func entries(list any) ([]entry, error) {
	if list == nil {
		return nil, nil
	}
	items, ok := list.([]any)
	if !ok {
		return nil, errList
	}
	result := make([]entry, len(items))
	for i, item := range items {
		if result[i], ok = item.(entry); !ok {
			return nil, errList
		}
	}
	return result, nil
}

func text(e entry, key string) string {
	s, _ := e[key].(string)
	return s
}

func isExternalID(e entry, customType string) bool {
	return text(e, "type") == "custom" && text(e, "customType") == customType
}

// employeeID returns the value that the admin console calls Employee ID, or nothing
// if there are several.
func employeeID(u *admin.User) (string, error) {
	ids, err := entries(u.ExternalIds)
	if err != nil {
		return "", err
	}
	number := ""
	for _, id := range ids {
		value := strings.TrimSpace(text(id, "value"))
		if text(id, "type") != "organization" || value == "" || value == number {
			continue
		}
		if number != "" {
			return "", nil
		}
		number = value
	}
	return number, nil
}

// withExternalID replaces the entries of one type, and keeps all others.
func withExternalID(ids []entry, customType, value string) []entry {
	ids = slices.DeleteFunc(slices.Clone(ids), func(e entry) bool { return isExternalID(e, customType) })
	return append(ids, entry{"type": "custom", "customType": customType, "value": value})
}

// primary returns the index of the organization to use, or -1.
func primary(organizations []entry) int {
	i := slices.IndexFunc(organizations, func(e entry) bool { return e["primary"] == true })
	if i < 0 && len(organizations) > 0 {
		return 0
	}
	return i
}

func account(u *admin.User, groups []string) (core.Account, error) {
	// Google leaves false values out, so an admin whose flags this sign-in may not
	// see would look like anyone else. The OU is never empty in the full view.
	if u.Id == "" || u.PrimaryEmail == "" || u.OrgUnitPath == "" {
		return core.Account{}, errors.New("only part of an account came back from Google. The service account needs the privilege to read all users")
	}
	ids, err := entries(u.ExternalIds)
	if err != nil {
		return core.Account{}, err
	}
	organizations, err := entries(u.Organizations)
	if err != nil {
		return core.Account{}, err
	}
	a := core.Account{
		TargetID:  u.Id,
		Email:     u.PrimaryEmail,
		Aliases:   slices.Concat(u.Aliases, u.NonEditableAliases),
		Enabled:   !u.Suspended && !u.Archived,
		Placement: u.OrgUnitPath,
		Groups:    slices.Compact(slices.Sorted(slices.Values(groups))),
		Fields:    map[string]string{},

		Privileged: u.IsAdmin || u.IsDelegatedAdmin,
		ReadOnly:   u.IsGuestUser,
	}
	for _, id := range ids {
		value := text(id, "value")
		switch {
		case isExternalID(id, typeStudentNumber):
			if a.StudentNumber != "" && a.StudentNumber != value {
				a.ReadOnly = true // whose it is would be a guess
				continue
			}
			a.StudentNumber = value
		case isExternalID(id, typeUsername):
			a.Username = value
		}
	}
	if a.Username == "" {
		a.Username, _, _ = strings.Cut(u.PrimaryEmail, "@")
	}
	set := func(field, value string) {
		if value != "" {
			a.Fields[field] = value
		}
	}
	if u.Name != nil {
		set(core.FieldFirstName, u.Name.GivenName)
		set(core.FieldLastName, u.Name.FamilyName)
		display := u.Name.DisplayName
		if display == "" {
			display = u.Name.FullName // what Google shows without one
		}
		set(core.FieldDisplayName, display)
	}
	if i := primary(organizations); i >= 0 {
		for field, key := range organizationKeys {
			set(field, text(organizations[i], key))
		}
	}
	a.Version = version(a)
	return a, nil
}

// version is a hash of what Enrollwright looks at. Google's own ETag doesn't cover
// the groups, and nothing that Google documents changes with the password. Aliases
// are left out, because Google adds some by itself after a create.
func version(a core.Account) string {
	fields := map[string]string{}
	for name, value := range a.Fields {
		if value != "" {
			fields[name] = value
		}
	}
	groups := []string{} // so that none and nil are the same
	for _, g := range a.Groups {
		groups = append(groups, core.FoldCase(g))
	}
	slices.Sort(groups)
	b, _ := json.Marshal([]any{ // sorts the keys; these types never fail
		a.StudentNumber, a.Username, core.FoldCase(a.Email), a.Enabled, core.FoldCase(a.Placement),
		groups, fields, a.Privileged, a.ReadOnly,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}
