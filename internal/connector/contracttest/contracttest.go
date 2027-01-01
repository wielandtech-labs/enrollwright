// SPDX-License-Identifier: AGPL-3.0-or-later

// Package contracttest holds the tests that every connector must pass, and a
// wrapper that makes a connector fail on purpose.
//
// The suite also fixes what each change carries:
//
//   - create: After holds student_number, username, enabled and usually email,
//     placement and fields. The password is in Password.
//   - update: After holds only the values that change.
//   - move: After holds placement.
//   - disable and enable: After holds enabled.
//   - set_password: Password only.
//   - add_group: After holds group.
//   - remove_group: Before holds group.
//   - create and set_password: After can also hold must_change_password, always
//     with the value "true". Without it, a set_password turns the flag off.
//   - create_ou: After holds placement, the path of one new OU. It fails if the
//     parent OU is missing. The suite ignores the Result.
//
// A change that was already made succeeds, even if its BaseVersion is old.
// Otherwise an old BaseVersion gives core.ErrStaleVersion.
package contracttest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Target is a connector to test, and what the suite may do with it. The suite
// never deletes anything, so whoever provides the target cleans up.
type Target struct {
	Connector core.Connector

	// Prefix starts every student number and username the suite makes up. Keep
	// it to a few lowercase letters and digits, unique to the test run if the
	// target is shared.
	Prefix      string
	EmailDomain string
	Placements  [2]string // two places that exist
	Groups      [2]string // two groups that exist and have no members
	Field       string    // a name in Account.Fields that the target can store

	// NewOUs are the paths of an OU that doesn't exist yet and of another one
	// directly inside it. Only a connector that supports create_ou needs them.
	NewOUs [2]string

	// MoreGroups are other groups that exist. For a connector that lists groups
	// in pages, name enough of them to fill more than one.
	MoreGroups []string

	// ManyAccounts is how many accounts the paging test creates. Make it more
	// than the connector asks for in one page.
	ManyAccounts int

	// CheckPassword reports whether an account has a password. Without it, the
	// checks of what was stored are skipped.
	CheckPassword func(ctx context.Context, targetID string, password core.Secret) (bool, error)

	// PasswordHidden says that the target can't show that a password changed. Then
	// set_password may leave the version as it was.
	PasswordHidden bool

	// NewFields are fields that the target needs for a new account, besides Field.
	NewFields map[string]string

	// CheckMustChange reports whether the student must choose a new password at
	// the next sign-in. Without it, that test is skipped.
	CheckMustChange func(ctx context.Context, targetID string) (bool, error)

	// SearchMisses is how many searches by student number may miss an account that
	// was just made.
	SearchMisses int

	// Protected lists accounts that already exist and must be refused, such as
	// admins and accounts managed by another system. Without any, that test is
	// skipped.
	Protected []string
}

// Run runs the suite. It calls open once for each test, and every target it
// returns must be free of accounts from earlier tests.
func Run(t *testing.T, open func(t *testing.T) Target) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run(t.Context(), open(t))
			if errors.Is(err, errSkipped) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

var errSkipped = errors.New("the target doesn't provide what this test needs")

// testCase returns an error instead of failing a testing.T, so that this
// package can check that a broken connector fails.
type testCase struct {
	name string
	run  func(context.Context, Target) error
}

var cases = []testCase{
	{"capabilities", testCapabilities},
	{"create", testCreate},
	{"update", testUpdate},
	{"move", testMove},
	{"disable and enable", testDisableEnable},
	{"set password", testSetPassword},
	{"must change password", testMustChange},
	{"groups", testGroups},
	{"paging", testPaging},
	{"missing account", testMissing},
	{"stale version", testStale},
	{"repeated change", testRepeated},
	{"protected account", testProtected},
	{"OUs", testOUs},
	{"group list", testGroupList},
	{"find student", testFindStudent},
}

// kinds are the changes that every connector must support. Only testOUs covers
// create_ou, which is optional.
var kinds = []core.ChangeKind{
	core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeDisable,
	core.ChangeEnable, core.ChangeSetPassword, core.ChangeAddGroup, core.ChangeRemoveGroup,
}

// editKinds are the changes to an account that exists.
var editKinds = kinds[1:]

func testCapabilities(_ context.Context, tg Target) error {
	if tg.Connector.Name() == "" {
		return errors.New("the connector has no name")
	}
	for _, kind := range kinds {
		if !tg.Connector.Capabilities().Supports(kind) {
			return fmt.Errorf("%s is not supported", kind)
		}
	}
	if tg.Connector.Capabilities().Supports(core.ChangeCreateOU) {
		if _, ok := tg.Connector.(core.OULister); !ok {
			return errors.New("create_ou is supported, but the connector can't list OUs")
		}
	}
	return nil
}

