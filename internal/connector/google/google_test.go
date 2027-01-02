// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	admin "google.golang.org/api/admin/directory/v1"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/connector/contracttest"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) contracttest.Target {
		t.Parallel()
		f := newFake(t)
		superAdmin := f.addUser("super@example.org", object{"isAdmin": true, "externalIds": studentID("ct0000")})
		delegated := f.addUser("helpdesk@example.org", object{"isDelegatedAdmin": true})
		guest := f.addUser("guest@example.org", object{"isGuestUser": true})
		return contracttest.Target{
			Connector: f.directory(), Prefix: "ct", EmailDomain: "students.example.org",
			Placements: [2]string{"/Students/A", "/Students/B"}, Groups: [2]string{"group-a", "group-b"},
			MoreGroups: []string{"group-c", "group-d", "group-e"}, NewOUs: [2]string{"/Students/New", "/Students/New/Grade 9"},
			Field: core.FieldDepartment, NewFields: map[string]string{core.FieldFirstName: "Test", core.FieldLastName: "Student"},
			ManyAccounts: 2*f.pageSize + 1, PasswordHidden: true, Protected: []string{superAdmin, delegated, guest},
			CheckPassword: func(_ context.Context, id string, password core.Secret) (bool, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.users[id]["password"] == password.Reveal(), nil
			},
			CheckMustChange: func(_ context.Context, id string) (bool, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.users[id]["changePasswordAtNextLogin"] == true, nil
			},
		}
	})
}

func newStudent(number string) core.Change {
	return core.Change{
		ID: "create-" + number, Kind: core.ChangeCreate, StudentNumber: number,
		After: map[string]string{
			core.KeyStudentNumber: number, core.KeyUsername: "30atest", core.KeyEmail: "ana.test@students.example.org",
			core.KeyEnabled: "true", core.KeyPlacement: "/Students/A",
			core.FieldKey(core.FieldFirstName): "Ana", core.FieldKey(core.FieldLastName): "Test", core.FieldKey(core.FieldDisplayName): "Ana Test",
		},
		Password: core.NewSecret("Quiet-Maple-Lantern-41"),
	}
}

func edited(kind core.ChangeKind, acct core.Account, key, value string) core.Change {
	c := core.Change{ID: "edit", Kind: kind, StudentNumber: acct.StudentNumber, TargetID: acct.TargetID, BaseVersion: acct.Version}
	if key != "" {
		c.After = map[string]string{key: value}
	}
	return c
}

