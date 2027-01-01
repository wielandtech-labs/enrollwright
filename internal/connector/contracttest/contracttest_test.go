// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const header = "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash\r\n"

func openFile(t *testing.T) Target {
	t.Helper()
	path := filepath.Join(t.TempDir(), "directory.csv")
	rows := header + "a-1,,itadmin,itadmin@example.org,true,/Staff,,true,\r\n"
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := file.Open("google", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	return Target{
		Connector:       dir,
		Prefix:          "ct",
		EmailDomain:     "students.example.org",
		Placements:      [2]string{"/Students/A", "/Students/B"},
		Groups:          [2]string{"group-a", "group-b"},
		Field:           "first_name",
		ManyAccounts:    5,
		CheckPassword:   dir.CheckPassword,
		CheckMustChange: dir.CheckMustChange,
		Protected:       []string{"a-1"},
	}
}

// broken is a connector with one fault that never goes away.
type broken struct {
	core.Connector
	apply func(context.Context, core.Connector, core.Change) (core.Result, error)
	list  func([]core.Account) []core.Account
	get   func(core.Account, error) (core.Account, error)
	caps  *core.Capabilities
}

func (b broken) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	if b.apply == nil {
		return b.Connector.Apply(ctx, c)
	}
	return b.apply(ctx, b.Connector, c)
}

func (b broken) List(ctx context.Context) ([]core.Account, error) {
	accounts, err := b.Connector.List(ctx)
	if b.list != nil {
		accounts = b.list(accounts)
	}
	return accounts, err
}

func (b broken) Get(ctx context.Context, id string) (core.Account, error) {
	acct, err := b.Connector.Get(ctx, id)
	if b.get != nil {
		return b.get(acct, err)
	}
	return acct, err
}

func (b broken) Capabilities() core.Capabilities {
	if b.caps != nil {
		return *b.caps
	}
	return b.Connector.Capabilities()
}

// brokenOUs is a broken connector that can still list OUs. Without it, a broken
// connector can't, because embedding core.Connector hides ListOUs.
type brokenOUs struct {
	broken
	list func(ous []string, accounts []core.Account) []string
}

func (b brokenOUs) ListOUs(ctx context.Context) ([]string, error) {
	ous, err := b.Connector.(core.OULister).ListOUs(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := b.Connector.List(ctx)
	return b.list(ous, accounts), err
}

// brokenGroups is a broken connector that can list groups.
type brokenGroups struct {
	broken
	list func(groups []string, accounts []core.Account) []string
}

func (b brokenGroups) ListGroups(ctx context.Context) ([]string, error) {
	groups, err := b.Connector.(core.GroupLister).ListGroups(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := b.Connector.List(ctx)
	return b.list(groups, accounts), err
}

func sameOUs(ous []string, _ []core.Account) []string { return ous }

// pretend reports success for one kind of change without making it.
func pretend(kind core.ChangeKind) broken {
	return broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
		if c.Kind == kind {
			return core.Result{TargetID: c.TargetID, Version: "pretend"}, nil
		}
		return conn.Apply(ctx, c)
	}}
}

// hide turns one error into a success.
func hide(target error) broken {
	return broken{
		apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			res, err := conn.Apply(ctx, c)
			if errors.Is(err, target) {
				return core.Result{TargetID: c.TargetID, Version: "hidden"}, nil
			}
			return res, err
		},
	}
}

