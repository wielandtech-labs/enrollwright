// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

type fixture struct {
	t        *testing.T
	folder   string
	db       *store.Store
	raw      *sql.DB // for rows that need a whole run otherwise
	settings *config.Settings
	now      time.Time
}

func newFixture(t *testing.T, password string) *fixture {
	t.Helper()
	f := &fixture{t: t, folder: t.TempDir(), now: time.Now().UTC().Truncate(time.Second)}
	var err error
	f.settings, err = config.Parse("test.yaml", []byte(`district: {timezone: UTC}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [active_directory, google]
google: {customer_id: C0test, group_domain: example.org}
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students]}
`+password))
	f.must(err)
	path := filepath.Join(f.folder, "e.db")
	f.db, err = store.Open(t.Context(), path)
	f.must(err)
	t.Cleanup(func() { f.must(f.db.Close()) })
	f.raw, err = sql.Open("sqlite", path+"?_pragma=foreign_keys(0)")
	f.must(err)
	t.Cleanup(func() { f.must(f.raw.Close()) })
	return f
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.raw.ExecContext(context.Background(), query, args...)
	f.must(err)
}

func (f *fixture) keys() *secrets.Store {
	f.t.Helper()
	keys, err := secrets.Open(filepath.Join(f.folder, "secrets"))
	f.must(err)
	return keys
}

func (f *fixture) loseKey() {
	f.t.Helper()
	f.must(os.Remove(filepath.Join(f.folder, "secrets", "data-key")))
}

// plans adds rows for the foreign keys.
func (f *fixture) plans(n int) {
	f.t.Helper()
	f.exec("INSERT INTO imports (id, source, file_hash, imported_at, student_count, active_count) VALUES (1, 'a', 'b', ?, 0, 0)", store.FormatTime(f.now))
	for id := 1; id <= n; id++ {
		f.exec(`INSERT INTO plans (id, created_at, created_by, state, import_id, settings_hash, target_names, change_count, limits, review, group_names, key_id, mac)
			VALUES (?, ?, 'x', 'applied', 1, 'x', '{}', 0, '[]', '[]', '[]', 'x', x'00')`, id, store.FormatTime(f.now))
	}
}

func (f *fixture) ask(r Request) (string, int64, error) {
	f.t.Helper()
	keeper, err := NewKeeper(f.db, f.keys(), f.settings, func() time.Time { return f.now })
	f.must(err)
	password, id, err := keeper.For(f.t.Context(), r)
	return password.Reveal(), id, err
}

func (f *fixture) password(r Request) string {
	f.t.Helper()
	text, _, err := f.ask(r)
	f.must(err)
	return text
}

func (f *fixture) used(r Request) {
	f.t.Helper()
	_, id, err := f.ask(r)
	f.must(err)
	f.exec("INSERT OR IGNORE INTO password_uses VALUES (?, 'google', 'alex', '')", id)
}

// lostResponse leaves a create in plan 1 as a run that died leaves it.
func (f *fixture) lostResponse(number string) {
	f.t.Helper()
	f.must(f.db.AppendAuditEvent(f.t.Context(), func(*store.AuditEvent) (store.AuditEvent, error) {
		return store.AuditEvent{
			ID: 1, Format: 1, At: store.FormatTime(f.now), Run: "x", PlanID: 1, ChangeID: "c", Target: "google", StudentNumber: number,
			Kind: string(core.ChangeCreate), Fields: "[]", Before: "{}", After: "{}", Reason: "x", Person: "x", Result: "started", KeyID: "x", MAC: []byte("x"),
		}, nil
	}))
}