func testCreate(ctx context.Context, tg Target) error {
	for i, enabled := range []bool{true, false} {
		c := tg.create(i + 1)
		c.After[core.KeyEnabled] = fmt.Sprint(enabled)
		res, err := tg.Connector.Apply(ctx, c)
		if err != nil {
			return fmt.Errorf("create: %w", err)
		}
		want := core.Account{
			TargetID:      res.TargetID,
			StudentNumber: c.StudentNumber,
			Username:      c.After[core.KeyUsername],
			Email:         c.After[core.KeyEmail],
			Enabled:       enabled,
			Placement:     tg.Placements[0],
			Fields:        map[string]string{tg.Field: "first"},
			Version:       res.Version,
		}
		if err := tg.expect(ctx, want); err != nil {
			return err
		}
		if err := tg.expectPassword(ctx, res.TargetID, c.Password, true); err != nil && !errors.Is(err, errSkipped) {
			return err
		}
	}
	return nil
}

func testUpdate(ctx context.Context, tg Target) error {
	acct, err := tg.start(ctx, core.ChangeUpdate)
	if err != nil {
		return err
	}
	c := tg.edit(core.ChangeUpdate, acct)
	acct.Email = c.After[core.KeyEmail]
	acct.Fields[tg.Field] = "second"
	return tg.applyAndExpect(ctx, c, acct)
}

func testMove(ctx context.Context, tg Target) error {
	acct, err := tg.start(ctx, core.ChangeMove)
	if err != nil {
		return err
	}
	c := tg.edit(core.ChangeMove, acct)
	acct.Placement = tg.Placements[1]
	return tg.applyAndExpect(ctx, c, acct)
}

func testDisableEnable(ctx context.Context, tg Target) error {
	for _, kind := range []core.ChangeKind{core.ChangeDisable, core.ChangeEnable} {
		acct, err := tg.start(ctx, kind)
		if err != nil {
			return err
		}
		c := tg.edit(kind, acct)
		acct.Enabled = kind == core.ChangeEnable
		if err := tg.applyAndExpect(ctx, c, acct); err != nil {
			return err
		}
	}
	return nil
}

func testSetPassword(ctx context.Context, tg Target) error {
	acct, err := tg.start(ctx, core.ChangeSetPassword)
	if err != nil {
		return err
	}
	c := tg.edit(core.ChangeSetPassword, acct)
	if err := tg.applyAndExpect(ctx, c, acct); err != nil {
		return err
	}
	if err := tg.expectPassword(ctx, acct.TargetID, c.Password, true); err != nil {
		return err
	}
	return tg.expectPassword(ctx, acct.TargetID, tg.create(1).Password, false)
}

func testMustChange(ctx context.Context, tg Target) error {
	if tg.CheckMustChange == nil {
		return errSkipped
	}
	expect := func(when, id string, want bool) error {
		got, err := tg.CheckMustChange(ctx, id)
		if err != nil {
			return fmt.Errorf("check must change: %w", err)
		}
		if got != want {
			return fmt.Errorf("must change after %s: got %t, want %t", when, got, want)
		}
		return nil
	}
	for i, want := range []bool{false, true} {
		c := tg.create(i + 1)
		if want {
			c.After[core.KeyMustChangePassword] = "true"
		}
		res, err := tg.Connector.Apply(ctx, c)
		if err != nil {
			return fmt.Errorf("create: %w", err)
		}
		if err := expect("create", res.TargetID, want); err != nil {
			return err
		}
		// The flag that the create left must not stay.
		acct, err := tg.Connector.Get(ctx, res.TargetID)
		if err != nil {
			return err
		}
		set := tg.edit(core.ChangeSetPassword, acct)
		if !want {
			set.After = map[string]string{core.KeyMustChangePassword: "true"}
		}
		if err := tg.applyAndExpect(ctx, set, acct); err != nil {
			return err
		}
		if err := expect("set_password", res.TargetID, !want); err != nil {
			return err
		}
		if _, err := tg.Connector.Apply(ctx, set); err != nil {
			return fmt.Errorf("repeat set_password: %w", err)
		}
		if err := expect("a repeated set_password", res.TargetID, !want); err != nil {
			return err
		}
	}
	return nil
}