// The suite must catch each of these faults in the case named.
func TestSuiteFailsBrokenConnectors(t *testing.T) {
	tests := []struct {
		name     string
		broken   broken
		caughtBy string
	}{
		{"claims no support", broken{caps: &core.Capabilities{}}, "capabilities"},
		{"pretends to create", pretend(core.ChangeCreate), "create"},
		{"pretends to update", pretend(core.ChangeUpdate), "update"},
		{"pretends to move", pretend(core.ChangeMove), "move"},
		{"pretends to disable", pretend(core.ChangeDisable), "disable and enable"},
		{"pretends to enable", pretend(core.ChangeEnable), "disable and enable"},
		{"pretends to set passwords", pretend(core.ChangeSetPassword), "set password"},
		{"pretends to add groups", pretend(core.ChangeAddGroup), "groups"},
		{"pretends to remove groups", pretend(core.ChangeRemoveGroup), "groups"},
		{"stores the wrong password", broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			if c.Kind == core.ChangeSetPassword {
				c.Password = core.NewSecret("something else")
			}
			return conn.Apply(ctx, c)
		}}, "set password"},
		{"ignores that a password must be changed", broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			c.After = maps.Clone(c.After)
			delete(c.After, core.KeyMustChangePassword)
			return conn.Apply(ctx, c)
		}}, "must change password"},
		{"leaves the flag on after a new password", broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			if c.Kind == core.ChangeSetPassword {
				c.After = map[string]string{core.KeyMustChangePassword: "true"}
			}
			return conn.Apply(ctx, c)
		}}, "must change password"},
		{"lists only the first page", broken{list: func(a []core.Account) []core.Account {
			return a[:min(len(a), 3)]
		}}, "paging"},
		{"lists an account twice", broken{list: func(a []core.Account) []core.Account {
			return append(a, a[len(a)-1])
		}}, "paging"},
		{"invents missing accounts", broken{get: func(a core.Account, err error) (core.Account, error) {
			if errors.Is(err, core.ErrNotFound) {
				return core.Account{}, nil
			}
			return a, err
		}}, "missing account"},
		{"ignores changes to missing accounts", hide(core.ErrNotFound), "missing account"},
		{"ignores stale versions", broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			if acct, err := conn.Get(ctx, c.TargetID); err == nil {
				c.BaseVersion = acct.Version
			}
			return conn.Apply(ctx, c)
		}}, "stale version"},
		{"duplicates a repeated create", duplicating(), "repeated change"},
		{"fails a repeated change", failsRepeats(), "repeated change"},
		{"hides refusals", hide(core.ErrRefused), "protected account"},
	}
	ouTests := []struct {
		name     string
		broken   broken
		list     func([]string, []core.Account) []string // nil if it can't list OUs
		caughtBy string
	}{
		{"creates OUs but can't list them", broken{}, nil, "capabilities"},
		{"leaves out empty OUs", broken{}, func(ous []string, accounts []core.Account) []string {
			return slices.DeleteFunc(ous, func(path string) bool {
				return !slices.ContainsFunc(accounts, func(a core.Account) bool { return a.Placement == path })
			})
		}, "OUs"},
		{"leaves out OUs it didn't create", broken{}, func(ous []string, _ []core.Account) []string {
			return slices.DeleteFunc(ous, func(path string) bool { return path == "/Students/B" })
		}, "OUs"},
		{"lists an OU twice", broken{}, func(ous []string, _ []core.Account) []string {
			return append(ous, ous[len(ous)-1])
		}, "OUs"},
		{"ignores a missing parent OU", pretend(core.ChangeCreateOU), sameOUs, "OUs"},
		{"creates missing parent OUs", broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			if c.Kind == core.ChangeCreateOU {
				parent := c
				parent.After = map[string]string{core.KeyPlacement: path.Dir(c.After[core.KeyPlacement])}
				if _, err := conn.Apply(ctx, parent); err != nil {
					return core.Result{}, err
				}
			}
			return conn.Apply(ctx, c)
		}}, sameOUs, "OUs"},
		{"fails a repeated create_ou", failsRepeats(), sameOUs, "OUs"},
		{"spells an account's OU differently", broken{get: func(a core.Account, err error) (core.Account, error) {
			a.Placement = strings.TrimPrefix(a.Placement, "/")
			return a, err
		}}, sameOUs, "OUs"},
	}
	groupTests := []struct {
		name string
		list func([]string, []core.Account) []string
	}{
		{"leaves out groups with no members", func(groups []string, accounts []core.Account) []string {
			return slices.DeleteFunc(groups, func(name string) bool {
				return !slices.ContainsFunc(accounts, func(a core.Account) bool { return slices.Contains(a.Groups, name) })
			})
		}},
		{"leaves out groups with members", func(groups []string, accounts []core.Account) []string {
			return slices.DeleteFunc(groups, func(name string) bool {
				return slices.ContainsFunc(accounts, func(a core.Account) bool { return slices.Contains(a.Groups, name) })
			})
		}},
		{"lists only the first page of groups", func(groups []string, _ []core.Account) []string {
			return groups[:3]
		}},
		{"lists a group twice", func(groups []string, _ []core.Account) []string {
			return append(groups, groups[len(groups)-1])
		}},
		{"names groups in another form", func(groups []string, _ []core.Account) []string {
			for i := range groups {
				groups[i] += "@example.org"
			}
			return groups
		}},
	}
	covered := map[string]bool{"find student": true} // see TestSuiteChecksTheSearch
	expectCaught := func(t *testing.T, tg Target, caughtBy string) {
		t.Helper()
		i := slices.IndexFunc(cases, func(c testCase) bool { return c.name == caughtBy })
		if i < 0 {
			t.Fatalf("no case named %q", caughtBy)
		}
		err := cases[i].run(t.Context(), tg)
		if err == nil || errors.Is(err, errSkipped) {
			t.Fatalf("the suite did not catch it: %v", err)
		}
		t.Logf("caught: %v", err)
	}
	for _, tt := range tests {
		covered[tt.caughtBy] = true
		t.Run(tt.name, func(t *testing.T) {
			tg := openFile(t)
			tt.broken.Connector = tg.Connector
			tg.Connector = tt.broken
			expectCaught(t, tg, tt.caughtBy)
		})
	}
	for _, tt := range ouTests {
		covered[tt.caughtBy] = true
		t.Run(tt.name, func(t *testing.T) {
			tg := openMemory(t)
			tt.broken.Connector = tg.Connector
			tg.Connector = tt.broken
			if tt.list != nil {
				tg.Connector = brokenOUs{tt.broken, tt.list}
			}
			expectCaught(t, tg, tt.caughtBy)
		})
	}
	for _, tt := range groupTests {
		covered["group list"] = true
		t.Run(tt.name, func(t *testing.T) {
			tg := openMemory(t)
			tg.Connector = brokenGroups{broken{Connector: tg.Connector}, tt.list}
			expectCaught(t, tg, "group list")
		})
	}
	for _, tc := range cases {
		if !covered[tc.name] {
			t.Errorf("no broken connector proves that %q can fail", tc.name)
		}
	}
}

