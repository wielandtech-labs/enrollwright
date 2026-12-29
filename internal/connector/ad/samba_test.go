// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad/adtest"
	"github.com/wielandtech-labs/enrollwright/internal/connector/contracttest"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// The tests in this file need a domain. See adtest.Open.

const grade9, grade10 = "OU=Grade 9,OU=Students", "OU=Grade 10,OU=Students"

// openDomain connects to the test domain, with pages so small that every list
// needs several.
func openDomain(t *testing.T) (Connector, *adtest.Domain) {
	t.Helper()
	d := adtest.Open(t)
	c, err := Open(Options{Domain: d.Name, User: d.ServiceUser, Password: d.ServicePassword, Controller: d.ServerName})
	if err != nil {
		t.Fatal(err)
	}
	c.dial = func(ctx context.Context, host string) (conn, error) {
		return dialLDAPS(ctx, d.Address, host, d.Roots())
	}
	c.page = 3
	t.Cleanup(func() { _ = c.Close() })
	return c, d
}

func TestContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) contracttest.Target {
		c, _ := openDomain(t)
		prefix := newPrefix()
		target := contracttest.Target{
			Connector:   c,
			Prefix:      prefix,
			EmailDomain: "students.example.org",
			Placements:  [2]string{grade9, grade10},
			Groups:      [2]string{adtest.GroupPrefix + "1", adtest.GroupPrefix + "2"},
			Field:       core.FieldOffice,
			NewOUs: [2]string{
				placement(t, "Students", "A/B, "+prefix),
				placement(t, "Students", "A/B, "+prefix, `#1 "x" + <y>; z=\ *(ü)`),
			},
			ManyAccounts: 10,
			CheckPassword: func(ctx context.Context, id string, password core.Secret) (bool, error) {
				var right bool
				err := c.call(ctx, func() error {
					f, err := c.get(ctx, id)
					if err == nil {
						right, err = c.hasPassword(ctx, f, password)
					}
					return err
				})
				return right, err
			},
			CheckMustChange: func(ctx context.Context, id string) (bool, error) {
				var must bool
				err := c.call(ctx, func() error {
					f, err := c.get(ctx, id)
					must = f.mustChange()
					return err
				})
				return must, err
			},
		}
		for n := 3; n <= adtest.Groups; n++ {
			target.MoreGroups = append(target.MoreGroups, fmt.Sprintf("%s%d", adtest.GroupPrefix, n))
		}
		accounts, err := c.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range accounts {
			if slices.Contains(adtest.AdminAccounts(), a.Username) {
				target.Protected = append(target.Protected, a.TargetID)
			}
		}
		if len(target.Protected) != len(adtest.AdminAccounts()) {
			t.Fatalf("%d of the admin accounts are there: set up the domain again", len(target.Protected))
		}
		return target
	})
}

// newPrefix returns a start for usernames that no other test has used.
func newPrefix() string { return "t" + strings.ToLower(rand.Text()[:9]) }

