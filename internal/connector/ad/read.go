// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Bits of userAccountControl.
const uacDisabled = 0x2

const (
	attrStudentNumber = "employeeID"
	attrUsername      = "sAMAccountName"
	attrSignIn        = "userPrincipalName"
	attrEmail         = "mail"
	attrControl       = "userAccountControl"
	attrPasswordSet   = "pwdLastSet"
	attrMemberOf      = "memberOf"
)

// attributeOf says where AD keeps each field that Enrollwright can own.
var attributeOf = map[string]string{
	core.FieldFirstName:   "givenName",
	core.FieldLastName:    "sn",
	core.FieldDisplayName: "displayName",
	core.FieldDepartment:  "department",
	core.FieldTitle:       "title",
	core.FieldOffice:      "physicalDeliveryOfficeName",
	core.FieldCompany:     "company",
}

var accountAttributes = func() []string {
	list := []string{
		"objectGUID", "objectSid", attrStudentNumber, attrUsername, attrSignIn, attrEmail, "proxyAddresses",
		attrControl, attrPasswordSet, attrMemberOf, "primaryGroupID", "adminCount",
	}
	for _, attribute := range attributeOf {
		list = append(list, attribute)
	}
	slices.Sort(list)
	return list
}()

const (
	users  = "(sAMAccountType=805306368)" // people, without computers and trusts
	groups = "(objectClass=group)"
	ous    = "(objectClass=organizationalUnit)"
)

// found is an account with what Enrollwright needs to change it.
type found struct {
	core.Account
	dn      string
	control uint32
	// passwordSet is when the password was last set, as AD writes it. It is "0" if
	// it never was, or if the student must change it.
	passwordSet string
}

