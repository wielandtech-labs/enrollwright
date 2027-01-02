// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/connector/contracttest"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra/graphtest"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	students = "/Students"
	middle   = "/Students/Middle"
	high     = "/Students/High"

	testPassword = "Quiet-Lantern-River-42" // #nosec G101 -- made up
)

// fixture is a tenant with two placement groups and two other groups.
type fixture struct {
	*graphtest.Server
	middle, high, chess, band string // group IDs
	waits                     []time.Duration
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{Server: graphtest.New(t)}
	f.middle = f.AddGroup("Middle students", true, nil)
	f.high = f.AddGroup("High students", true, nil)
	f.chess = f.AddGroup("Chess", true, nil)
	f.band = f.AddGroup("Band", true, nil)
	return f
}

func (f *fixture) options() Options {
	return Options{
		Tenant: graphtest.Tenant, ClientID: graphtest.ClientID, Unit: graphtest.Unit, Certificate: core.NewSecret(f.Secret()),
		Root: students, PlacementGroups: map[string]string{middle: "Middle students", high: "High students"}, HTTP: f.Client(),
	}
}

// open connects without real waiting.
func (f *fixture) open(t *testing.T) *Connector {
	t.Helper()
	d, err := Open(f.options())
	if err != nil {
		t.Fatal(err)
	}
	d.client.wait = func(ctx context.Context, wait time.Duration) error {
		f.waits = append(f.waits, wait)
		return ctx.Err()
	}
	return d
}

// student adds an account that Enrollwright could have made.
func (f *fixture) student(number string, groups ...string) string {
	id := f.AddUser(true, map[string]any{
		"employeeId": number, "mailNickname": "s" + number, "userPrincipalName": "s" + number + "@example.org",
		"displayName": "Student " + number, "department": "Library",
	})
	for _, g := range groups {
		f.AddMember(g, id)
	}
	return id
}

func get(t *testing.T, d core.Reader, id string) core.Account {
	t.Helper()
	a, err := d.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// edits returns one change of each kind that would work on an account in the
// middle school and in Chess.
func edits(a core.Account) []core.Change {
	changes := []core.Change{
		{Kind: core.ChangeUpdate, After: map[string]string{core.FieldKey(core.FieldDepartment): "Science"}},
		{Kind: core.ChangeMove, Before: map[string]string{core.KeyPlacement: middle}, After: map[string]string{core.KeyPlacement: high}},
		{Kind: core.ChangeDisable, After: map[string]string{core.KeyEnabled: "false"}},
		{Kind: core.ChangeEnable, After: map[string]string{core.KeyEnabled: "true"}},
		{Kind: core.ChangeSetPassword, Password: core.NewSecret(testPassword)},
		{Kind: core.ChangeAddGroup, After: map[string]string{core.KeyGroup: "Band"}},
		{Kind: core.ChangeRemoveGroup, Before: map[string]string{core.KeyGroup: "Chess"}},
	}
	for i := range changes {
		changes[i].ID = "change-" + string(changes[i].Kind)
		changes[i].TargetID, changes[i].StudentNumber, changes[i].BaseVersion = a.TargetID, a.StudentNumber, a.Version
	}
	return changes
}

func edit(a core.Account, kind core.ChangeKind) core.Change {
	all := edits(a)
	return all[slices.IndexFunc(all, func(c core.Change) bool { return c.Kind == kind })]
}

func newStudent(number string) core.Change {
	return core.Change{
		ID: "create-" + number, Kind: core.ChangeCreate, StudentNumber: number, Password: core.NewSecret(testPassword),
		After: map[string]string{
			core.KeyStudentNumber: number, core.KeyUsername: "s" + number, core.KeyEmail: "s" + number + "@example.org",
			core.KeyEnabled: "true", core.KeyPlacement: middle, core.FieldKey(core.FieldDisplayName): "Ana Prueba",
		},
	}
}

func TestContract(t *testing.T) {
	open := func(lag int, fail func(calls int) graphtest.Fault) func(*testing.T) contracttest.Target {
		return func(t *testing.T) contracttest.Target {
			f := newFixture(t)
			var more []string
			for i := range 12 {
				more = append(more, fmt.Sprintf("Club %02d", i))
				f.AddGroup(more[i], true, nil)
			}
			synced := f.student("9001")
			f.SetUser(synced, map[string]any{"onPremisesSyncEnabled": true})
			direct, eligible, through := f.student("9002"), f.student("9003"), f.student("9004")
			f.Roles, f.Eligible = []string{direct}, []string{eligible}
			f.AddMember(f.AddGroup("Help desk", true, map[string]any{"isAssignableToRole": true}), through)
			f.Lag, f.SearchLag = lag, lag
			if fail != nil {
				calls := 0
				f.Fail = func(string, string) graphtest.Fault { calls++; return fail(calls) }
			}
			return contracttest.Target{
				Connector: f.open(t), Prefix: "ew", EmailDomain: "example.org", Placements: [2]string{middle, high},
				Groups: [2]string{"Chess", "Band"}, Field: core.FieldDepartment, MoreGroups: more, ManyAccounts: 45,
				CheckPassword: func(_ context.Context, id string, p core.Secret) (bool, error) {
					return f.Password(id) == p.Reveal(), nil
				},
				CheckMustChange: func(_ context.Context, id string) (bool, error) { return f.User(id)["forceChange"] == true, nil },
				SearchMisses:    lag,
				Protected:       []string{synced, direct, eligible, through},
			}
		}
	}
	t.Run("plain", func(t *testing.T) { contracttest.Run(t, open(0, nil)) })
	t.Run("late data", func(t *testing.T) { contracttest.Run(t, open(2, nil)) })
}

func TestNoP2License(t *testing.T) {
	f := newFixture(t)
	f.NoP2 = true
	id := f.student("1001", f.middle)
	d := f.open(t)
	if _, err := d.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := get(t, d, id); a.Privileged {
		t.Error("privileged")
	}
}

// refuseAll expects that no change to an account works, and that nothing was
// sent to change it.
func refuseAll(t *testing.T, f *fixture, d *Connector, id, message string) {
	t.Helper()
	a := get(t, d, id)
	before := f.User(id)
	for _, c := range edits(a) {
		_, err := d.Apply(t.Context(), c)
		if !errors.Is(err, core.ErrRefused) || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: got %v, want ErrRefused with %q", c.Kind, err, message)
		}
	}
	if fmt.Sprint(f.User(id)) != fmt.Sprint(before) || f.Password(id) != "" {
		t.Error("the account changed")
	}
	for _, r := range f.Requests {
		if !strings.HasPrefix(r, "GET ") && !strings.HasSuffix(r, "/$batch") && !strings.HasSuffix(r, "/token") {
			t.Errorf("sent %s", r)
		}
	}
}

func TestSyncedAccountIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle, f.chess)
	f.SetUser(id, map[string]any{"onPremisesSyncEnabled": true})
	d := f.open(t)
	if a := get(t, d, id); !a.ReadOnly {
		t.Error("not read-only")
	}
	refuseAll(t, f, d, id, "only the active_directory target can change it")

	// A create for the same student finds the synced account.
	if _, err := d.Apply(t.Context(), newStudent("1001")); !errors.Is(err, core.ErrRefused) {
		t.Errorf("create: got %v, want ErrRefused", err)
	}
}

func TestAccountWithRoleIsRefused(t *testing.T) {
	for name, give := range map[string]func(*fixture, string){
		"direct":   func(f *fixture, id string) { f.Roles = []string{id} },
		"eligible": func(f *fixture, id string) { f.Eligible = []string{id} },
		"through a group": func(f *fixture, id string) {
			f.AddMember(f.AddGroup("Help desk", false, map[string]any{"isAssignableToRole": true}), id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			id := f.student("1001", f.middle, f.chess)
			d := f.open(t)
			if a := get(t, d, id); a.Privileged {
				t.Fatal("privileged too early")
			}
			give(f, id) // after the connector has read the groups
			if a := get(t, d, id); !a.Privileged {
				t.Error("Get: not privileged")
			}
			refuseAll(t, f, d, id, "admin role")
			list, err := d.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 || !list[0].Privileged {
				t.Error("List: not privileged")
			}
		})
	}
}

func TestAccountOutsideTheUnit(t *testing.T) {
	f := newFixture(t)
	id := f.AddUser(false, map[string]any{"employeeId": "1001", "mailNickname": "teacher", "userPrincipalName": "teacher@example.org",
		"mail": "t@example.org", "proxyAddresses": []string{"SMTP:t@example.org", "smtp:old@example.org", "sip:teacher@example.org"}})
	f.AddMember(f.chess, id)
	d := f.open(t)
	list, err := d.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := get(t, d, id)
	if len(list) != 1 || fmt.Sprint(list[0]) != fmt.Sprint(a) {
		t.Errorf("List has %v, Get has %v", list, a)
	}
	if a.Placement != "" || len(a.Groups) != 0 || !slices.Equal(a.Aliases, []string{"t@example.org", "old@example.org"}) {
		t.Errorf("got %+v", a)
	}
	refuseAll(t, f, d, id, "outside the administrative unit")
}

