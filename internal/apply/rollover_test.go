// SPDX-License-Identifier: AGPL-3.0-or-later

package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// directory keeps accounts in memory, because a file is too slow for a whole
// district. It can only move accounts and set passwords.
type directory struct {
	accounts []core.Account
	index    map[string]int
	// passwords holds every password that a student was given, in order.
	passwords map[string][]string
	moves     int
	applied   int
	// before is called ahead of each change, and lose says whether the answer to one
	// that was made gets lost.
	before func(applied int)
	lose   func(applied int) bool
}

func (d *directory) Name() string { return "google (memory)" }

func (d *directory) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: []core.ChangeKind{core.ChangeMove, core.ChangeSetPassword}}
}

func (d *directory) List(context.Context) ([]core.Account, error) {
	return append([]core.Account(nil), d.accounts...), nil
}

func (d *directory) Get(_ context.Context, id string) (core.Account, error) {
	i, found := d.index[id]
	if !found {
		return core.Account{}, core.ErrNotFound
	}
	return d.accounts[i], nil
}

func (d *directory) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	if err := ctx.Err(); err != nil {
		return core.Result{}, err
	}
	a := &d.accounts[d.index[c.TargetID]]
	switch c.Kind {
	case core.ChangeMove:
		if to := c.After[core.KeyPlacement]; a.Placement != to {
			a.Placement = to
			d.moves++
		}
	case core.ChangeSetPassword:
		d.passwords[a.StudentNumber] = append(d.passwords[a.StudentNumber], c.Password.Reveal())
	default:
		return core.Result{}, fmt.Errorf("unexpected change %s", c.Kind)
	}
	d.applied++
	if d.before != nil {
		d.before(d.applied)
	}
	if d.lose != nil && d.lose(d.applied) {
		return core.Result{}, errors.New("the answer was lost")
	}
	return core.Result{TargetID: a.TargetID, Version: a.Version}, nil
}

// bigDistrict has students in grades 1 to 12, who all move up in the summer.
type bigDistrict struct {
	*testing.T
	size     int
	settings *config.Settings
	keys     *secrets.Store
	db       *store.Store
	now      time.Time
	dir      *directory
}

func newBigDistrict(t *testing.T, size int) *bigDistrict {
	t.Helper()
	d := &bigDistrict{T: t, size: size, dir: &directory{index: map[string]int{}, passwords: map[string][]string{}}}
	var err error
	d.settings, err = config.Parse("test.yaml", []byte(`district: {timezone: UTC}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [google]
file_targets: {google: unused.csv}
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}/{{ .Grade }}', managed_ous: [/Students]}
`))
	d.must(err)
	d.keys, err = secrets.Open(filepath.Join(t.TempDir(), "secrets"))
	d.must(err)
	d.db, err = store.Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	d.must(err)
	t.Cleanup(func() { d.must(d.db.Close()) })
	d.must(d.db.SaveAdoptScan(t.Context(), func(int64) (store.AdoptScan, error) {
		return store.AdoptScan{Person: "tester", FinishedAt: time.Now(), Targets: map[string]string{d.dir.Name(): "google"}}, nil
	}))
	for i, s := range d.students(0) {
		id := "g-" + s.StudentNumber
		d.dir.index[id] = i
		d.dir.accounts = append(d.dir.accounts, core.Account{
			TargetID: id, StudentNumber: s.StudentNumber, Username: "s" + s.StudentNumber, Email: "s" + s.StudentNumber + "@example.org",
			Enabled: true, Placement: "/Students/" + s.School + "/" + s.Grade.String(), Version: "1",
			Fields: map[string]string{core.FieldFirstName: s.First, core.FieldLastName: s.Last, core.FieldDisplayName: s.First + " " + s.Last},
		})
	}
	d.now = time.Date(2027, time.May, 3, 2, 0, 0, 0, time.UTC)
	d.importAt(0)
	for day := range 2 { // the SIS has moved, and has settled
		d.now = time.Date(2027, time.July, 6+day, 2, 0, 0, 0, time.UTC)
		d.importAt(1)
	}
	return d
}

func (d *bigDistrict) must(err error) {
	d.Helper()
	if err != nil {
		d.Fatal(err)
	}
}

// students have moved up a number of grades since May.
func (d *bigDistrict) students(up int) []core.Student {
	d.Helper()
	list := make([]core.Student, d.size)
	for i := range list {
		grade, err := core.ParseGrade(fmt.Sprint(i%11 + 1 + up))
		d.must(err)
		list[i] = core.Student{
			StudentNumber: fmt.Sprintf("%06d", i+1), Status: core.StatusActive, First: "Mei", Last: "Li", Grade: grade, School: fmt.Sprint(100 + i%7),
		}
	}
	return list
}

func (d *bigDistrict) importAt(up int) {
	d.Helper()
	ctx := d.Context()
	d.must(rollover.Prepare(ctx, d.db, d.settings, d.now))
	_, err := d.db.SaveImport(ctx, store.Import{Source: "a.csv", FileHash: d.now.String(), ImportedAt: d.now}, d.students(up))
	d.must(err)
	d.must(rollover.Record(ctx, d.db, d.settings, d.now))
}