func mustGet(t *testing.T, r core.Reader, id string) core.Account {
	t.Helper()
	acct, err := r.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

// Each sign-in must ask for these scopes and no others. docs/google-setup.md has
// to list every one.
func TestScopes(t *testing.T) {
	const prefix = "https://www.googleapis.com/auth/"
	guide, err := os.ReadFile("../../../docs/google-setup.md")
	if err != nil {
		t.Fatal(err)
	}
	f := newFake(t)
	for _, tc := range []struct {
		reader core.Reader
		want   []string
	}{
		{f.reader(), []string{"admin.directory.user.readonly", "admin.directory.orgunit.readonly", "admin.directory.group.readonly"}},
		{f.directory(), []string{"admin.directory.user", "admin.directory.orgunit", "admin.directory.group.readonly", "admin.directory.group.member"}},
	} {
		if _, err := tc.reader.List(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := tc.reader.(core.OULister).ListOUs(t.Context()); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, scope := range f.scopes {
			got = append(got, strings.TrimPrefix(scope, prefix))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("scopes %q, want %q", got, tc.want)
		}
		for _, scope := range got {
			if !strings.Contains(string(guide), "`"+scope+"`") {
				t.Errorf("the setup guide doesn't list %s", scope)
			}
		}
	}
	if _, writes := any(f.reader()).(core.Connector); writes {
		t.Error("the reader can write")
	}
}

func TestKeyFile(t *testing.T) {
	f := newFake(t)
	change := func(key string, value any) core.Secret {
		var file object
		if err := json.Unmarshal([]byte(f.key.Reveal()), &file); err != nil {
			t.Fatal(err)
		}
		file[key] = value
		data, _ := json.Marshal(file)
		return core.NewSecret(string(data))
	}
	for name, key := range map[string]core.Secret{
		"empty": {}, "not JSON": core.NewSecret("hunter2"), "a person's credential": change("type", "authorized_user"),
		"an outside credential": change("type", "external_account"), "no private key": change("private_key", ""),
		"another token address": f.key,
	} {
		_, err := Open(Options{CustomerID: customer, Key: key})
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the error repeats the key: %v", name, err)
		}
	}
	if _, err := Open(Options{CustomerID: customer, Key: change("token_uri", tokenURLs[0])}); err != nil {
		t.Error(err)
	}
}

// Google's client logs every request body if this variable is set.
func TestPasswordIsNeverLogged(t *testing.T) {
	t.Setenv("GOOGLE_SDK_GO_LOGGING_LEVEL", "debug")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, logger := os.Stdout, os.Stderr, slog.Default()
	os.Stdout, os.Stderr = w, w
	slog.SetDefault(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug})))
	output := make(chan []byte)
	go func() {
		data, _ := io.ReadAll(r)
		output <- data
	}()

	f := newFake(t)
	d := f.directory()
	c := newStudent("001001")
	res, createErr := d.Apply(t.Context(), c)
	set := core.Change{Kind: core.ChangeSetPassword, StudentNumber: "001001", TargetID: res.TargetID, BaseVersion: res.Version, Password: core.NewSecret("Brave-Copper-Kettle-87")}
	_, setErr := d.Apply(t.Context(), set)
	f.before = func(w http.ResponseWriter, _ *http.Request) bool {
		refuse(w, 400, "invalid", "Invalid Password")
		return true
	}
	_, failed := d.Apply(t.Context(), set)

	os.Stdout, os.Stderr = stdout, stderr
	slog.SetDefault(logger)
	_ = w.Close()
	logged := <-output
	if createErr != nil || setErr != nil || failed == nil {
		t.Fatal(createErr, setErr, failed)
	}
	for _, password := range []string{c.Password.Reveal(), set.Password.Reveal()} {
		if bytes.Contains(logged, []byte(password)) || strings.Contains(failed.Error(), password) {
			t.Error("a password was logged")
		}
		if !strings.Contains(strings.Join(f.bodies, "\n"), password) {
			t.Error("the password was never sent, so this test shows nothing")
		}
	}
	if len(logged) > 0 {
		t.Errorf("something was logged: %s", logged)
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		status    int
		reason    string
		message   string
		retryable bool
	}{
		{403, "userRateLimitExceeded", "", true},
		{403, "rateLimitExceeded", "", true},
		{403, "quotaExceeded", "", true},
		{403, "forbidden", "Not Authorized to access this resource/api", false},
		{403, "insufficientPermissions", "", false},
		{403, "accessNotConfigured", "", false},
		{403, "dailyLimitExceeded", "", false},
		{429, "rateLimitExceeded", "", true},
		{500, "backendError", "", true},
		{503, "backendError", "", true},
		{400, "invalid", "", false},
		{412, "conditionNotMet", "User creation is not complete.", true},
		{412, "conditionNotMet", "", false},
	} {
		f := newFake(t)
		id := f.addUser("a@students.example.org", object{"externalIds": studentID("1")})
		d := f.directory()
		acct := mustGet(t, d, id)
		f.before = func(w http.ResponseWriter, req *http.Request) bool {
			if req.Method != http.MethodPut {
				return false
			}
			w.Header().Set("Retry-After", "7")
			refuse(w, tc.status, tc.reason, tc.message)
			return true
		}
		_, err := d.Apply(t.Context(), edited(core.ChangeMove, acct, core.KeyPlacement, "/Students/B"))
		again, retryable := errors.AsType[*core.RetryableError](err)
		if err == nil || retryable != tc.retryable {
			t.Errorf("%d %s %q: retryable %t, want %t: %v", tc.status, tc.reason, tc.message, retryable, tc.retryable, err)
		}
		if retryable && again.After != 7*time.Second {
			t.Errorf("%d %s: asks to wait %s", tc.status, tc.reason, again.After)
		}
	}

	f := newFake(t)
	r := f.reader()
	f.server.Close()
	if _, err := r.Get(t.Context(), "1"); err == nil {
		t.Error("no error without a server")
	} else if _, ok := errors.AsType[*core.RetryableError](err); !ok {
		t.Errorf("no answer is not retryable: %v", err)
	}
}

