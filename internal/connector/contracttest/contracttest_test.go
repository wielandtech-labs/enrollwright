// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
		Connector:     dir,
		Prefix:        "ct",
		EmailDomain:   "students.example.org",
		Placements:    [2]string{"/Students/A", "/Students/B"},
		Groups:        [2]string{"group-a", "group-b"},
		Field:         "first_name",
		ManyAccounts:  5,
		CheckPassword: dir.CheckPassword,
		Protected:     []string{"a-1"},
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
	covered := map[string]bool{}
	for _, tt := range tests {
		covered[tt.caughtBy] = true
		t.Run(tt.name, func(t *testing.T) {
			tg := openFile(t)
			tt.broken.Connector = tg.Connector
			tg.Connector = tt.broken
			i := slices.IndexFunc(cases, func(c testCase) bool { return c.name == tt.caughtBy })
			if i < 0 {
				t.Fatalf("no case named %q", tt.caughtBy)
			}
			err := cases[i].run(t.Context(), tg)
			if err == nil || errors.Is(err, errSkipped) {
				t.Fatalf("the suite did not catch it: %v", err)
			}
			t.Logf("caught: %v", err)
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
	tg.CheckPassword, tg.Protected = nil, nil
	for _, run := range []func(context.Context, Target) error{testSetPassword, testProtected} {
		if err := run(t.Context(), tg); !errors.Is(err, errSkipped) {
			t.Errorf("got %v, want a skip", err)
		}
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