func TestGroupsThatMustNotChange(t *testing.T) {
	for name, tc := range map[string]struct {
		outside    bool
		twice      bool
		properties map[string]any
		want       string
	}{
		"dynamic":           {properties: map[string]any{"groupTypes": []string{"DynamicMembership"}}, want: "dynamic group"},
		"dynamic team":      {properties: map[string]any{"groupTypes": []string{"Unified", "DynamicMembership"}, "mailEnabled": true}, want: "dynamic group"},
		"synced":            {properties: map[string]any{"onPremisesSyncEnabled": true}, want: "synced from Active Directory"},
		"role-assignable":   {properties: map[string]any{"isAssignableToRole": true}, want: "admin role"},
		"distribution list": {properties: map[string]any{"mailEnabled": true, "securityEnabled": false}, want: "distribution list"},
		"mail-enabled":      {properties: map[string]any{"mailEnabled": true}, want: "mail-enabled security group"},
		"outside the unit":  {outside: true, want: "not in the administrative unit"},
		"same name":         {twice: true, want: "several groups"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			group := f.AddGroup("Grade 7", !tc.outside, tc.properties)
			if tc.twice {
				f.AddGroup("GRADE 7", true, nil)
			}
			id := f.student("1001", f.middle)
			d := f.open(t)
			problems, err := d.CheckGroups(t.Context(), []string{"Chess", "grade 7", "Not there"})
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) != 1 || !strings.Contains(problems["grade 7"], tc.want) {
				t.Errorf("CheckGroups: got %q, want %q", problems, tc.want)
			}
			names, err := d.ListGroups(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, []string{"Band", "Chess"}) {
				t.Errorf("ListGroups: got %q", names)
			}
			for _, kind := range []core.ChangeKind{core.ChangeAddGroup, core.ChangeRemoveGroup} {
				c := edit(get(t, d, id), kind)
				if kind == core.ChangeAddGroup {
					c.After[core.KeyGroup] = "Grade 7"
				} else {
					c.Before[core.KeyGroup] = "Grade 7"
				}
				if _, err := d.Apply(t.Context(), c); !errors.Is(err, core.ErrRefused) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: got %v, want ErrRefused with %q", kind, err, tc.want)
				}
			}
			if len(f.Members(group)) != 0 {
				t.Error("the group changed")
			}
		})
	}
}

func TestPlacementGroupProblems(t *testing.T) {
	f := newFixture(t)
	f.AddGroup("Seniors", true, map[string]any{"groupTypes": []string{"DynamicMembership"}})
	id := f.student("1001", f.middle)
	o := f.options()
	o.PlacementGroups[high], o.PlacementGroups["/Students/Low"] = "Seniors", "Nowhere"
	d, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	problems, err := d.CheckGroups(t.Context(), []string{"middle STUDENTS"})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 3 || !strings.Contains(problems["Seniors"], "dynamic") || !strings.Contains(problems["Nowhere"], "does not exist") ||
		!strings.Contains(problems["middle STUDENTS"], "stands for an OU") {
		t.Errorf("got %q", problems)
	}
	a := get(t, d, id)
	if _, err := d.Apply(t.Context(), edit(a, core.ChangeMove)); !errors.Is(err, core.ErrRefused) {
		t.Errorf("move: got %v", err)
	}
	c := edit(a, core.ChangeRemoveGroup)
	c.Before[core.KeyGroup] = "Middle students"
	if _, err := d.Apply(t.Context(), c); !errors.Is(err, core.ErrRefused) {
		t.Errorf("remove_group: got %v", err)
	}
	if !slices.Equal(f.Members(f.middle), []string{id}) {
		t.Error("the account left its placement group")
	}
}

func TestPlacement(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	for want, id := range map[string]string{
		middle:   f.student("1001", f.middle),
		students: f.student("1002"),
		students + "/(in several placement groups)": f.student("1003", f.middle, f.high),
	} {
		if got := get(t, d, id).Placement; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}

	// With a group for the first managed OU, an account in no group is misplaced.
	o := f.options()
	o.PlacementGroups[students] = "Band"
	r, err := OpenReader(o)
	if err != nil {
		t.Fatal(err)
	}
	if got := get(t, r, f.student("1004")).Placement; got != students+"/(in no placement group)" {
		t.Errorf("got %q", got)
	}
}