// One failed page must not mean reading everything again.
func TestListTriesAgain(t *testing.T) {
	f := newFake(t)
	for _, name := range []string{"a", "b", "c", "d"} {
		f.addUser(name+"@students.example.org", nil)
	}
	failed := map[string]bool{}
	f.before = func(w http.ResponseWriter, req *http.Request) bool {
		if url := req.URL.String(); strings.Contains(url, "pageToken=3") && !failed[url] {
			failed[url] = true
			refuse(w, 503, "backendError", "")
			return true
		}
		return false
	}
	list, err := f.reader().List(t.Context())
	if err != nil || len(list) != 4 || len(failed) != 2 { // a page of users and one of groups
		t.Errorf("%d accounts after %d failures: %v", len(list), len(failed), err)
	}
}

func TestAccount(t *testing.T) {
	f := newFake(t)
	outside := f.addGroup("chess@clubs.example.org")
	id := f.addUser("Ana@students.example.org", object{
		"aliases": []any{"old@students.example.org"}, "nonEditableAliases": []any{"ana@test-google-a.com"},
		"externalIds":   append(studentID("001001"), object{"type": "organization", "value": "77"}),
		"organizations": []any{object{"department": "Not this one"}, object{"primary": true, "department": "High", "title": "Student", "location": "Room 1", "name": "District"}},
	})
	f.members[outside] = []string{id}
	acct := mustGet(t, f.reader(), id)
	if acct.StudentNumber != "001001" || acct.Username != "Ana" || !slices.Equal(acct.Groups, []string{"chess@clubs.example.org"}) ||
		!slices.Equal(acct.Aliases, []string{"old@students.example.org", "ana@test-google-a.com"}) {
		t.Errorf("%+v", acct)
	}
	for field, want := range map[string]string{
		core.FieldFirstName: "Test", core.FieldLastName: "Person", core.FieldDisplayName: "Test Person",
		core.FieldDepartment: "High", core.FieldTitle: "Student", core.FieldOffice: "Room 1", core.FieldCompany: "District",
	} {
		if acct.Fields[field] != want {
			t.Errorf("%s is %q, want %q", field, acct.Fields[field], want)
		}
	}

	archived := f.addUser("b@students.example.org", object{"archived": true, "externalIds": studentID("2")})
	two := f.addUser("c@students.example.org", object{"externalIds": append(studentID("3"), studentID("4")...)})
	d := f.directory()
	for _, id := range []string{archived, two} {
		acct := mustGet(t, d, id)
		acct.Enabled = false
		if _, err := d.Apply(t.Context(), edited(core.ChangeEnable, acct, core.KeyEnabled, "true")); !errors.Is(err, core.ErrRefused) {
			t.Errorf("enable %s: %v", acct.Email, err)
		}
	}
	if mustGet(t, d, archived).Enabled {
		t.Error("an archived account counts as on")
	}

	// Without the rights of an admin, Google leaves out the admin flags too.
	delete(f.users[id], "orgUnitPath")
	if _, err := f.reader().List(t.Context()); err == nil {
		t.Error("a reduced view of an account is accepted")
	}
}