// List returns every user of the domain, in pages.
func (r *Reader) List(ctx context.Context) ([]core.Account, error) {
	var accounts []core.Account
	err := r.call(ctx, func() error {
		if err := r.readGroups(ctx); err != nil {
			return err
		}
		accounts = []core.Account{}
		r.numbers = map[string]string{}
		return r.search(ctx, users, r.accountAttributes(), func(e *ldap.Entry) error {
			f, _, err := r.account(e)
			if err == nil {
				accounts = append(accounts, f.Account)
				if r.options.NumberFrom != "" {
					if number := strings.TrimSpace(e.GetEqualFoldAttributeValue(r.options.NumberFrom)); number != "" {
						r.numbers[f.TargetID] = number
					}
				}
			}
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return accounts, nil
}

func (r *Reader) accountAttributes() []string {
	if r.options.NumberFrom == "" {
		return accountAttributes
	}
	return append(slices.Clone(accountAttributes), r.options.NumberFrom)
}

// OtherNumbers returns the value of Options.NumberFrom for each account of the last
// List that has one, by target ID.
func (r *Reader) OtherNumbers() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.numbers)
}

// Get returns one account.
func (r *Reader) Get(ctx context.Context, targetID string) (core.Account, error) {
	var f found
	err := r.call(ctx, func() (err error) {
		f, err = r.get(ctx, targetID)
		return err
	})
	return f.Account, err
}

// FindStudent returns the accounts that have the student number.
func (r *Reader) FindStudent(ctx context.Context, studentNumber string) ([]core.Account, error) {
	var accounts []core.Account
	err := r.call(ctx, func() error {
		accounts = []core.Account{}
		ids, err := r.withNumber(ctx, studentNumber)
		if err != nil {
			return err
		}
		for _, id := range ids {
			f, err := r.get(ctx, id)
			if errors.Is(err, core.ErrNotFound) || err == nil && f.StudentNumber != studentNumber {
				continue // it changed since the search
			}
			if err != nil {
				return err
			}
			accounts = append(accounts, f.Account)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return accounts, nil
}

// withNumber returns the IDs of the accounts that have the student number.
func (r *Reader) withNumber(ctx context.Context, studentNumber string) ([]string, error) {
	var ids []string
	err := r.search(ctx, "(&"+users+"("+attrStudentNumber+"="+ldap.EscapeFilter(studentNumber)+"))",
		[]string{"objectGUID", attrStudentNumber}, func(e *ldap.Entry) error {
			if e.GetAttributeValue(attrStudentNumber) != studentNumber {
				return nil // AD ignores letter case
			}
			id, err := guidText(e.GetRawAttributeValue("objectGUID"))
			ids = append(ids, id)
			return err
		})
	return ids, err
}

// ListOUs returns the path of every OU of the domain.
func (r *Reader) ListOUs(ctx context.Context) ([]string, error) {
	list := []string{}
	err := r.call(ctx, func() error {
		list = list[:0]
		return r.search(ctx, ous, []string{"objectGUID"}, func(e *ldap.Entry) error {
			rdns, ok := r.domain.inside(e.DN)
			if !ok {
				return errors.New("an OU's name can't be read")
			}
			list = append(list, spell(rdns))
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

// ListGroups returns the sAMAccountName of every group of the domain.
func (r *Reader) ListGroups(ctx context.Context) ([]string, error) {
	names := []string{}
	err := r.call(ctx, func() error {
		if err := r.readGroups(ctx); err != nil {
			return err
		}
		names = names[:0]
		for _, g := range r.groups {
			names = append(names, g.name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// search calls fn for every object in the domain that matches. It always asks for
// pages: without them, AD stops after 1,000 objects.
func (r *Reader) search(ctx context.Context, filter string, attributes []string, fn func(*ldap.Entry) error) error {
	paging := ldap.NewControlPaging(r.page)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err := r.conn.Search(ldap.NewSearchRequest(r.domain.base, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
			0, 0, false, filter, attributes, []ldap.Control{paging}))
		if err != nil {
			return err
		}
		for _, e := range result.Entries {
			if err := fn(e); err != nil {
				return err
			}
		}
		next, ok := ldap.FindControl(result.Controls, ldap.ControlTypePaging).(*ldap.ControlPaging)
		if !ok {
			return errors.New("the server did not answer in pages, so the list may not be complete")
		}
		if len(next.Cookie) == 0 {
			return nil
		}
		paging.SetCookie(next.Cookie)
	}
}

// readGroups reads every group, to tell which are protected and to give those of an
// account by name.
func (r *Reader) readGroups(ctx context.Context) error {
	set := groupSet{}
	err := r.search(ctx, groups, groupAttributes, func(e *ldap.Entry) error {
		g, err := r.group(e)
		if err == nil {
			set[r.fold(e.DN)] = g
		}
		return err
	})
	if err != nil {
		return err
	}
	set.mark()
	r.groups = set
	return nil
}

var groupAttributes = []string{attrUsername, "objectSid", "adminCount", attrMemberOf}

func (r *Reader) group(e *ldap.Entry) (*group, error) {
	sid, err := sidText(e.GetRawAttributeValue("objectSid"))
	if err != nil {
		return nil, fmt.Errorf("a group: %w", err)
	}
	g := &group{name: e.GetAttributeValue(attrUsername), dn: e.DN, sid: sid, admin: isAdmin(e)}
	parents, err := r.allValues(e, attrMemberOf)
	if err != nil {
		return nil, err
	}
	for _, dn := range parents {
		g.parents = append(g.parents, r.fold(dn))
	}
	return g, nil
}

// isAdmin reports whether AD protects the object, or did once.
func isAdmin(e *ldap.Entry) bool {
	count := e.GetAttributeValue("adminCount")
	return count != "" && count != "0"
}

// fold gives equal text for names that mean the same object.
func (r *Reader) fold(dn string) string {
	parsed, err := ldap.ParseDN(dn)
	if err != nil {
		return core.FoldCase(dn)
	}
	return core.FoldCase(spell(parsed.RDNs))
}

// allValues returns every value of an attribute. AD sends at most 1,500 at once,
// under a name such as memberOf;range=0-1499, and wants to be asked for the rest.
func (r *Reader) allValues(e *ldap.Entry, name string) ([]string, error) {
	values := e.GetEqualFoldAttributeValues(name)
	for {
		last, more := "", []string(nil)
		for _, a := range e.Attributes {
			if base, limits, ok := strings.Cut(a.Name, ";range="); ok && strings.EqualFold(base, name) {
				_, last, _ = strings.Cut(limits, "-")
				more = a.Values
			}
		}
		values = append(values, more...)
		if last == "" || last == "*" {
			return values, nil
		}
		n, err := strconv.Atoi(last)
		if err != nil || len(more) == 0 {
			return nil, fmt.Errorf("the server sent a part of %s that can't be read", name)
		}
		if e, err = base(r.conn, e.DN, fmt.Sprintf("%s;range=%d-*", name, n+1)); err != nil {
			return nil, err
		}
	}
}

// get reads one account as it is now.
func (r *Reader) get(ctx context.Context, targetID string) (found, error) {
	name, ok := guidName(targetID)
	if !ok {
		return found{}, core.ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return found{}, err
	}
	// AD works out tokenGroups, which holds every group the account is in, however
	// deep, only for a single object.
	e, err := base(r.conn, name, append([]string{"tokenGroups", "sAMAccountType"}, accountAttributes...)...)
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return found{}, core.ErrNotFound
	}
	if err != nil {
		return found{}, err
	}
	if e.GetAttributeValue("sAMAccountType") != "805306368" {
		return found{}, core.ErrNotFound // not a user
	}
	if r.groups == nil {
		if err := r.readGroups(ctx); err != nil {
			return found{}, err
		}
	}
	f, known, err := r.account(e)
	if err == nil && !known { // the group may be new
		if err := r.readGroups(ctx); err != nil {
			return found{}, err
		}
		f, _, err = r.account(e)
	}
	if err != nil {
		return found{}, err
	}
	tokens := e.GetRawAttributeValues("tokenGroups")
	if len(tokens) == 0 { // everyone is in at least one group
		return found{}, errors.New("the service account may not read tokenGroups, so nothing shows whether the account has an admin role. See docs/active-directory-setup.md")
	}
	for _, raw := range tokens {
		sid, err := sidText(raw)
		if err != nil {
			return found{}, err
		}
		if protectedGroup(sid) {
			f.Privileged = true
		}
	}
	f.Version = f.fingerprint()
	return f, nil
}

// account reads an account. R.groups must be known. If the account is in a group
// that is not in there, such as one that the service account may not see, known is
// false and the account counts as protected.
func (r *Reader) account(e *ldap.Entry) (f found, known bool, err error) {
	id, err := guidText(e.GetRawAttributeValue("objectGUID"))
	if err != nil {
		return found{}, false, err
	}
	sid, err := sidText(e.GetRawAttributeValue("objectSid"))
	if err != nil {
		return found{}, false, fmt.Errorf("account %s: %w", id, err)
	}
	control, err := strconv.ParseInt(e.GetAttributeValue(attrControl), 10, 64)
	if err != nil {
		return found{}, false, fmt.Errorf("account %s: the service account may not read userAccountControl", id)
	}
	rdns, ok := r.domain.inside(e.DN)
	if !ok || len(rdns) == 0 {
		return found{}, false, fmt.Errorf("account %s: its name in the directory can't be read", id)
	}
	f = found{
		Account: core.Account{
			TargetID:      id,
			StudentNumber: e.GetAttributeValue(attrStudentNumber),
			Username:      e.GetAttributeValue(attrUsername),
			Email:         e.GetAttributeValue(attrEmail),
			Enabled:       control&uacDisabled == 0,
			Placement:     spell(rdns[1:]),
			Fields:        map[string]string{},
		},
		dn: e.DN, control: uint32(control), passwordSet: e.GetAttributeValue(attrPasswordSet), //nolint:gosec // 32 bits, which AD may show as a negative number
	}
	for field, attribute := range attributeOf {
		if value := e.GetAttributeValue(attribute); value != "" {
			f.Fields[field] = value
		}
	}
	if name := e.GetAttributeValue(attrSignIn); name != "" && !strings.EqualFold(name, f.Email) {
		f.Aliases = append(f.Aliases, name)
	}
	for _, address := range e.GetAttributeValues("proxyAddresses") {
		if kind, name, ok := strings.Cut(address, ":"); ok && strings.EqualFold(kind, "smtp") && !strings.EqualFold(name, f.Email) {
			f.Aliases = append(f.Aliases, name)
		}
	}

	// The primary group is not among the others.
	prefix, _ := splitSID(sid)
	primary := prefix + "-" + e.GetAttributeValue("primaryGroupID")
	f.Privileged = isAdmin(e) || protectedAccount(sid) || protectedGroup(primary)
	for _, g := range r.groups {
		if g.sid == primary && g.protected {
			f.Privileged = true
		}
	}
	known = true
	memberOf, err := r.allValues(e, attrMemberOf)
	if err != nil {
		return found{}, false, err
	}
	for _, dn := range memberOf {
		if _, ok := r.domain.inside(dn); !ok {
			continue // a group of another domain; get checks those
		}
		g := r.groups[r.fold(dn)]
		if g == nil {
			f.Privileged, known = true, false
			continue
		}
		f.Groups = append(f.Groups, g.name)
		f.Privileged = f.Privileged || g.protected
	}
	slices.Sort(f.Groups)
	f.Version = f.fingerprint()
	return f, known, nil
}

// fingerprint changes whenever something changes that Enrollwright reads. AD's own
// uSNChanged won't do: it goes up when a student signs in, and stays the same when
// one joins a group.
func (f found) fingerprint() string {
	a := f.Account
	a.Version = ""
	data, err := json.Marshal(struct {
		Account              core.Account
		DN, PasswordSet, UAC string
	}{a, f.dn, f.passwordSet, strconv.FormatUint(uint64(f.control), 10)})
	if err != nil {
		panic(err) // text and numbers can always be written
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}