// TestCutOffChanges loses the answer to each request of a change in turn, then
// tries again like internal/apply, with the same connector or a new one.
func TestCutOffChanges(t *testing.T) {
	type prepared struct {
		change core.Change
		done   func() bool
	}
	account := func(f *fixture, d *Connector, t *testing.T) core.Account {
		return get(t, d, f.student("1001", f.middle, f.chess))
	}
	for name, tc := range map[string]struct {
		prepare    func(*testing.T, *fixture, *Connector) prepared
		sameOnly   bool // a new connector can't finish it
		afterSteps int
	}{
		"move": {prepare: func(t *testing.T, f *fixture, d *Connector) prepared {
			a := account(f, d, t)
			return prepared{edit(a, core.ChangeMove), func() bool {
				return len(f.Members(f.middle)) == 0 && slices.Equal(f.Members(f.high), []string{a.TargetID})
			}}
		}, afterSteps: 2},
		"set password": {prepare: func(t *testing.T, f *fixture, d *Connector) prepared {
			a := account(f, d, t)
			return prepared{edit(a, core.ChangeSetPassword), func() bool { return f.Password(a.TargetID) == testPassword }}
		}, afterSteps: 1, sameOnly: true},
		"create": {prepare: func(_ *testing.T, f *fixture, _ *Connector) prepared {
			return prepared{newStudent("1001"), func() bool {
				return f.Users() == 1 && len(f.Members(f.middle)) == 1 && slices.Contains(f.Members(graphtest.Unit), f.Members(f.middle)[0])
			}}
		}, afterSteps: 3, sameOnly: true},
	} {
		for step := 1; step <= tc.afterSteps; step++ {
			for _, restart := range []bool{false, true} {
				if restart && tc.sameOnly {
					continue
				}
				t.Run(fmt.Sprintf("%s, step %d, restart %t", name, step, restart), func(t *testing.T) {
					f := newFixture(t)
					d := f.open(t)
					p := tc.prepare(t, f, d)
					writes := 0
					f.Fail = func(method, _ string) graphtest.Fault {
						last := f.Requests[len(f.Requests)-1]
						if method != http.MethodGet && !strings.HasSuffix(last, "$batch") && !strings.HasSuffix(last, "/token") {
							writes++
							return graphtest.Fault{LoseAnswer: writes == step}
						}
						return graphtest.Fault{}
					}
					_, err := d.Apply(t.Context(), p.change)
					if _, ok := errors.AsType[*core.RetryableError](err); !ok {
						t.Fatalf("got %v, want a RetryableError", err)
					}
					if restart {
						d = f.open(t)
					}
					res, err := d.Apply(t.Context(), p.change)
					if err != nil {
						t.Fatalf("second try: %v", err)
					}
					if !p.done() {
						t.Error("the change is not complete")
					}
					if a := get(t, d, res.TargetID); a.Version != res.Version {
						t.Errorf("the account has version %q, and the result %q", a.Version, res.Version)
					}
				})
			}
		}
	}
}

// A new connector doesn't know the change, so an account that isn't in the unit
// yet could belong to someone else.
func TestCutOffCreateAfterRestart(t *testing.T) {
	f := newFixture(t)
	f.Fail = func(_, path string) graphtest.Fault {
		if strings.HasSuffix(path, "/members/$ref") {
			return graphtest.Fault{Status: http.StatusServiceUnavailable}
		}
		return graphtest.Fault{}
	}
	if _, err := f.open(t).Apply(t.Context(), newStudent("1001")); err == nil {
		t.Fatal("no error")
	}
	f.Fail = nil
	if _, err := f.open(t).Apply(t.Context(), newStudent("1001")); !errors.Is(err, core.ErrStaleVersion) {
		t.Errorf("got %v, want ErrStaleVersion", err)
	}
	if f.Users() != 1 || len(f.Members(graphtest.Unit)) != 4 { // the four groups
		t.Error("something changed")
	}
}

func TestCreateRefusesTakenNames(t *testing.T) {
	for name, properties := range map[string]map[string]any{
		"the email address is taken": {"userPrincipalName": "S1001@example.org", "employeeId": "2"},
		"the username is taken":      {"mailNickname": "s1001", "userPrincipalName": "x@example.org"},
		"a different account":        {"employeeId": "1001", "mailNickname": "ana", "userPrincipalName": "ana@example.org"},
	} {
		f := newFixture(t)
		f.AddUser(true, properties)
		if _, err := f.open(t).Apply(t.Context(), newStudent("1001")); !errors.Is(err, core.ErrStaleVersion) || !strings.Contains(err.Error(), name) {
			t.Errorf("got %v, want %q", err, name)
		}
		if f.Users() != 1 {
			t.Errorf("%s: made another account", name)
		}
	}
}

func TestLongStudentNumber(t *testing.T) {
	f := newFixture(t)
	const number = "12345678901234567"
	if _, err := f.open(t).Apply(t.Context(), newStudent(number)); err == nil || !strings.Contains(err.Error(), "more than 16 characters") {
		t.Errorf("got %v", err)
	}
	if f.Users() != 0 {
		t.Error("made an account")
	}
}

func TestPasswordChangedByStudent(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle, f.chess)
	d := f.open(t)
	a := get(t, d, id)
	f.ChangePassword(id, "their own choice")

	// It must not be overwritten with a planned one, but a move still works.
	if _, err := d.Apply(t.Context(), edit(a, core.ChangeSetPassword)); !errors.Is(err, core.ErrStaleVersion) {
		t.Errorf("set_password: got %v, want ErrStaleVersion", err)
	}
	if _, err := d.Apply(t.Context(), edit(a, core.ChangeMove)); err != nil {
		t.Errorf("move: %v", err)
	}
	if f.Password(id) != "their own choice" {
		t.Error("the password was overwritten")
	}
}