func grade(t *testing.T, text string) core.Grade {
	t.Helper()
	g, err := core.ParseGrade(text)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func request(t *testing.T, plan int64) Request {
	return Request{PlanID: plan, Username: "alex", Student: core.Student{
		StudentNumber: "1", First: "Alex", Last: "Smith", School: "300", Grade: grade(t, "9"), Status: core.StatusActive,
	}}
}

func TestSamePassword(t *testing.T) {
	f := newFixture(t, "")
	f.plans(5)
	first := f.password(request(t, 1))
	if again := f.password(request(t, 1)); again != first {
		t.Error("a resumed plan got another password")
	}

	// No account got it, so it may be one that a directory refused.
	if f.password(request(t, 2)) == first {
		t.Error("a later plan got a password that no account has")
	}
	f.used(request(t, 1))
	f.used(request(t, 2))
	second := f.password(request(t, 2))
	if f.password(request(t, 3)) != second {
		t.Error("a later plan didn't get the newest password that an account has")
	}
	reset := request(t, 4)
	reset.New = true
	third := f.password(reset)
	if third == second || f.password(reset) != third {
		t.Error("a password that must be new was used before, or changed when the plan was resumed")
	}

	// A plan is good for a day. It must not start with a password that is erased
	// before then, but goes on with the one it has.
	f.used(request(t, 3))
	f.now = f.now.Add(Lifetime - planstore.Lifetime)
	if f.password(request(t, 3)) != second {
		t.Error("a plan lost its password too early")
	}
	if fresh := f.password(request(t, 5)); fresh == second || fresh == third {
		t.Error("a plan got a password that is about to be erased")
	}
	f.now = f.now.Add(planstore.Lifetime)
	if f.password(request(t, 3)) == second {
		t.Error("an expired password was used")
	}
}

// If the result of a change was lost, an account may have the password.
func TestUnclearPassword(t *testing.T) {
	f := newFixture(t, "")
	f.plans(4)
	first := f.password(request(t, 1))
	f.lostResponse("1")
	if f.password(request(t, 2)) != first {
		t.Error("a password that an account may have was not used again")
	}
	none := request(t, 3)
	none.NoAccount = true
	if f.password(none) == first {
		t.Error("the password was used again, although there is certainly no account")
	}
}

func TestLostDataKey(t *testing.T) {
	f := newFixture(t, "")
	f.plans(3)
	first := f.password(request(t, 1))
	f.loseKey()
	if f.password(request(t, 1)) == first {
		t.Error("the password could still be read")
	}

	f.used(request(t, 1))
	f.loseKey()
	for _, plan := range []int64{1, 2} {
		_, _, err := f.ask(request(t, plan))
		if _, ok := errors.AsType[Problem](err); !ok || !strings.Contains(err.Error(), "data key") {
			t.Errorf("plan %d: %v, want a problem with the data key", plan, err)
		}
	}
	reset := request(t, 3)
	reset.New = true
	f.password(reset)
	f.now = f.now.Add(Lifetime)
	f.password(request(t, 2))
}

func TestPasswordTemplate(t *testing.T) {
	f := newFixture(t, "password: {initial: 'Go-{{ .StudentNumber }}-{{ .GradYear }}'}\n")
	f.plans(1)
	r := request(t, 1)
	if _, _, err := f.ask(r); err == nil || !strings.Contains(err.Error(), "password.initial") {
		t.Errorf("without a graduation year: %v", err)
	}
	r.Student.GradYear = 2030
	if got := f.password(r); got != "Go-1-2030" {
		t.Errorf("got %q", got)
	}
}

func TestSimplerPasswordsForYoungStudents(t *testing.T) {
	f := newFixture(t, "")
	f.plans(1)
	for i, tt := range []struct {
		grade string
		words int
	}{{"PK", 2}, {"K", 2}, {"2", 2}, {"3", 3}, {"12", 3}} {
		r := request(t, 1)
		r.Student.StudentNumber, r.Student.Grade = fmt.Sprint(i), grade(t, tt.grade)
		if got := strings.Count(f.password(r), "-"); got != tt.words {
			t.Errorf("grade %s: %d words, want %d", tt.grade, got, tt.words)
		}
	}
}