// A list is replaced whole, so what others stored must be sent back.
func TestUpdateKeepsTheRest(t *testing.T) {
	f := newFake(t)
	id := f.addUser("ana@students.example.org", object{
		"externalIds":   append(studentID("001001"), object{"type": "organization", "value": "77"}),
		"organizations": []any{object{"primary": true, "department": "High", "title": "Student", "costCenter": "9"}, object{"name": "Band"}},
		"recoveryEmail": "parent@example.org",
	})
	d := f.directory()
	c := edited(core.ChangeUpdate, mustGet(t, d, id), core.KeyEmail, "new@students.example.org")
	c.After[core.FieldKey(core.FieldTitle)] = ""
	c.After[core.FieldKey(core.FieldLastName)] = "New"
	res, err := d.Apply(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	acct := mustGet(t, d, id)
	if acct.Username != "ana" || acct.Email != "new@students.example.org" || acct.Version != res.Version {
		t.Errorf("%+v, want version %s", acct, res.Version)
	}
	got, _ := json.Marshal([]any{f.users[id]["externalIds"], f.users[id]["organizations"], f.users[id]["recoveryEmail"], f.users[id]["name"]})
	for _, want := range []string{
		`{"type":"organization","value":"77"}`, `{"costCenter":"9","department":"High","primary":true},{"name":"Band"}`,
		`"parent@example.org"`, `"familyName":"New"`, `"givenName":"Test"`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("%s is missing from %s", want, got)
		}
	}

	// A disable must send nothing but the switch, and never touch archived.
	f.bodies = nil
	if _, err := d.Apply(t.Context(), edited(core.ChangeDisable, acct, core.KeyEnabled, "false")); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(f.bodies[len(f.bodies)-1]); got != `{"suspended":true}` {
		t.Errorf("a disable sent %s", got)
	}
}

func TestPasswordClearsTheChangeFlag(t *testing.T) {
	f := newFake(t)
	id := f.addUser("ana@students.example.org", object{"externalIds": studentID("1"), "changePasswordAtNextLogin": true})
	d := f.directory()
	c := edited(core.ChangeSetPassword, mustGet(t, d, id), "", "")
	c.Password = core.NewSecret("Quiet-Maple-Lantern-41")
	if _, err := d.Apply(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if f.users[id]["changePasswordAtNextLogin"] != false {
		t.Errorf("the flag is %v", f.users[id]["changePasswordAtNextLogin"])
	}
}

// The account exists, but the answer never arrived.
func TestLostAnswer(t *testing.T) {
	f := newFake(t)
	f.after = func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodGet {
			return false
		}
		refuse(w, 503, "backendError", "")
		f.after = nil
		return true
	}
	d := f.directory()
	c := newStudent("001001")
	c.After[core.KeyMustChangePassword] = "true"
	if _, err := d.Apply(t.Context(), c); err == nil {
		t.Fatal("no error")
	}
	res, err := d.Apply(t.Context(), c)
	if err != nil || len(f.users) != 1 {
		t.Fatalf("%d users: %v", len(f.users), err)
	}
	if acct := mustGet(t, d, res.TargetID); acct.Username != "30atest" || acct.Version != res.Version {
		t.Errorf("%+v, want version %s", acct, res.Version)
	}
}

func TestCreateRefusesASecondAccount(t *testing.T) {
	for name, user := range map[string]struct {
		email string
		more  object
	}{
		"address of someone else":  {"ana.test@students.example.org", object{"externalIds": studentID("9")}},
		"address of staff":         {"ana.test@students.example.org", nil},
		"alias of staff":           {"other@example.org", object{"aliases": []any{"ana.test@students.example.org"}}},
		"other values":             {"ana.test@students.example.org", object{"externalIds": studentID("001001")}},
		"student at a new address": {"ana@students.example.org", object{"externalIds": studentID("001001")}},
	} {
		f := newFake(t)
		f.addUser(user.email, user.more)
		if _, err := f.directory().Apply(t.Context(), newStudent("001001")); !errors.Is(err, core.ErrStaleVersion) || len(f.users) != 1 {
			t.Errorf("%s: %d users: %v", name, len(f.users), err)
		}
	}
	// The same number under another type of ID is not the student.
	f := newFake(t)
	f.addUser("staff@example.org", object{"externalIds": []any{object{"type": "organization", "value": "001001"}}})
	if _, err := f.directory().Apply(t.Context(), newStudent("001001")); err != nil {
		t.Error(err)
	}
}