func TestClearField(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle)
	d := f.open(t)
	c := edit(get(t, d, id), core.ChangeUpdate)
	c.After = map[string]string{core.FieldKey(core.FieldDepartment): ""}
	if _, err := d.Apply(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if value, there := f.User(id)["department"]; value != nil || !there {
		t.Errorf("got %v, want null", value)
	}
}

func TestReadsWaitAndChangesReport(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle, f.chess)
	busy := 2
	f.Fail = func(method, path string) graphtest.Fault {
		if busy > 0 && strings.HasPrefix(path, "/users/") {
			busy--
			return graphtest.Fault{Status: http.StatusTooManyRequests, RetryAfter: "17", Code: "TooManyRequests"}
		}
		return graphtest.Fault{}
	}
	d := f.open(t)
	a := get(t, d, id)
	if !slices.Contains(f.waits, 17*time.Second) {
		t.Errorf("waited %v, want 17s", f.waits)
	}
	if _, err := d.List(t.Context()); err != nil {
		t.Fatal(err)
	}

	f.Fail = func(method, _ string) graphtest.Fault {
		if method == http.MethodPatch {
			return graphtest.Fault{Status: http.StatusTooManyRequests, RetryAfter: "17"}
		}
		return graphtest.Fault{}
	}
	f.waits = nil
	_, err := d.Apply(t.Context(), edit(a, core.ChangeDisable))
	if e, ok := errors.AsType[*core.RetryableError](err); !ok || e.After != 17*time.Second || len(f.waits) != 0 {
		t.Errorf("got %v after waiting %v, want a RetryableError with 17s", err, f.waits)
	}
}

func TestReadGivesUp(t *testing.T) {
	f := newFixture(t)
	f.Fail = func(string, string) graphtest.Fault { return graphtest.Fault{Status: http.StatusServiceUnavailable} }
	if _, err := f.open(t).List(t.Context()); err == nil {
		t.Error("no error")
	}
	if len(f.waits) != maxReads-1 {
		t.Errorf("waited %v", f.waits)
	}
}

func TestSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if err := sleep(t.Context(), time.Minute); err != nil || time.Since(start) != time.Minute {
			t.Errorf("got %v after %v", err, time.Since(start))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := sleep(ctx, time.Minute); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
	})
}

func TestTokenIsRenewed(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle)
	d := f.open(t)
	get(t, d, id)
	signIns := func() int {
		n := 0
		for _, r := range f.Requests {
			if strings.HasSuffix(r, "/token") {
				n++
			}
		}
		return n
	}
	f.RevokeTokens()
	get(t, d, id)
	if signIns() != 2 {
		t.Errorf("signed in %d times, want 2", signIns())
	}
	d.client.auth.now = func() time.Time { return time.Now().Add(56 * time.Minute) }
	get(t, d, id)
	if signIns() != 3 {
		t.Errorf("signed in %d times, want 3", signIns())
	}
}

// secretsIn returns what must never be in an error.
func secretsIn(text string) string {
	for _, secret := range []string{testPassword, "token-", "PRIVATE KEY", "Ana Prueba"} {
		if strings.Contains(text, secret) {
			return secret
		}
	}
	return ""
}

func TestErrorsHaveNoSecrets(t *testing.T) {
	const short = "Ab1-xy" // the fake refuses it, and repeats it in the message
	f := newFixture(t)
	d := f.open(t)
	c := newStudent("1001")
	c.Password = core.NewSecret(short)
	_, err := d.Apply(t.Context(), c)
	if err == nil || strings.Contains(err.Error(), short) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("got %v", err)
	}
	for _, status := range []int{400, 401, 403, 404, 409, 429, 500, 503} {
		f.Fail = func(method, path string) graphtest.Fault {
			if method == http.MethodPost && path == "/users" {
				return graphtest.Fault{Status: status, Code: "Failed"}
			}
			return graphtest.Fault{}
		}
		_, err := d.Apply(t.Context(), newStudent("1002"))
		if err == nil {
			t.Fatalf("%d: no error", status)
		}
		for _, text := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
			if found := secretsIn(text); found != "" {
				t.Errorf("%d: the error has %q", status, found)
			}
		}
	}
}