func (d *bigDistrict) plans() *planstore.Store {
	d.Helper()
	plans, err := planstore.Open(d.Context(), d.db, d.keys, d.settings, func() time.Time { return d.now })
	d.must(err)
	return plans
}

// preview saves a rollover plan and approves it.
func (d *bigDistrict) preview(grades string) *planstore.FullPlan {
	d.Helper()
	ctx := d.Context()
	resets, err := rollover.ParseGrades(grades)
	d.must(err)
	made, err := preview.Make(ctx, preview.Input{
		Settings: d.settings, Students: &d.db.View, Readers: map[config.Target]core.Reader{google: d.dir}, Today: d.now,
		SchoolYearEnd: 2028, Rollover: true, ResetGrades: resets,
	})
	d.must(err)
	created, err := d.plans().Create(ctx, planstore.NewPlan{
		Checked: made.Checked, ImportID: made.Import.ID, Person: "maker", Usernames: made.Usernames, TargetNames: made.TargetNames,
		SchoolYear: 2028, RolloverYear: 2027, ResetGrades: grades,
	})
	d.must(err)
	d.must(d.plans().Approve(ctx, created.ID, "tester", "July"))
	p, err := d.plans().Get(ctx, created.ID)
	d.must(err)
	return p
}

func (d *bigDistrict) apply(ctx context.Context, id int64) (*Report, error) {
	d.Helper()
	now := func() time.Time { return d.now }
	log, err := audit.Open(d.Context(), d.db, d.keys, now)
	d.must(err)
	keeper, err := passwords.NewKeeper(d.db, d.keys, d.settings, now)
	d.must(err)
	return Run(ctx, Input{
		Settings: d.settings, DB: d.db, Plans: d.plans(), Log: log, Passwords: keeper,
		Connectors: map[config.Target]core.Connector{google: d.dir}, Person: "tester", Now: now,
	}, id)
}

// stopAfter applies a plan until that many changes are made in all. The answer to
// the last one is lost, so nobody knows whether it was made.
func (d *bigDistrict) stopAfter(changes int, id int64) {
	d.Helper()
	ctx, cancel := context.WithCancel(d.Context())
	defer cancel()
	d.dir.before = func(applied int) {
		if applied == changes {
			cancel()
		}
	}
	d.dir.lose = func(applied int) bool { return applied == changes }
	r, err := d.apply(ctx, id)
	d.must(err)
	if r.Done() || d.dir.applied != changes {
		d.Fatalf("the run made %d changes and ended with %+v", d.dir.applied, r)
	}
	d.dir.before, d.dir.lose = nil, nil
}

func (d *bigDistrict) state() rollover.Status {
	d.Helper()
	s, err := rollover.Load(d.Context(), &d.db.View, d.settings, d.now)
	d.must(err)
	return s
}

// wantRolledOver checks that everyone moved, and that those in grades 9 to 12 got
// one new password. Repeats is how many may have been set twice, to the same one.
func (d *bigDistrict) wantRolledOver(repeats int) {
	d.Helper()
	students, upper := d.students(1), 0
	for i, s := range students {
		if got, want := d.dir.accounts[i].Placement, "/Students/"+s.School+"/"+s.Grade.String(); got != want {
			d.Fatalf("student %s is in %s, want %s", s.StudentNumber, got, want)
		}
		given := d.dir.passwords[s.StudentNumber]
		switch g := s.Grade.String(); g {
		case "9", "10", "11", "12":
			upper++
			if len(given) == 0 {
				d.Fatalf("student %s got no new password", s.StudentNumber)
			}
			for _, password := range given[1:] {
				if repeats--; password != given[0] {
					d.Fatalf("student %s got two different passwords", s.StudentNumber)
				}
			}
		default:
			if len(given) != 0 {
				d.Fatalf("student %s in grade %s got a new password", s.StudentNumber, g)
			}
		}
	}
	if repeats < 0 {
		d.Errorf("%d passwords were set again, more than could have been lost", -repeats)
	}
	if d.dir.moves != d.size || upper == 0 {
		d.Errorf("%d moves for %d students, %d with new passwords", d.dir.moves, d.size, upper)
	}
}

// districtSize is 1,000 students, unless ENROLLWRIGHT_TEST_STUDENTS says otherwise.
// "make test" also runs TestRolloverResumes with 10,000. Those take minutes with the
// race detector, or on a disk that is slow to confirm each write.
func districtSize(t *testing.T) int {
	t.Helper()
	text := os.Getenv("ENROLLWRIGHT_TEST_STUDENTS")
	if text == "" {
		return 1_000
	}
	size, err := strconv.Atoi(text)
	if err != nil || size < 100 {
		t.Fatalf("ENROLLWRIGHT_TEST_STUDENTS is %q, want a number from 100", text)
	}
	return size
}