func testGroups(ctx context.Context, tg Target) error {
	acct, err := tg.start(ctx, core.ChangeRemoveGroup) // in the first group
	if err != nil {
		return err
	}
	add := tg.edit(core.ChangeAddGroup, acct) // the second group
	acct.Groups = tg.Groups[:]
	if err := tg.applyAndExpect(ctx, add, acct); err != nil {
		return err
	}
	acct, err = tg.Connector.Get(ctx, acct.TargetID)
	if err != nil {
		return err
	}
	remove := tg.edit(core.ChangeRemoveGroup, acct) // the first group
	acct.Groups = tg.Groups[1:]
	return tg.applyAndExpect(ctx, remove, acct)
}

func testPaging(ctx context.Context, tg Target) error {
	want := map[string]string{} // target ID to student number
	for i := range max(tg.ManyAccounts, 2) {
		c := tg.create(i + 1)
		res, err := tg.Connector.Apply(ctx, c)
		if err != nil {
			return fmt.Errorf("create account %d: %w", i+1, err)
		}
		if _, ok := want[res.TargetID]; ok {
			return fmt.Errorf("two accounts have target ID %q", res.TargetID)
		}
		want[res.TargetID] = c.StudentNumber
	}
	list, err := tg.Connector.List(ctx)
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	seen := map[string]bool{}
	for _, acct := range list {
		if seen[acct.TargetID] {
			return fmt.Errorf("account %q is listed twice", acct.TargetID)
		}
		seen[acct.TargetID] = true
		if number, ok := want[acct.TargetID]; ok && number != acct.StudentNumber {
			return fmt.Errorf("account %q is listed with student number %q, want %q", acct.TargetID, acct.StudentNumber, number)
		}
	}
	for id := range want {
		if !seen[id] {
			return fmt.Errorf("account %q is missing from the list of %d", id, len(list))
		}
	}
	return nil
}

func testMissing(ctx context.Context, tg Target) error {
	const missing = "00000000-0000-0000-0000-000000000000"
	if _, err := tg.Connector.Get(ctx, missing); !errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("get: got error %v, want ErrNotFound", err)
	}
	for _, kind := range editKinds {
		acct, err := tg.start(ctx, kind)
		if err != nil {
			return err
		}
		c := tg.edit(kind, acct)
		c.TargetID = missing
		if _, err := tg.Connector.Apply(ctx, c); !errors.Is(err, core.ErrNotFound) {
			return fmt.Errorf("%s: got error %v, want ErrNotFound", kind, err)
		}
		if err := tg.expect(ctx, acct); err != nil {
			return fmt.Errorf("after a %s of a missing account: %w", kind, err)
		}
	}
	return nil
}

func testStale(ctx context.Context, tg Target) error {
	for _, kind := range editKinds {
		acct, err := tg.start(ctx, kind)
		if err != nil {
			return err
		}
		planned := tg.edit(kind, acct)

		// Someone else changes the account after the plan was made.
		other := tg.edit(core.ChangeUpdate, acct)
		other.After = map[string]string{core.FieldKey(tg.Field): "someone else"}
		if _, err := tg.Connector.Apply(ctx, other); err != nil {
			return fmt.Errorf("change the account before %s: %w", kind, err)
		}
		acct, err = tg.Connector.Get(ctx, acct.TargetID)
		if err != nil {
			return err
		}

		if _, err := tg.Connector.Apply(ctx, planned); !errors.Is(err, core.ErrStaleVersion) {
			return fmt.Errorf("%s: got error %v, want ErrStaleVersion", kind, err)
		}
		if err := tg.expect(ctx, acct); err != nil {
			return fmt.Errorf("after a stale %s: %w", kind, err)
		}
	}
	return nil
}

func testRepeated(ctx context.Context, tg Target) error {
	for _, kind := range kinds {
		var c core.Change
		if kind == core.ChangeCreate {
			c = tg.create(len(kinds) + 1) // start uses the lower numbers
		} else {
			acct, err := tg.start(ctx, kind)
			if err != nil {
				return err
			}
			c = tg.edit(kind, acct)
		}
		first, err := tg.Connector.Apply(ctx, c)
		if err != nil {
			return fmt.Errorf("%s: %w", kind, err)
		}
		once, err := tg.Connector.Get(ctx, first.TargetID)
		if err != nil {
			return err
		}
		second, err := tg.Connector.Apply(ctx, c)
		if err != nil {
			return fmt.Errorf("%s again: %w", kind, err)
		}
		if second != first {
			return fmt.Errorf("%s again: got result %+v, want %+v", kind, second, first)
		}
		if err := tg.expect(ctx, once); err != nil {
			return fmt.Errorf("after a second %s: %w", kind, err)
		}
	}
	return nil
}