// Google can show an account as it was before the last change for a moment. That
// is not someone else's edit.
func TestLateReads(t *testing.T) {
	f := newFake(t)
	d := f.directory()
	res, err := d.Apply(t.Context(), newStudent("001001"))
	if err != nil {
		t.Fatal(err)
	}
	acct := mustGet(t, d, res.TargetID)
	before := view(f.users[res.TargetID])
	move, err := d.Apply(t.Context(), edited(core.ChangeMove, acct, core.KeyPlacement, "/Students/B"))
	if err != nil {
		t.Fatal(err)
	}
	next := edited(core.ChangeDisable, acct, core.KeyEnabled, "false")
	next.BaseVersion = move.Version
	for _, stale := range []object{before, nil} { // the old state, or no account at all
		f.before = func(w http.ResponseWriter, req *http.Request) bool {
			if req.Method != http.MethodGet || !strings.Contains(req.URL.Path, "/users/") {
				return false
			}
			if stale == nil {
				refuse(w, 404, "notFound", "")
			} else {
				answer(w, 200, stale)
			}
			return true
		}
		if _, err := d.Apply(t.Context(), next); err == nil {
			t.Fatal("no error")
		} else if _, ok := errors.AsType[*core.RetryableError](err); !ok {
			t.Errorf("not retryable: %v", err)
		}
	}
	f.before = nil
	if _, err := d.Apply(t.Context(), next); err != nil {
		t.Error(err)
	}
}