func TestSignInProblems(t *testing.T) {
	other, _ := graphtest.Certificate(t, time.Now().Add(time.Hour))
	expired, _ := graphtest.Certificate(t, time.Now().Add(-time.Hour))
	f := newFixture(t)
	good := f.Secret()
	cert, key, _ := strings.Cut(good, "-----BEGIN PRIVATE KEY-----")
	_, otherKey, _ := strings.Cut(other, "-----BEGIN PRIVATE KEY-----")
	key, otherKey = "-----BEGIN PRIVATE KEY-----"+key, "-----BEGIN PRIVATE KEY-----"+otherKey
	for name, tc := range map[string]struct {
		pem  string
		want string
	}{
		"empty":        {"", "both as PEM text"},
		"no key":       {cert, "both as PEM text"},
		"no cert":      {key, "both as PEM text"},
		"wrong key":    {cert + otherKey, "does not belong"},
		"damaged":      {"-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", "damaged"},
		"password":     {cert + "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n", "store it without one"},
		"expired":      {expired, "expired on"},
		"not the apps": {other, "AADSTS700027: the stored certificate"},
	} {
		t.Run(name, func(t *testing.T) {
			o := f.options()
			o.Certificate = core.NewSecret(tc.pem)
			r, err := OpenReader(o)
			if err == nil {
				_, err = r.List(t.Context())
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || secretsIn(err.Error()) != "" {
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestReaderCannotWrite(t *testing.T) {
	r, err := OpenReader(newFixture(t).options())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := any(r).(core.Connector); ok {
		t.Error("the reader can apply changes")
	}
	if !strings.Contains(r.Name(), graphtest.Tenant) {
		t.Errorf("the name %q has no tenant", r.Name())
	}
}

func TestNextLinkToAnotherServer(t *testing.T) {
	f := newFixture(t)
	d := f.open(t)
	for _, address := range []string{"https://example.org/v1.0/users", "https://graph.microsoft.com.example.org/v1.0/", "http://graph.microsoft.com/v1.0/users"} {
		if err := d.client.read(t.Context(), address, nil); err == nil || !strings.Contains(err.Error(), "another server") {
			t.Errorf("%s: got %v", address, err)
		}
	}
	if len(f.Requests) != 0 {
		t.Errorf("sent %v", f.Requests)
	}
}

func TestCheck(t *testing.T) {
	const wide = "in the whole tenant, staff included"
	without := func(name string) func(*fixture) {
		return func(f *fixture) {
			f.Permissions = slices.DeleteFunc(f.Permissions, func(p string) bool { return p == name })
		}
	}
	for name, tc := range map[string]struct {
		change  func(*fixture)
		problem string // the only one, or empty
		note    string
	}{
		"ready":                    {note: "ok The User Administrator role on the administrative unit"},
		"valid until":              {note: "it is valid until"},
		"no directory permission":  {change: without("Directory.Read.All"), problem: "Directory.Read.All"},
		"no eligibility":           {change: without("RoleEligibilitySchedule.Read.Directory"), problem: "RoleEligibilitySchedule.Read.Directory needed to notice admins"},
		"can't create":             {change: without("User.Create"), note: "note User.Create the app doesn't have it, so it can't create accounts"},
		"no role for passwords":    {change: func(f *fixture) { f.RoleScope = "" }, problem: "to reset passwords"},
		"role on another unit":     {change: func(f *fixture) { f.RoleScope = "/administrativeUnits/other" }, problem: "User Administrator role on the administrative unit"},
		"role in the whole tenant": {change: func(f *fixture) { f.RoleScope = "/" }, note: wide},
		"wide permission":          {change: func(f *fixture) { f.Permissions = append(f.Permissions, "GroupMember.ReadWrite.All") }, note: wide},
		"dynamic unit":             {change: func(f *fixture) { f.UnitProperties = map[string]any{"membershipType": "Dynamic"} }, problem: "dynamic membership"},
		"hidden members":           {change: func(f *fixture) { f.UnitProperties = map[string]any{"visibility": "HiddenMembership"} }, problem: "hides its members"},
		"placement group": {change: func(f *fixture) {
			f.AddGroup("high students", true, nil)
		}, problem: `The placement group "High students" it can't be used: several groups`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.student("1001", f.middle)
			if tc.change != nil {
				tc.change(f)
			}
			r, err := OpenReader(f.options())
			if err != nil {
				t.Fatal(err)
			}
			checks, err := r.Check(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var notes, problems []string
			for _, c := range checks {
				if c.State == connector.CheckMissing {
					problems = append(problems, c.Permission+" "+c.Detail)
				} else {
					notes = append(notes, string(c.State)+" "+c.Permission+" "+c.Detail)
				}
			}
			if tc.problem == "" && len(problems) > 0 || tc.problem != "" && (len(problems) != 1 || !strings.Contains(problems[0], tc.problem)) {
				t.Errorf("problems: got %q, want %q", problems, tc.problem)
			}
			if !strings.Contains(strings.Join(notes, "\n"), tc.note) {
				t.Errorf("notes: got %q, want %q", notes, tc.note)
			}
			for _, r := range f.Requests {
				if !strings.HasPrefix(r, "GET ") && !strings.HasSuffix(r, "/$batch") && !strings.HasSuffix(r, "/token") {
					t.Errorf("sent %s", r)
				}
			}
		})
	}
}

func TestMissingUnit(t *testing.T) {
	f := newFixture(t)
	o := f.options()
	o.Unit = "aaaaaaaa-0000-4000-8000-00000000dead"
	r, err := OpenReader(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.List(t.Context()); err == nil || !strings.Contains(err.Error(), "entra.administrative_unit does not exist") {
		t.Errorf("got %v", err)
	}
	checks, err := r.Check(t.Context())
	isMissing := func(c connector.Check) bool {
		return c.State == connector.CheckMissing && strings.Contains(c.Detail, "does not exist")
	}
	if err != nil || !slices.ContainsFunc(checks, isMissing) {
		t.Errorf("got %v and %v", checks, err)
	}
}

func TestChangesThatMakeNoSense(t *testing.T) {
	f := newFixture(t)
	id := f.student("1001", f.middle, f.chess)
	d := f.open(t)
	a := get(t, d, id)
	f.Requests = nil
	for name, change := range map[string]func() core.Change{
		"no student number": func() core.Change { c := edit(a, core.ChangeDisable); c.StudentNumber = ""; return c },
		"a password on a move": func() core.Change {
			c := edit(a, core.ChangeMove)
			c.Password = core.NewSecret(testPassword)
			return c
		},
		"no password":        func() core.Change { c := newStudent("1"); c.Password = core.Secret{}; return c },
		"a second value":     func() core.Change { c := edit(a, core.ChangeMove); c.After[core.KeyEnabled] = "false"; return c },
		"an unknown field":   func() core.Change { c := edit(a, core.ChangeUpdate); c.After["field.is_admin"] = "x"; return c },
		"nothing to update":  func() core.Change { c := edit(a, core.ChangeUpdate); c.After = nil; return c },
		"an empty email":     func() core.Change { c := edit(a, core.ChangeUpdate); c.After[core.KeyEmail] = ""; return c },
		"a line break":       func() core.Change { c := edit(a, core.ChangeUpdate); c.After[core.KeyEmail] = "a\n"; return c },
		"disable to enable":  func() core.Change { c := edit(a, core.ChangeDisable); c.After[core.KeyEnabled] = "true"; return c },
		"two students":       func() core.Change { c := newStudent("1"); c.StudentNumber = "2"; return c },
		"need not change":    func() core.Change { c := newStudent("1"); c.After[core.KeyMustChangePassword] = "false"; return c },
		"create_ou":          func() core.Change { return core.Change{Kind: core.ChangeCreateOU, StudentNumber: "1"} },
		"remove with values": func() core.Change { c := edit(a, core.ChangeRemoveGroup); c.After = c.Before; return c },
	} {
		if _, err := d.Apply(t.Context(), change()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if len(f.Requests) != 0 {
		t.Errorf("sent %q", f.Requests)
	}
	other := edit(a, core.ChangeDisable)
	other.StudentNumber = "2002"
	if _, err := d.Apply(t.Context(), other); !errors.Is(err, core.ErrRefused) {
		t.Errorf("another student's account: got %v", err)
	}
}

func TestLink(t *testing.T) {
	f := newFixture(t)
	unlinked := func(inUnit bool, name string) string {
		return f.AddUser(inUnit, map[string]any{"mailNickname": name, "userPrincipalName": name + "@example.org", "displayName": name})
	}
	id, outside := unlinked(true, "ana"), unlinked(false, "staff")
	d := f.open(t)
	before := get(t, d, id)
	link := func(a core.Account, number string) error {
		_, err := d.Apply(t.Context(), core.Change{
			ID: "link-" + number, Kind: core.ChangeUpdate, StudentNumber: number, TargetID: a.TargetID, BaseVersion: a.Version,
			After: map[string]string{core.KeyStudentNumber: number},
		})
		return err
	}
	for range 2 { // the second time, it is there already
		if err := link(before, "001002"); err != nil {
			t.Fatal(err)
		}
	}
	after := get(t, d, id)
	if after.StudentNumber != "001002" || after.Email != before.Email || after.Username != before.Username || after.Placement != before.Placement {
		t.Errorf("before %+v, after %+v", before, after)
	}
	if err := link(after, "001003"); !errors.Is(err, core.ErrRefused) {
		t.Errorf("another student's account: got %v", err)
	}
	if err := link(get(t, d, outside), "001004"); !errors.Is(err, core.ErrRefused) || f.User(outside)["employeeId"] != nil {
		t.Errorf("an account outside the unit: got %v", err)
	}
}

func TestExtensionAttribute(t *testing.T) {
	f := newFixture(t)
	add := func(name string, attributes map[string]any) string {
		return f.AddUser(true, map[string]any{"mailNickname": name, "userPrincipalName": name + "@example.org", "onPremisesExtensionAttributes": attributes})
	}
	one := add("one", map[string]any{"extensionAttribute1": "5", "extensionAttribute3": "0012"})
	add("two", map[string]any{"extensionAttribute1": "6", "extensionAttribute3": nil})
	add("three", nil)
	d := f.open(t)
	if _, err := d.List(t.Context()); err != nil || len(d.OtherNumbers()) != 0 {
		t.Errorf("not asked for: %v, %v", d.OtherNumbers(), err)
	}
	d.options.NumberFrom = "extensionAttribute3"
	if _, err := d.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := d.OtherNumbers(); len(got) != 1 || got[one] != "0012" {
		t.Errorf("got %v", got)
	}
}

func TestFindStudentReadsNobodyElse(t *testing.T) {
	f := newFixture(t)
	one := f.student("1001", f.middle, f.chess)
	two, outside := f.student("1002"), f.AddUser(false, map[string]any{"employeeId": "1002", "mailNickname": "x", "userPrincipalName": "x@example.org"})
	lower, upper := f.student("a1"), f.student("A1")
	for i := range 20 { // several pages
		f.student(fmt.Sprint(2000 + i))
	}
	d := f.open(t)
	for number, want := range map[string][]string{"1001": {one}, "1002": {two, outside}, "a1": {lower}, "A1": {upper}, "77": {}} {
		found, err := d.FindStudent(t.Context(), number)
		if err != nil || found == nil || len(found) != len(want) {
			t.Fatalf("student %s: %d accounts, %v", number, len(found), err)
		}
		for i, a := range found {
			if a.TargetID != want[i] || fmt.Sprint(a) != fmt.Sprint(get(t, d, want[i])) {
				t.Errorf("student %s: got %+v", number, a)
			}
		}
	}

	d, f.Reads = f.open(t), nil // it has read nothing yet, as in a reset
	found, err := d.FindStudent(t.Context(), "1001")
	if err != nil {
		t.Fatal(err)
	}
	if found[0].Placement != middle || !slices.Equal(found[0].Groups, []string{"Chess"}) {
		t.Errorf("got %+v", found[0])
	}
	if _, err := d.Apply(t.Context(), edit(found[0], core.ChangeSetPassword)); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Reads {
		path, query, _ := strings.Cut(r, "?")
		switch {
		case strings.HasPrefix(path, "/users/"+one), path == "/groups", strings.HasSuffix(path, "/members/microsoft.graph.group"):
		case path == "/users" && strings.Contains(query, "employeeId+eq+%271001%27"):
		case strings.HasPrefix(path, "/roleManagement/") && strings.Contains(query, one):
		default:
			t.Errorf("read %s", r)
		}
	}
	if f.Password(one) != testPassword {
		t.Error("the password was not set")
	}
}

func TestAnswersAreCounted(t *testing.T) {
	f := newFixture(t)
	for i := range 3 {
		f.student(fmt.Sprintf("100%d", i), f.middle)
	}
	counts := map[connector.Answer]int{}
	o := f.options()
	o.Count = func(a connector.Answer) { counts[a]++ }
	d, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	d.client.wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	want := func(when string, a connector.Answer, n int) {
		t.Helper()
		if counts[a] != n {
			t.Errorf("%s: %v, want %d %s", when, counts, n, a)
		}
	}
	if _, err := d.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	want("a list", connector.AnswerThrottled, 0)
	want("a list", connector.AnswerFailed, 0)
	if counts[connector.AnswerOK] == 0 {
		t.Error("a list counted nothing")
	}

	// Two of the requests in one batch are throttled. The batch itself has status 200.
	clear(counts)
	busy, paths := 2, []string{"/groups/" + f.middle, "/groups/" + f.high, "/groups/" + f.chess}
	f.Fail = func(_, path string) graphtest.Fault {
		if busy > 0 && strings.HasPrefix(path, "/groups/") {
			busy--
			return graphtest.Fault{Status: http.StatusTooManyRequests, RetryAfter: "1"}
		}
		return graphtest.Fault{}
	}
	if _, err := d.client.batch(t.Context(), paths...); err != nil {
		t.Fatal(err)
	}
	want("a batch", connector.AnswerThrottled, 2)
	want("a batch", connector.AnswerOK, 3)
	want("a batch", connector.AnswerFailed, 0)

	// The whole batch is throttled, then Graph has no answer, then it fails.
	clear(counts)
	faults := []graphtest.Fault{{Status: http.StatusTooManyRequests}, {LoseAnswer: true}, {Status: http.StatusBadGateway}}
	f.Fail = func(_, path string) graphtest.Fault {
		if path == batchPath && len(faults) > 0 {
			fault := faults[0]
			faults = faults[1:]
			return fault
		}
		return graphtest.Fault{}
	}
	if _, err := d.client.batch(t.Context(), paths...); err != nil {
		t.Fatal(err)
	}
	want("a refused batch", connector.AnswerThrottled, 1)
	want("a refused batch", connector.AnswerFailed, 2)
	want("a refused batch", connector.AnswerOK, 3)

	clear(counts)
	if _, err := d.Get(t.Context(), "00000000-0000-4000-8000-00000000dead"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	want("a missing account", connector.AnswerFailed, 0)
}