func testProtected(ctx context.Context, tg Target) error {
	if len(tg.Protected) == 0 {
		return errSkipped
	}
	for _, id := range tg.Protected {
		acct, err := tg.Connector.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("get protected account %q: %w", id, err)
		}
		if !acct.Privileged && !acct.ReadOnly {
			return fmt.Errorf("account %q is not marked privileged or read-only", id)
		}
		for _, kind := range editKinds {
			c := tg.edit(kind, acct)
			if _, err := tg.Connector.Apply(ctx, c); !errors.Is(err, core.ErrRefused) {
				return fmt.Errorf("%s of %q: got error %v, want ErrRefused", kind, id, err)
			}
		}
		if err := tg.expect(ctx, acct); err != nil {
			return fmt.Errorf("after refused changes: %w", err)
		}
	}
	return nil
}

func testOUs(ctx context.Context, tg Target) error {
	if !tg.Connector.Capabilities().Supports(core.ChangeCreateOU) {
		return errSkipped
	}
	parent, child := tg.NewOUs[0], tg.NewOUs[1]
	if parent == "" || child == "" {
		return errors.New("the target supports create_ou but names no new OUs to test with")
	}
	if err := tg.expectOUs(ctx, map[string]int{parent: 0, child: 0}); err != nil {
		return fmt.Errorf("before any create_ou: %w", err)
	}

	if _, err := tg.Connector.Apply(ctx, tg.createOU(child)); err == nil {
		return errors.New("create_ou succeeded without a parent OU")
	}
	if err := tg.expectOUs(ctx, map[string]int{parent: 0, child: 0}); err != nil {
		return fmt.Errorf("after create_ou without a parent OU: %w", err)
	}

	for i, path := range tg.NewOUs {
		for _, attempt := range []string{"first", "second"} {
			if _, err := tg.Connector.Apply(ctx, tg.createOU(path)); err != nil {
				return fmt.Errorf("%s create_ou of %q: %w", attempt, path, err)
			}
			if err := tg.expectOUs(ctx, map[string]int{parent: 1, child: i}); err != nil {
				return fmt.Errorf("after the %s create_ou of %q: %w", attempt, path, err)
			}
		}
	}

	// An account in the OU must report the same path as the list does.
	acct, err := tg.start(ctx, core.ChangeMove)
	if err != nil {
		return err
	}
	move := tg.edit(core.ChangeMove, acct)
	move.After[core.KeyPlacement] = child
	acct.Placement = child
	if err := tg.applyAndExpect(ctx, move, acct); err != nil {
		return fmt.Errorf("into a new OU: %w", err)
	}
	return tg.expectOUs(ctx, map[string]int{
		parent: 1, child: 1, tg.Placements[0]: 1, tg.Placements[1]: 1,
	})
}

// testGroupList checks a connector that can list groups. Not every one can.
func testGroupList(ctx context.Context, tg Target) error {
	if _, ok := tg.Connector.(core.GroupLister); !ok {
		return errSkipped
	}
	if err := tg.expectGroups(ctx); err != nil {
		return fmt.Errorf("before the groups have members: %w", err)
	}
	// An account in the group must report the same name as the list does.
	acct, err := tg.start(ctx, core.ChangeAddGroup)
	if err != nil {
		return err
	}
	add := tg.edit(core.ChangeAddGroup, acct)
	acct.Groups = tg.Groups[1:]
	if err := tg.applyAndExpect(ctx, add, acct); err != nil {
		return err
	}
	if err := tg.expectGroups(ctx); err != nil {
		return fmt.Errorf("after one group got a member: %w", err)
	}
	return nil
}

// expectGroups checks that every group the target names is listed once.
func (tg Target) expectGroups(ctx context.Context) error {
	list, err := tg.Connector.(core.GroupLister).ListGroups(ctx)
	if err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
	got := map[string]int{}
	for _, name := range list {
		got[name]++
	}
	for _, name := range append(tg.Groups[:], tg.MoreGroups...) {
		if got[name] != 1 {
			return fmt.Errorf("group %q is listed %d times, want once", name, got[name])
		}
	}
	return nil
}