func placement(t *testing.T, names ...string) string {
	t.Helper()
	p, err := rules.Placement(config.TargetAD, names)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newAccount(id string, enabled bool) core.Change {
	return core.Change{
		ID: "create-" + id, Kind: core.ChangeCreate, StudentNumber: id,
		After: map[string]string{
			core.KeyStudentNumber: id, core.KeyUsername: id, core.KeyEmail: id + "@students.example.org",
			core.KeyEnabled: fmt.Sprint(enabled), core.KeyPlacement: grade9,
			core.FieldKey(core.FieldFirstName): "Ada",
		},
		Password: core.NewSecret("Quiet-Maple-Lantern-41"),
	}
}

func mustApply(t *testing.T, c Connector, change core.Change) core.Account {
	t.Helper()
	result, err := c.Apply(t.Context(), change)
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.Get(t.Context(), result.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// cutOff is a connection that breaks after some writes. The last one is made, but
// its answer is lost.
type cutOff struct {
	conn
	left *int
}

var errCutOff = errors.New("the program was stopped")

func (c cutOff) write(err error) error {
	if *c.left--; *c.left == 0 && err == nil {
		return errCutOff
	}
	return err
}

func (c cutOff) Add(r *ldap.AddRequest) error       { return c.write(c.conn.Add(r)) }
func (c cutOff) Modify(r *ldap.ModifyRequest) error { return c.write(c.conn.Modify(r)) }

func TestHalfMadeAccountIsFinished(t *testing.T) {
	for steps, enabled := range []bool{false, false, true} { // after adding, the password, turning it on
		c, d := openDomain(t)
		dial := c.dial
		left := steps + 1
		c.dial = func(ctx context.Context, host string) (conn, error) {
			inner, err := dial(ctx, host)
			return cutOff{inner, &left}, err
		}
		change := newAccount(newPrefix()+"x", true)
		if _, err := c.Apply(t.Context(), change); !errors.Is(err, errCutOff) {
			t.Fatalf("got error %v, want the cut-off", err)
		}

		next, _ := openDomain(t)
		accounts, err := next.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(accounts, func(a core.Account) bool { return a.StudentNumber == change.StudentNumber })
		if i < 0 || accounts[i].Enabled != enabled {
			t.Fatalf("after step %d: found = %v, want an account with enabled = %v", steps+1, i >= 0, enabled)
		}
		if a := mustApply(t, next, change); !a.Enabled || a.TargetID != accounts[i].TargetID {
			t.Errorf("after step %d the account was not finished", steps+1)
		}
		student, err := d.SignIn(change.After[core.KeyEmail], change.Password)
		if err != nil {
			t.Fatalf("after step %d: the student can't sign in with the email: %v", steps+1, err)
		}
		_ = student.Close()
	}
}

func TestLink(t *testing.T) {
	c, _ := openDomain(t)
	// unlinked makes an account and takes its student number away.
	unlinked := func(id string) core.Account {
		t.Helper()
		a := mustApply(t, c, newAccount(id, true))
		err := c.call(t.Context(), func() error {
			f, err := c.get(t.Context(), a.TargetID)
			if err != nil {
				return err
			}
			request := modify(f)
			request.Replace(attrStudentNumber, nil)
			request.Replace("employeeNumber", []string{id})
			return c.conn.Modify(request)
		})
		if err != nil {
			t.Fatal(err)
		}
		if a, err = c.Get(t.Context(), a.TargetID); err != nil || a.StudentNumber != "" {
			t.Fatalf("%+v, %v", a, err)
		}
		return a
	}
	link := func(a core.Account, number string) core.Change {
		return core.Change{
			ID: "link-" + number, Kind: core.ChangeUpdate, StudentNumber: number, TargetID: a.TargetID, BaseVersion: a.Version,
			After: map[string]string{core.KeyStudentNumber: number},
		}
	}

	prefix := newPrefix()
	before := unlinked(prefix + "a")
	other := link(before, prefix+"a")
	other.After = map[string]string{core.KeyEmail: "x@example.org"}
	if _, err := c.Apply(t.Context(), other); !errors.Is(err, core.ErrRefused) {
		t.Errorf("another change to an unlinked account: got %v, want ErrRefused", err)
	}
	stale := link(before, prefix+"a")
	stale.BaseVersion = "older"
	if _, err := c.Apply(t.Context(), stale); !errors.Is(err, core.ErrStaleVersion) {
		t.Errorf("got %v, want ErrStaleVersion", err)
	}
	mustApply(t, c, link(before, prefix+"a"))
	after := mustApply(t, c, link(before, prefix+"a")) // its answer was lost
	if after.StudentNumber != prefix+"a" {
		t.Errorf("the student number is %q", after.StudentNumber)
	}
	after.StudentNumber, after.Version = before.StudentNumber, before.Version
	if !reflect.DeepEqual(after, before) {
		t.Errorf("more than the student number changed: before %+v, after %+v", before, after)
	}
	if _, err := c.Apply(t.Context(), link(mustGet(t, c, before.TargetID), prefix+"z")); !errors.Is(err, core.ErrRefused) {
		t.Errorf("another student's account: got %v, want ErrRefused", err)
	}
	if _, err := c.Apply(t.Context(), link(unlinked(prefix+"b"), prefix+"a")); !errors.Is(err, core.ErrRefused) {
		t.Errorf("a second account for one student: got %v, want ErrRefused", err)
	}

	c.options.NumberFrom = "employeeNumber"
	if _, err := c.List(t.Context()); err != nil || c.OtherNumbers()[before.TargetID] != prefix+"a" {
		t.Errorf("employeeNumber was not read: %v", err)
	}
	c.options.NumberFrom = "extensionAttribute1" // this domain has no such attribute
	if _, err := c.List(t.Context()); err != nil || len(c.OtherNumbers()) != 0 {
		t.Errorf("got %v, %v", c.OtherNumbers(), err)
	}
}

func mustGet(t *testing.T, c Connector, id string) core.Account {
	t.Helper()
	a, err := c.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCreateRefusesADifferentAccount(t *testing.T) {
	c, _ := openDomain(t)
	change := newAccount(newPrefix()+"x", false)
	mustApply(t, c, change)
	change.After[core.FieldKey(core.FieldFirstName)] = "Grace"
	if _, err := c.Apply(t.Context(), change); !errors.Is(err, core.ErrStaleVersion) {
		t.Errorf("got error %v, want ErrStaleVersion", err)
	}
	for what, key := range map[string]string{"username": core.KeyUsername, "email": core.KeyEmail} {
		other := newAccount(newPrefix()+"y", false)
		other.After[key] = strings.ToUpper(change.After[key])
		if _, err := c.Apply(t.Context(), other); !errors.Is(err, core.ErrStaleVersion) {
			t.Errorf("%s of someone else: got error %v, want ErrStaleVersion", what, err)
		}
	}
}

// TestSignInKeepsTheVersion is why the version is not uSNChanged.
func TestSignInKeepsTheVersion(t *testing.T) {
	c, d := openDomain(t)
	change := newAccount(newPrefix()+"x", true)
	before := mustApply(t, c, change)
	student, err := d.SignIn(change.After[core.KeyEmail], change.Password)
	if err != nil {
		t.Fatal(err)
	}
	_ = student.Close()
	after, err := c.Get(t.Context(), before.TargetID)
	if err != nil || after.Version != before.Version {
		t.Errorf("the version changed when the student signed in (%v)", err)
	}
}

func TestAdminGroupIsRefused(t *testing.T) {
	c, _ := openDomain(t)
	a := mustApply(t, c, newAccount(newPrefix()+"x", false))
	for _, name := range []string{adtest.AdminGroup, "Domain Admins", "Administrators"} {
		_, err := c.Apply(t.Context(), core.Change{
			ID: "add", Kind: core.ChangeAddGroup, StudentNumber: a.StudentNumber, TargetID: a.TargetID,
			BaseVersion: a.Version, After: map[string]string{core.KeyGroup: name},
		})
		if !errors.Is(err, core.ErrRefused) {
			t.Errorf("%s: got error %v, want ErrRefused", name, err)
		}
	}
}

func TestOnlyTheEnabledBitChanges(t *testing.T) {
	c, d := openDomain(t)
	a := mustApply(t, c, newAccount(newPrefix()+"x", true))
	const neverExpires = 0x10000
	name, _ := guidName(a.TargetID)
	admin, err := d.SignIn(d.ServiceUser, d.ServicePassword)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	request := ldap.NewModifyRequest(name, nil)
	request.Replace(attrControl, []string{fmt.Sprint(normalAccount | neverExpires)})
	if err := admin.Modify(request); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []core.ChangeKind{core.ChangeDisable, core.ChangeEnable} {
		if a, err = c.Get(t.Context(), a.TargetID); err != nil {
			t.Fatal(err)
		}
		mustApply(t, c, core.Change{
			ID: "1", Kind: kind, StudentNumber: a.StudentNumber, TargetID: a.TargetID, BaseVersion: a.Version,
			After: map[string]string{core.KeyEnabled: fmt.Sprint(kind == core.ChangeEnable)},
		})
		e, err := base(admin, name, attrControl)
		if err != nil {
			t.Fatal(err)
		}
		want := normalAccount | neverExpires
		if kind == core.ChangeDisable {
			want |= uacDisabled
		}
		if got := e.GetAttributeValue(attrControl); got != fmt.Sprint(want) {
			t.Errorf("%s: userAccountControl is %s, want %d", kind, got, want)
		}
	}
}

// Names that would change a filter or a path if they were not escaped.
func TestSpecialCharacters(t *testing.T) {
	c, _ := openDomain(t)
	const odd = `,+"\<>;=*()#`
	prefix := newPrefix()
	ou := placement(t, "Students", odd+prefix)
	mustOU := core.Change{ID: "ou", Kind: core.ChangeCreateOU, After: map[string]string{core.KeyPlacement: ou}}
	if _, err := c.Apply(t.Context(), mustOU); err != nil {
		t.Fatal(err)
	}

	first := newAccount(prefix+"a", false)
	mustApply(t, c, first)
	// As a filter, prefix* would find the first account.
	star := newAccount(prefix+"*", false)
	star.After[core.KeyUsername] = prefix + "b"
	star.After[core.KeyEmail] = prefix + "*@students.example.org"
	star.After[core.KeyPlacement] = ou
	star.After[core.FieldKey(core.FieldLastName)] = odd
	a := mustApply(t, c, star)
	if a.StudentNumber != prefix+"*" || a.Placement != ou || a.Fields[core.FieldLastName] != odd {
		t.Errorf("got %+v", a)
	}

	// An object's name can have them too, if someone else made the account.
	name := odd + prefix[:5]
	d := adtest.Open(t)
	admin, err := d.SignIn(d.ServiceUser, d.ServicePassword)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	id, _ := guidName(a.TargetID)
	if err := admin.ModifyDN(ldap.NewModifyDNRequest(id, "CN="+escape(name), true, ou+","+c.domain.base)); err != nil {
		t.Fatal(err)
	}
	if a, err = c.Get(t.Context(), a.TargetID); err != nil {
		t.Fatal(err)
	}
	for _, change := range []core.Change{
		{Kind: core.ChangeAddGroup, After: map[string]string{core.KeyGroup: adtest.GroupPrefix + "3"}},
		{Kind: core.ChangeMove, After: map[string]string{core.KeyPlacement: grade10}},
		{Kind: core.ChangeRemoveGroup, Before: map[string]string{core.KeyGroup: adtest.GroupPrefix + "3"}},
	} {
		change.ID, change.StudentNumber, change.TargetID, change.BaseVersion = "1", a.StudentNumber, a.TargetID, a.Version
		a = mustApply(t, c, change)
	}
	if a.Placement != grade10 || len(a.Groups) != 0 {
		t.Errorf("got %+v", a)
	}

	// A username with them is not possible in AD, but must not do harm either.
	bad := newAccount(prefix+"c", false)
	bad.After[core.KeyUsername] = "x,OU=Staff"
	if result, err := c.Apply(t.Context(), bad); err == nil {
		if a, err := c.Get(t.Context(), result.TargetID); err != nil || a.Placement != grade9 {
			t.Errorf("the account went to %q (%v)", a.Placement, err)
		}
	}
	for _, path := range []string{"CN=Users", "OU=Grade 9+CN=x,OU=Students", "", "OU=", "OU=Students,DC=other"} {
		if _, err := c.domain.ouName(path); err == nil {
			t.Errorf("%q was accepted as an OU", path)
		}
	}
}

func TestEmailChangesTheSignInName(t *testing.T) {
	c, d := openDomain(t)
	change := newAccount(newPrefix()+"x", true)
	a := mustApply(t, c, change)
	email := "new-" + change.After[core.KeyEmail]
	a = mustApply(t, c, core.Change{
		ID: "1", Kind: core.ChangeUpdate, StudentNumber: a.StudentNumber, TargetID: a.TargetID, BaseVersion: a.Version,
		After: map[string]string{core.KeyEmail: email, core.FieldKey(core.FieldFirstName): ""},
	})
	if a.Email != email || len(a.Aliases) != 0 || a.Fields[core.FieldFirstName] != "" {
		t.Errorf("got %+v", a)
	}
	student, err := d.SignIn(email, change.Password)
	if err != nil {
		t.Fatal(err)
	}
	_ = student.Close()
}

// The service account of the test domain has every right, but only below Students.
func TestCheck(t *testing.T) {
	c, _ := openDomain(t)
	mustApply(t, c, newAccount(newPrefix(), true)) // a user to look at
	states := func(ou string) map[string]connector.CheckState {
		t.Helper()
		c.options.ManagedOUs = []string{ou}
		checks, err := c.Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]connector.CheckState{}
		for _, check := range checks {
			t.Logf("%+v", check)
			found[check.Permission] = check.State
		}
		return found
	}
	const ok, missing = connector.CheckOK, connector.CheckMissing
	for ou, want := range map[string]map[string]connector.CheckState{
		"OU=Students": {
			"Sign in and read users": ok, "Create users in OU=Students": ok, "Create OUs in OU=Students": ok, "Change users in OU=Students": ok,
			"Change the members of groups": ok, "Move users and reset their passwords": connector.CheckUnconfirmed,
		},
		"OU=Staff":   {"Create users in OU=Staff": missing, "Create OUs in OU=Staff": missing, "Change users in OU=Staff": missing},
		"OU=Nowhere": {"The managed OU OU=Nowhere": missing},
	} {
		got := states(ou)
		for permission, state := range want {
			if got[permission] != state {
				t.Errorf("%s: %s is %q, want %q", ou, permission, got[permission], state)
			}
		}
	}
}

// Package reset sends a saved password again only if this version is still the
// same. A sign-in must not change it, and the student's own new password must.
func TestVersionShowsANewerPassword(t *testing.T) {
	c, _ := openDomain(t)
	id := newPrefix()
	a := mustApply(t, c, newAccount(id, true))
	password := core.NewSecret("Bright-River-Candle-58")
	result, err := c.Apply(t.Context(), core.Change{
		ID: "reset-" + id, Kind: core.ChangeSetPassword, StudentNumber: id, TargetID: a.TargetID, BaseVersion: a.Version, Password: password,
		After: map[string]string{core.KeyMustChangePassword: "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.get(t.Context(), a.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if right, err := c.hasPassword(t.Context(), f, password); err != nil || !right {
		t.Fatalf("the password works: %v, %v", right, err)
	}
	if now := mustGet(t, c, a.TargetID); now.Version != result.Version {
		t.Error("a sign-in changed the version")
	}
	quoted := func(text string) []string {
		var encoded []byte
		for _, unit := range utf16.Encode([]rune(`"` + text + `"`)) {
			encoded = binary.LittleEndian.AppendUint16(encoded, unit)
		}
		return []string{string(encoded)}
	}
	// This is how a person changes their own password.
	own := ldap.NewModifyRequest(f.dn, nil)
	own.Delete("unicodePwd", quoted(password.Reveal()))
	own.Add("unicodePwd", quoted("Silver-Meadow-Kettle-63"))
	if err := c.conn.Modify(own); err != nil {
		t.Fatal(err)
	}
	if now := mustGet(t, c, a.TargetID); now.Version == result.Version {
		t.Error("the student's own password did not change the version")
	}
}