func TestRateLimits(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	d := f.directory()
	start := time.Now()
	for _, path := range []string{"/Students/1", "/Students/2", "/Students/3"} {
		c := core.Change{Kind: core.ChangeCreateOU, After: map[string]string{core.KeyPlacement: path}}
		if _, err := d.Apply(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 2*time.Second {
		t.Errorf("3 OUs took %s, want at least 2s", took)
	}
	start = time.Now()
	for i := range 6 {
		c := newStudent(string(rune('1' + i)))
		c.After[core.KeyEmail] = c.StudentNumber + "@students.example.org"
		if _, err := d.Apply(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 500*time.Millisecond {
		t.Errorf("6 accounts took %s, want at least 500ms", took)
	}
}

func TestChangesThatAskForTooMuch(t *testing.T) {
	f := newFake(t)
	id := f.addUser("a@students.example.org", object{"externalIds": studentID("1")})
	d := f.directory()
	acct := mustGet(t, d, id)
	password := edited(core.ChangeMove, acct, core.KeyPlacement, "/Students/B")
	password.Password = core.NewSecret("x")
	otherNumber := edited(core.ChangeUpdate, acct, core.KeyStudentNumber, "2")
	otherStudent := edited(core.ChangeMove, acct, core.KeyPlacement, "/Students/B")
	otherStudent.StudentNumber = "2"
	noPassword := newStudent("5")
	noPassword.Password = core.Secret{}
	mustNotChange := edited(core.ChangeSetPassword, acct, core.KeyMustChangePassword, "false")
	mustNotChange.Password = core.NewSecret("x")
	for name, c := range map[string]core.Change{
		"unknown kind":             edited("delete", acct, "", ""),
		"unknown field":            edited(core.ChangeUpdate, acct, core.FieldKey("isAdmin"), "true"),
		"username":                 edited(core.ChangeUpdate, acct, core.KeyUsername, "b"),
		"placement in a disable":   edited(core.ChangeDisable, acct, core.KeyPlacement, "/Students/B"),
		"disable that turns on":    edited(core.ChangeDisable, acct, core.KeyEnabled, "true"),
		"no email":                 edited(core.ChangeUpdate, acct, core.KeyEmail, ""),
		"nothing":                  edited(core.ChangeUpdate, acct, "", ""),
		"password in a move":       password,
		"two student numbers":      otherNumber,
		"another student":          otherStudent,
		"create without password":  noPassword,
		"set_password without one": edited(core.ChangeSetPassword, acct, "", ""),
		"must change is false":     mustNotChange,
		"group that is missing":    edited(core.ChangeAddGroup, acct, core.KeyGroup, "nobody"),
		"OU that is missing":       edited(core.ChangeMove, acct, core.KeyPlacement, "/Students/None"),
		"OU without a slash":       {Kind: core.ChangeCreateOU, After: map[string]string{core.KeyPlacement: "Students"}},
	} {
		if _, err := d.Apply(t.Context(), c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if got := mustGet(t, d, id); got.Version != acct.Version || len(f.users) != 1 {
		t.Errorf("something changed: %+v", got)
	}
}

func TestCheck(t *testing.T) {
	result := func(t *testing.T, f *fake) map[string]connector.CheckState {
		t.Helper()
		users, ous := len(f.users), len(f.ous)
		checks, err := f.directory().Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(f.users) != users || len(f.ous) != ous || len(f.members) != 0 {
			t.Error("the check changed something")
		}
		got := map[string]connector.CheckState{}
		for _, c := range checks {
			got[c.Permission] = c.State
			if (c.State == connector.CheckOK) != (c.Detail == "") {
				t.Errorf("%+v", c)
			}
		}
		return got
	}
	const (
		readUsers  = "Users > Read, for the whole organization"
		readOUs    = "Organizational Units > Read, for the whole organization"
		readGroups = "Groups > Read"
		create     = "Users > Create, in /Students"
		update     = "Users > Update, in /Students"
		createOU   = "Organizational Units > Create, in /Students"
		editGroups = "Groups > Update"
	)
	for _, tc := range []struct {
		forbid  []string
		missing []string
		unclear []string
	}{
		{},
		{[]string{"GET users"}, []string{readUsers}, nil},
		{[]string{"GET orgunits"}, []string{readOUs}, nil},
		{[]string{"GET groups"}, []string{readGroups}, nil},
		{[]string{"GET members"}, []string{readGroups}, nil},
		{[]string{"POST users", "PUT users"}, []string{create, update}, nil},
		{[]string{"PUT users"}, nil, []string{update}},
		{[]string{"POST orgunits"}, []string{createOU}, nil},
		{[]string{"POST members"}, []string{editGroups}, nil},
	} {
		f := newFake(t)
		for _, request := range tc.forbid {
			f.forbidden[request] = true
		}
		got := result(t, f)
		for _, name := range []string{readUsers, readOUs, readGroups, create, update, createOU, editGroups} {
			want := connector.CheckOK
			if slices.Contains(tc.missing, name) {
				want = connector.CheckMissing
			} else if slices.Contains(tc.unclear, name) {
				want = connector.CheckUnconfirmed
			}
			if got[name] != want {
				t.Errorf("without %q: %s is %q, want %q", tc.forbid, name, got[name], want)
			}
		}
		if len(got) != 7 {
			t.Errorf("%d checks: %v", len(got), got)
		}
	}

	f := newFake(t)
	f.ous = []string{"/Staff"}
	if got := result(t, f); got["The managed OU /Students"] != connector.CheckMissing {
		t.Errorf("a managed OU that doesn't exist: %v", got)
	}
	f = newFake(t)
	f.noSignIn = true
	if _, err := f.directory().Check(t.Context()); !errors.Is(err, errSignIn) {
		t.Errorf("a refused sign-in: %v", err)
	}
}

func TestLinkKeepsTheRest(t *testing.T) {
	f := newFake(t)
	f.addUser("other@students.example.org", object{"externalIds": studentID("001001")})
	id := f.addUser("ana@students.example.org", object{"externalIds": []any{object{"type": "organization", "value": "77"}}})
	d := f.directory()
	before := mustGet(t, d, id)
	if before.StudentNumber != "" {
		t.Fatalf("the Employee ID counts as linked: %+v", before)
	}
	link := core.Change{
		ID: "link", Kind: core.ChangeUpdate, StudentNumber: "001002", TargetID: id, BaseVersion: before.Version,
		After: map[string]string{core.KeyStudentNumber: "001002"},
	}
	f.bodies = nil
	for range 2 { // the second time, it is there already
		if _, err := d.Apply(t.Context(), link); err != nil {
			t.Fatal(err)
		}
	}
	after := mustGet(t, d, id)
	if after.StudentNumber != "001002" || after.Email != before.Email || after.Username != before.Username || after.Enabled != before.Enabled {
		t.Errorf("before %+v, after %+v", before, after)
	}
	if got, _ := json.Marshal(f.users[id]["externalIds"]); !strings.Contains(string(got), `{"type":"organization","value":"77"}`) {
		t.Errorf("the Employee ID is gone: %s", got)
	}
	sent := slices.DeleteFunc(f.bodies, func(body string) bool { return body == "" }) // a read has none
	if len(sent) != 1 || !strings.HasPrefix(sent[0], `{"externalIds":[`) || strings.Contains(sent[0], "primaryEmail") {
		t.Errorf("sent %q", sent)
	}
}

func TestEmployeeID(t *testing.T) {
	f := newFake(t)
	employee := func(value string) object { return object{"type": "organization", "value": value} }
	one := f.addUser("one@students.example.org", object{"externalIds": []any{employee(" 0012 "), object{"type": "custom", "customType": "x", "value": "5"}}})
	f.addUser("two@students.example.org", object{"externalIds": []any{employee("1"), employee("2")}}) // which one is a guess
	f.addUser("none@students.example.org", nil)
	r := f.reader()
	if _, err := r.List(t.Context()); err != nil || len(r.OtherNumbers()) != 0 {
		t.Errorf("not asked for: %v, %v", r.OtherNumbers(), err)
	}
	r.options.EmployeeID = true
	if _, err := r.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := r.OtherNumbers(); len(got) != 1 || got[one] != "0012" {
		t.Errorf("got %v", got)
	}
}

func TestFindStudentReadsNobodyElse(t *testing.T) {
	f := newFake(t)
	one := f.addUser("one@students.example.org", object{"externalIds": studentID("1")})
	f.members[f.addGroup("chess@students.example.org")] = []string{one}
	var two []string
	for i := range 2 * f.pageSize { // more than one page of accounts with the same number
		two = append(two, f.addUser(fmt.Sprintf("two%d@students.example.org", i), object{"externalIds": studentID("2")}))
	}
	f.addUser("teacher@example.org", object{"externalIds": []any{object{"type": "organization", "value": "1"}}})
	lower := f.addUser("lower@students.example.org", object{"externalIds": studentID("o'neil")})
	upper := f.addUser("upper@students.example.org", object{"externalIds": studentID("O'NEIL")})
	d := f.directory()
	for number, want := range map[string][]string{"1": {one}, "2": two, "o'neil": {lower}, "O'NEIL": {upper}, "77": {}} {
		found, err := d.FindStudent(t.Context(), number)
		if err != nil || found == nil {
			t.Fatal(err)
		}
		var ids []string
		for _, a := range found {
			ids = append(ids, a.TargetID)
			if same := mustGet(t, d, a.TargetID); a.Version != same.Version || a.StudentNumber != number {
				t.Errorf("student %s: got %+v", number, a)
			}
		}
		slices.Sort(ids)
		if !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
			t.Errorf("student %s: got accounts %v, want %v", number, ids, want)
		}
	}

	f.requests = nil
	found, err := d.FindStudent(t.Context(), "1")
	if err != nil || !slices.Equal(found[0].Groups, []string{"chess"}) {
		t.Fatalf("%+v, %v", found, err)
	}
	reset := edited(core.ChangeSetPassword, found[0], "", "")
	reset.Password = core.NewSecret("Quiet-Maple-Lantern-41")
	if _, err := d.Apply(t.Context(), reset); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.requests {
		if strings.Contains(r, "/members") || strings.Contains(r, "/users?") && !strings.Contains(r, "query=externalId") ||
			strings.Contains(r, "/groups?") && !strings.Contains(r, "userKey="+one) {
			t.Errorf("sent %s", r)
		}
	}
	// The search, the account and its groups, both again before the change, and the
	// change.
	if len(f.requests) != 1+2+2+1 {
		t.Errorf("%d requests: %q", len(f.requests), f.requests)
	}
}

// What the search shows can be hours old, and what comes back must not be.
func TestFindStudentReadsAgain(t *testing.T) {
	f := newFake(t)
	id := f.addUser("one@students.example.org", object{"externalIds": studentID("1")})
	f.after = func(_ http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.RawQuery, "query=externalId") { // it changes right after the search
			f.users[id]["suspended"] = true
		}
		return false
	}
	d := f.directory()
	if found, err := d.FindStudent(t.Context(), "1"); err != nil || len(found) != 1 || found[0].Enabled {
		t.Errorf("turned off: got %+v, %v", found, err)
	}
	f.after = func(_ http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.RawQuery, "query=externalId") {
			f.users[id]["externalIds"] = studentID("2")
		}
		return false
	}
	if found, err := d.FindStudent(t.Context(), "1"); err != nil || len(found) != 0 {
		t.Errorf("another student's: got %+v, %v", found, err)
	}
	f.after = func(_ http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.RawQuery, "query=externalId") {
			delete(f.users, id)
		}
		return false
	}
	if found, err := d.FindStudent(t.Context(), "2"); err != nil || len(found) != 0 {
		t.Errorf("deleted: got %+v, %v", found, err)
	}
}

func TestAnswersAreCounted(t *testing.T) {
	f := newFake(t)
	id := f.addUser("ana@students.example.org", nil)
	d := f.directory()
	counts := map[connector.Answer]int{}
	d.options.Count = func(a connector.Answer) { counts[a]++ }
	refusals := []func(http.ResponseWriter){
		func(w http.ResponseWriter) { refuse(w, 429, "rateLimitExceeded", "") },
		func(w http.ResponseWriter) { refuse(w, 403, "userRateLimitExceeded", "") },
		func(w http.ResponseWriter) { refuse(w, 503, "backendError", "") },
	}
	f.before = func(w http.ResponseWriter, _ *http.Request) bool {
		if len(refusals) == 0 {
			return false
		}
		refusals[0](w)
		refusals = refusals[1:]
		return true
	}
	get := func() (*admin.User, error) {
		return call(t.Context(), d.Reader, func() (*admin.User, error) { return d.service.Users.Get(id).Context(t.Context()).Do() })
	}
	for range 3 {
		if _, err := get(); err == nil {
			t.Error("a refused request worked")
		}
	}
	if _, err := get(); err != nil {
		t.Error(err)
	}
	refusals = []func(http.ResponseWriter){
		func(w http.ResponseWriter) { refuse(w, 404, "notFound", "") },
		func(w http.ResponseWriter) { refuse(w, 403, "forbidden", "") },
	}
	for range 2 {
		if _, err := get(); err == nil {
			t.Error("a refused request worked")
		}
	}
	want := map[connector.Answer]int{connector.AnswerThrottled: 2, connector.AnswerFailed: 2, connector.AnswerOK: 2}
	if !maps.Equal(counts, want) {
		t.Errorf("counted %v, want %v", counts, want)
	}
}