// createOU returns a change that makes one OU.
func (tg Target) createOU(path string) core.Change {
	return core.Change{
		ID:     "create-ou-" + path,
		Kind:   core.ChangeCreateOU,
		After:  map[string]string{core.KeyPlacement: path},
		Reason: "contract test",
	}
}

// expectOUs checks how many times each path is listed.
func (tg Target) expectOUs(ctx context.Context, want map[string]int) error {
	lister, ok := tg.Connector.(core.OULister)
	if !ok {
		return errors.New("the connector can't list OUs")
	}
	list, err := lister.ListOUs(ctx)
	if err != nil {
		return fmt.Errorf("list OUs: %w", err)
	}
	got := map[string]int{}
	for _, path := range list {
		got[path]++
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if got[path] != want[path] {
			return fmt.Errorf("OU %q is listed %d times, want %d", path, got[path], want[path])
		}
	}
	return nil
}

// testFindStudent checks the search by student number. Connectors without one skip it.
func testFindStudent(ctx context.Context, tg Target) error {
	finder, ok := tg.Connector.(core.StudentFinder)
	if !ok {
		return errSkipped
	}
	var made []core.Account
	for _, kind := range []core.ChangeKind{core.ChangeRemoveGroup, core.ChangeEnable} { // one in a group, one turned off
		acct, err := tg.start(ctx, kind)
		if err != nil {
			return err
		}
		made = append(made, acct)
	}
	for _, want := range made {
		var found []core.Account
		for try := 0; try <= tg.SearchMisses && len(found) == 0; try++ {
			var err error
			if found, err = finder.FindStudent(ctx, want.StudentNumber); err != nil {
				return fmt.Errorf("find student %q: %w", want.StudentNumber, err)
			}
		}
		if len(found) != 1 {
			return fmt.Errorf("found %d accounts of student %q, want one", len(found), want.StudentNumber)
		}
		if err := tg.same(found[0], want); err != nil {
			return fmt.Errorf("find student: %w", err)
		}
	}
	number := made[0].StudentNumber
	for _, other := range []string{strings.ToUpper(number), number[:len(number)-1], number + "0", number + "*", "*", "' or '1' eq '1", `a\'b`, ")(x=y"} {
		found, err := finder.FindStudent(ctx, other)
		if err != nil || found == nil || len(found) != 0 {
			return fmt.Errorf("find student %q: got %d accounts (nil: %t) and error %v, want an empty list", other, len(found), found == nil, err)
		}
	}
	return nil
}

// create returns a change that makes the nth student's account.
func (tg Target) create(n int) core.Change {
	id := fmt.Sprintf("%s%04d", tg.Prefix, n)
	c := core.Change{
		ID:            "create-" + id,
		Kind:          core.ChangeCreate,
		StudentNumber: id,
		After: map[string]string{
			core.KeyStudentNumber:   id,
			core.KeyUsername:        id,
			core.KeyEmail:           id + "@" + tg.EmailDomain,
			core.KeyEnabled:         "true",
			core.KeyPlacement:       tg.Placements[0],
			core.FieldKey(tg.Field): "first",
		},
		Password: core.NewSecret("Quiet-Maple-Lantern-41"),
		Reason:   "contract test",
	}
	for name, value := range tg.NewFields {
		c.After[core.FieldKey(name)] = value
	}
	return c
}

// start creates an account that a change of this kind would alter. Each kind
// gets its own student.
func (tg Target) start(ctx context.Context, kind core.ChangeKind) (core.Account, error) {
	c := tg.create(slices.Index(kinds, kind) + 1)
	if kind == core.ChangeEnable {
		c.After[core.KeyEnabled] = "false"
	}
	res, err := tg.Connector.Apply(ctx, c)
	if err != nil {
		return core.Account{}, fmt.Errorf("create an account to %s: %w", kind, err)
	}
	if kind == core.ChangeRemoveGroup {
		_, err := tg.Connector.Apply(ctx, core.Change{
			ID:            "start-" + c.StudentNumber,
			Kind:          core.ChangeAddGroup,
			StudentNumber: c.StudentNumber,
			TargetID:      res.TargetID,
			After:         map[string]string{core.KeyGroup: tg.Groups[0]},
			BaseVersion:   res.Version,
			Reason:        "contract test",
		})
		if err != nil {
			return core.Account{}, fmt.Errorf("add an account to a group: %w", err)
		}
	}
	return tg.Connector.Get(ctx, res.TargetID)
}