// duplicating makes a second account when a create is repeated, as a connector
// would if it didn't look for the first one.
func duplicating() broken {
	seen := map[string]int{}
	var extra []core.Account
	return broken{
		apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
			res, err := conn.Apply(ctx, c)
			if c.Kind == core.ChangeCreate && err == nil {
				if seen[c.ID]++; seen[c.ID] > 1 {
					acct, err := conn.Get(ctx, res.TargetID)
					acct.TargetID += "-copy"
					extra = append(extra, acct)
					return res, err
				}
			}
			return res, err
		},
		list: func(a []core.Account) []core.Account { return append(a, extra...) },
	}
}

func failsRepeats() broken {
	seen := map[string]bool{}
	return broken{apply: func(ctx context.Context, conn core.Connector, c core.Change) (core.Result, error) {
		if seen[c.ID] {
			return core.Result{}, core.ErrStaleVersion
		}
		seen[c.ID] = true
		return conn.Apply(ctx, c)
	}}
}

// Run must turn a caught fault into a failed test. That can only be seen from
// outside, so this starts the test program again.
func TestRunFailsForBrokenConnector(t *testing.T) {
	const env = "ENROLLWRIGHT_BROKEN_CONNECTOR"
	if os.Getenv(env) != "" {
		Run(t, func(t *testing.T) Target {
			tg := openFile(t)
			b := pretend(core.ChangeDisable)
			b.Connector = tg.Connector
			tg.Connector = b
			return tg
		})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunFailsForBrokenConnector$")
	cmd.Env = append(os.Environ(), env+"=1")
	out, err := cmd.CombinedOutput()
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		t.Fatalf("got error %v, want a failed test run\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- FAIL: TestRunFailsForBrokenConnector/disable_and_enable") {
		t.Errorf("the disable case did not fail:\n%s", out)
	}
}

func TestRunSkipsWhatTheTargetCannotShow(t *testing.T) {
	tg := openFile(t)
	tg.CheckPassword, tg.CheckMustChange, tg.Protected = nil, nil, nil
	for _, run := range []func(context.Context, Target) error{testSetPassword, testMustChange, testProtected} {
		if err := run(t.Context(), tg); !errors.Is(err, errSkipped) {
			t.Errorf("got %v, want a skip", err)
		}
	}
}

func TestOUsNeedPaths(t *testing.T) {
	tg := openMemory(t)
	tg.NewOUs = [2]string{}
	if err := testOUs(t.Context(), tg); err == nil || errors.Is(err, errSkipped) {
		t.Errorf("got %v, want a failure", err)
	}
}

func TestFileHasNoOUs(t *testing.T) {
	tg := openFile(t)
	if tg.Connector.Capabilities().Supports(core.ChangeCreateOU) {
		t.Error("the file supports create_ou")
	}
	if _, ok := tg.Connector.(core.OULister); ok {
		t.Error("the file lists OUs")
	}
	if err := testOUs(t.Context(), tg); !errors.Is(err, errSkipped) {
		t.Errorf("got %v, want a skip", err)
	}
}

// Its file has nowhere to keep a group with no members.
func TestFileCannotListGroups(t *testing.T) {
	tg := openFile(t)
	if _, ok := tg.Connector.(core.GroupLister); ok {
		t.Error("the file lists groups")
	}
	if err := testGroupList(t.Context(), tg); !errors.Is(err, errSkipped) {
		t.Errorf("got %v, want a skip", err)
	}
}

// Each wrapper offers exactly the lists of the connector inside.
func TestFaultyListsWhatTheConnectorDoes(t *testing.T) {
	memory := openMemory(t).Connector
	plain := broken{Connector: memory}
	keep := func(list []string, _ []core.Account) []string { return list }
	tests := []struct {
		name        string
		conn        core.Connector
		ous, groups bool
	}{
		{"neither", plain, false, false},
		{"OUs", brokenOUs{plain, keep}, true, false},
		{"groups", brokenGroups{plain, keep}, false, true},
		{"both", memory, true, true},
	}
	for _, tt := range tests {
		conn := NewFaulty(tt.conn)
		ous, hasOUs := conn.(core.OULister)
		groups, hasGroups := conn.(core.GroupLister)
		if hasOUs != tt.ous || hasGroups != tt.groups {
			t.Errorf("%s: lists OUs %t and groups %t", tt.name, hasOUs, hasGroups)
			continue
		}
		if hasOUs {
			if list, err := ous.ListOUs(t.Context()); err != nil || !slices.Contains(list, "/Students/A") {
				t.Errorf("%s: got OUs %q, %v", tt.name, list, err)
			}
		}
		if hasGroups {
			if list, err := groups.ListGroups(t.Context()); err != nil || !slices.Contains(list, "group-a") {
				t.Errorf("%s: got groups %q, %v", tt.name, list, err)
			}
		}
	}
}

func TestFaultyListsOUsOnlyIfTheConnectorDoes(t *testing.T) {
	if _, ok := NewFaulty(openFile(t).Connector).(core.OULister); ok {
		t.Error("a faulty file lists OUs")
	}

	boom := errors.New("boom")
	tg := openMemory(t)
	tg.Connector = NewFaulty(tg.Connector, Fail(boom))
	if _, err := tg.Connector.Apply(t.Context(), tg.createOU(tg.NewOUs[0])); !errors.Is(err, boom) {
		t.Errorf("got error %v, want the fault", err)
	}
	if err := testOUs(t.Context(), tg); err != nil {
		t.Errorf("after the fault: %v", err)
	}
}

func TestFaulty(t *testing.T) {
	ctx := t.Context()
	boom := errors.New("boom")
	tg := openFile(t)
	conn := NewFaulty(tg.Connector, Fail(boom), RateLimit(3*time.Second), TimeoutAfterWrite())
	create := tg.create(1)

	count := func() int {
		list, err := conn.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(list) - len(tg.Protected)
	}

	if _, err := conn.Apply(ctx, create); !errors.Is(err, boom) || count() != 0 {
		t.Errorf("Fail: got error %v and %d accounts", err, count())
	}
	_, err := conn.Apply(ctx, create)
	if retry, ok := errors.AsType[*core.RetryableError](err); !ok || retry.After != 3*time.Second || count() != 0 {
		t.Errorf("RateLimit: got error %v and %d accounts", err, count())
	}
	_, err = conn.Apply(ctx, create)
	if _, ok := errors.AsType[*core.RetryableError](err); !ok || !errors.Is(err, context.DeadlineExceeded) || count() != 1 {
		t.Errorf("TimeoutAfterWrite: got error %v and %d accounts", err, count())
	}
	res, err := conn.Apply(ctx, create)
	if err != nil || count() != 1 {
		t.Fatalf("after the faults: got error %v and %d accounts", err, count())
	}

	acct, err := conn.Get(ctx, res.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	conn = NewFaulty(tg.Connector, Fault{}, ChangeFirst(map[string]string{core.KeyEmail: "edited@example.org"}))
	moved, err := conn.Apply(ctx, tg.edit(core.ChangeMove, acct))
	if err != nil {
		t.Fatalf("the zero Fault: %v", err)
	}
	acct.Version = moved.Version
	if _, err := conn.Apply(ctx, tg.edit(core.ChangeDisable, acct)); !errors.Is(err, core.ErrStaleVersion) {
		t.Errorf("ChangeFirst: got error %v, want ErrStaleVersion", err)
	}
	if acct, err = conn.Get(ctx, res.TargetID); err != nil || acct.Email != "edited@example.org" || !acct.Enabled {
		t.Errorf("ChangeFirst: got %+v, %v", acct, err)
	}
}

// finding is a connector whose search by student number has a fault.
type finding struct {
	core.Connector
	find func(ctx context.Context, conn core.Connector, number string) ([]core.Account, error)
}

func (f finding) FindStudent(ctx context.Context, number string) ([]core.Account, error) {
	return f.find(ctx, f.Connector, number)
}

func TestSuiteChecksTheSearch(t *testing.T) {
	search := func(matches func(a core.Account, number string) bool) func(context.Context, core.Connector, string) ([]core.Account, error) {
		return func(ctx context.Context, conn core.Connector, number string) ([]core.Account, error) {
			list, err := conn.List(ctx)
			return slices.DeleteFunc(list, func(a core.Account) bool { return !matches(a, number) }), err
		}
	}
	exact := search(func(a core.Account, number string) bool { return a.StudentNumber == number })
	for name, find := range map[string]func(context.Context, core.Connector, string) ([]core.Account, error){
		"":                      exact,
		"ignores letter case":   search(func(a core.Account, number string) bool { return strings.EqualFold(a.StudentNumber, number) }),
		"matches the beginning": search(func(a core.Account, number string) bool { return strings.HasPrefix(a.StudentNumber, number) }),
		"finds nothing":         search(func(core.Account, string) bool { return false }),
		"hides what is off":     search(func(a core.Account, number string) bool { return a.Enabled && a.StudentNumber == number }),
		"leaves out the groups": func(ctx context.Context, conn core.Connector, number string) ([]core.Account, error) {
			list, err := exact(ctx, conn, number)
			for i := range list {
				list[i].Groups = nil
			}
			return list, err
		},
		"returns nil for nobody": func(ctx context.Context, conn core.Connector, number string) ([]core.Account, error) {
			list, err := exact(ctx, conn, number)
			if len(list) == 0 {
				list = nil
			}
			return list, err
		},
	} {
		tg := openMemory(t)
		tg.Connector = finding{tg.Connector, find}
		if err := testFindStudent(t.Context(), tg); (err == nil) != (name == "") {
			t.Errorf("%q: got error %v", name, err)
		}
	}
	tg := openMemory(t)
	tg.Connector = NewFaulty(tg.Connector)
	if err := testFindStudent(t.Context(), tg); !errors.Is(err, errSkipped) {
		t.Errorf("without a search: got %v, want a skip", err)
	}
}