// A run that is cut off halfway goes on where it stopped, with the same plan.
func TestRolloverResumes(t *testing.T) {
	t.Parallel()
	d := newBigDistrict(t, districtSize(t))
	p := d.preview("9,10,11,12")
	if limits := p.Limits; len(limits) != 0 {
		t.Errorf("moves count toward a limit: %+v", limits)
	}
	d.stopAfter(len(p.Steps)/2, p.ID)
	if s := d.state(); string(s.State) != "applying" || s.Plans.Open == nil {
		t.Errorf("after half of it: %+v", s)
	}
	r, err := d.apply(t.Context(), p.ID)
	d.must(err)
	if !r.Done() {
		t.Fatalf("not all was done: %d of %d", r.Earlier+r.Made, len(p.Steps))
	}
	d.wantRolledOver(1)
	if s := d.state(); string(s.State) != "complete" || s.Hold {
		t.Errorf("after all of it: %+v", s)
	}

	// Applying it again changes nothing.
	applied := d.dir.applied
	if _, err := d.apply(t.Context(), p.ID); !errors.Is(err, planstore.ErrWrongState) {
		t.Errorf("applying a finished rollover: %v", err)
	}
	if d.dir.applied != applied {
		t.Error("applying a finished rollover changed something")
	}
}

// If the plan expires halfway, a new one has only the rest. Nobody gets a second
// new password, even if the answer to the first was lost.
func TestRolloverResumesWithANewPlan(t *testing.T) {
	t.Parallel()
	d := newBigDistrict(t, 700)
	first := d.preview("9,10,11,12")
	resets := 0
	for i, step := range first.Steps {
		if step.Change.Kind != core.ChangeSetPassword {
			continue
		}
		// Stop at a password whose answer is lost, once per plan.
		if resets++; resets == 100 {
			d.stopAfter(i+1, first.ID)
			break
		}
	}
	d.now = d.now.Add(planstore.Lifetime + time.Minute)
	if s := d.state(); string(s.State) != "applying" || s.Plans.Open != nil || !s.Hold {
		t.Errorf("after the plan expired: %+v", s)
	}
	if _, err := d.apply(t.Context(), first.ID); !errors.Is(err, planstore.ErrExpired) {
		t.Errorf("applying the expired plan: %v", err)
	}
	rest := d.preview("9,10,11,12")
	if want := len(first.Steps) - d.dir.applied; len(rest.Steps) < want || len(rest.Steps) > want+1 {
		t.Errorf("the new plan has %d changes, want the %d that are left", len(rest.Steps), want)
	}
	r, err := d.apply(t.Context(), rest.ID)
	d.must(err)
	if !r.Done() {
		t.Fatalf("not all was done: %+v", r)
	}
	d.wantRolledOver(1)
}

// Staff can reset a password while a rollover is going on. That student gets no
// other one, and the rollover can still be finished.
func TestRolloverLeavesAResetByStaff(t *testing.T) {
	t.Parallel()
	d := newBigDistrict(t, 100)
	reset := func(number string, at time.Time) {
		t.Helper()
		_, err := d.db.AddPasswordReset(t.Context(), store.PasswordReset{
			StudentNumber: number, Person: "tester", At: at, Ciphertext: []byte("x"), ExpiresAt: at.Add(time.Hour),
			Accounts: []store.ResetAccount{
				{Target: "google", Connector: d.dir.Name(), TargetID: "g-" + number},
				{Target: "entra", Connector: "entra", TargetID: "e-" + number},
			},
		})
		d.must(err)
	}
	students := d.students(1)
	var upper []string
	for _, s := range students {
		if s.Grade.String() == "12" {
			upper = append(upper, s.StudentNumber)
		}
	}
	before, during := upper[0], upper[1]
	reset(before, d.now.Add(-time.Hour))
	first := d.preview("12")
	d.now = d.now.Add(time.Minute)
	reset(during, d.now)
	r, err := d.apply(t.Context(), first.ID)
	d.must(err)
	if len(r.Skipped) != 1 || r.Skipped[0].StudentNumber != during {
		t.Fatalf("skipped %+v", r.Skipped)
	}
	d.now = d.now.Add(time.Minute)
	rest := d.preview("12")
	if len(rest.Steps) != 0 {
		t.Errorf("the new plan has %+v", rest.Steps)
	}
	if r, err = d.apply(t.Context(), rest.ID); err != nil || !r.Done() {
		t.Errorf("%+v, %v", r, err)
	}
	if len(d.dir.passwords[before]) != 1 || len(d.dir.passwords[during]) != 0 {
		t.Errorf("%d and %d new passwords, want 1 and 0", len(d.dir.passwords[before]), len(d.dir.passwords[during]))
	}
	if s := d.state(); string(s.State) != "complete" {
		t.Errorf("the rollover is %s", s.State)
	}

	// The password from the earlier reset must not be sent again over the newer one.
	resets, err := d.db.PasswordResets(t.Context())
	d.must(err)
	if len(resets) != 2 || resets[0].StudentNumber != before || len(resets[0].Ciphertext) != 0 ||
		len(resets[0].Accounts) != 1 || resets[0].Accounts[0].Target != "entra" || resets[0].Accounts[0].Done {
		t.Errorf("the earlier reset: %+v", resets)
	}
	if len(resets[1].Ciphertext) == 0 || len(resets[1].Accounts) != 2 {
		t.Errorf("the later reset: %+v", resets[1])
	}
}