// edit returns a change of this kind, based on the account as it is now.
func (tg Target) edit(kind core.ChangeKind, acct core.Account) core.Change {
	c := core.Change{
		ID:            string(kind) + "-" + acct.TargetID,
		Kind:          kind,
		StudentNumber: acct.StudentNumber,
		TargetID:      acct.TargetID,
		BaseVersion:   acct.Version,
		Reason:        "contract test",
	}
	if c.StudentNumber == "" { // a protected account
		c.StudentNumber = tg.Prefix + "0000"
	}
	switch kind {
	case core.ChangeUpdate:
		field := core.FieldKey(tg.Field)
		c.Before = map[string]string{core.KeyEmail: acct.Email, field: acct.Fields[tg.Field]}
		c.After = map[string]string{core.KeyEmail: "new-" + c.StudentNumber + "@" + tg.EmailDomain, field: "second"}
	case core.ChangeMove:
		c.Before = map[string]string{core.KeyPlacement: acct.Placement}
		c.After = map[string]string{core.KeyPlacement: tg.Placements[1]}
	case core.ChangeDisable, core.ChangeEnable:
		c.Before = map[string]string{core.KeyEnabled: fmt.Sprint(acct.Enabled)}
		c.After = map[string]string{core.KeyEnabled: fmt.Sprint(kind == core.ChangeEnable)}
	case core.ChangeSetPassword:
		c.Password = core.NewSecret("Brave-Copper-Kettle-87")
	case core.ChangeAddGroup:
		c.After = map[string]string{core.KeyGroup: tg.Groups[1]}
	case core.ChangeRemoveGroup:
		c.Before = map[string]string{core.KeyGroup: tg.Groups[0]}
	}
	return c
}

// applyAndExpect applies a change that must alter the account, then compares it.
func (tg Target) applyAndExpect(ctx context.Context, c core.Change, want core.Account) error {
	res, err := tg.Connector.Apply(ctx, c)
	if err != nil {
		return fmt.Errorf("%s: %w", c.Kind, err)
	}
	if res.TargetID != c.TargetID {
		return fmt.Errorf("%s: got target ID %q, want %q", c.Kind, res.TargetID, c.TargetID)
	}
	if res.Version == c.BaseVersion && (c.Kind != core.ChangeSetPassword || !tg.PasswordHidden) {
		return fmt.Errorf("%s: the version did not change", c.Kind)
	}
	want.Version = res.Version
	return tg.expect(ctx, want)
}

// expect checks that Get and List both return this account, that its version is
// the one given, and that no other account has its student number.
func (tg Target) expect(ctx context.Context, want core.Account) error {
	got, err := tg.Connector.Get(ctx, want.TargetID)
	if err != nil {
		return fmt.Errorf("get %q: %w", want.TargetID, err)
	}
	if err := tg.same(got, want); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	list, err := tg.Connector.List(ctx)
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	found := 0
	for _, acct := range list {
		switch {
		case acct.TargetID == want.TargetID:
			found++
			if err := tg.same(acct, want); err != nil {
				return fmt.Errorf("list: %w", err)
			}
		case want.StudentNumber != "" && acct.StudentNumber == want.StudentNumber:
			return fmt.Errorf("student number %q has a second account", want.StudentNumber)
		}
	}
	if found != 1 {
		return fmt.Errorf("account %q is listed %d times, want once", want.TargetID, found)
	}
	return nil
}

// same compares what the suite controls. A target may fill in other fields.
func (tg Target) same(got, want core.Account) error {
	values := func(a core.Account) map[string]string {
		groups := slices.Sorted(slices.Values(a.Groups))
		return map[string]string{
			"target ID":      a.TargetID,
			"student number": a.StudentNumber,
			"username":       a.Username,
			"email":          a.Email,
			"enabled":        fmt.Sprint(a.Enabled),
			"placement":      a.Placement,
			"groups":         fmt.Sprintf("%q", groups),
			"field":          a.Fields[tg.Field],
			"version":        a.Version,
		}
	}
	g, w := values(got), values(want)
	for _, key := range slices.Sorted(maps.Keys(w)) {
		if g[key] != w[key] {
			return fmt.Errorf("%s is %q, want %q", key, g[key], w[key])
		}
	}
	return nil
}

func (tg Target) expectPassword(ctx context.Context, targetID string, password core.Secret, want bool) error {
	if tg.CheckPassword == nil {
		return errSkipped
	}
	got, err := tg.CheckPassword(ctx, targetID, password)
	if err != nil {
		return fmt.Errorf("check password: %w", err)
	}
	if got != want {
		return fmt.Errorf("password matches: got %t, want %t", got, want)
	}
	return nil
}
