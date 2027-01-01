// SPDX-License-Identifier: AGPL-3.0-or-later

package apply

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/contracttest"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const (
	google = config.TargetGoogle
	ad     = config.TargetAD
	header = "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash\n"
)

// district is a small district with two targets that are files:
//
//   - Student 1 has to be updated, moved, and put in another group.
//   - Student 2 has to be turned off, and student 3 turned on.
//   - Students 4 and 5 are new.
type district struct {
	t      *testing.T
	folder string
	now    func() time.Time
	// wrap can change how a connector behaves.
	wrap func(config.Target, core.Connector) core.Connector
	off  config.Target
	stop int // limits.stop_after_failures
	// passwords holds who gets a new password, by target.
	passwords      map[config.Target][]string
	lost           bool // the answer to a change was lost, and its plan was never finished
	disablePercent int  // limits.max_disable_percent
}

// emptyDatabase is a database without rows. Copying it is much faster than
// making the tables for each test.
var emptyDatabase = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "apply")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "e.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		return nil, err
	}
	// As if a scan had found that nobody has an account yet.
	err = db.SaveAdoptScan(context.Background(), func(int64) (store.AdoptScan, error) {
		return store.AdoptScan{Person: "tester", FinishedAt: time.Now(), Targets: map[string]string{
			"active_directory (file)": string(ad), "google (file)": string(google),
		}}, nil
	})
	if err := errors.Join(err, db.Close()); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func newDistrict(t *testing.T) *district {
	t.Helper()
	d := openDistrict(t, t.TempDir())
	empty, err := emptyDatabase()
	d.must(err)
	d.must(os.WriteFile(filepath.Join(d.folder, "e.db"), empty, 0o600))
	d.write(google, header+
		"g-1,1,s1,s1@example.org,true,/Students/200,students-200,false,\n"+
		"g-2,2,s2,s2@example.org,true,/Students/300,students-300,false,\n"+
		"g-3,3,s3,s3@example.org,false,/Students/300,students-300,false,\n"+
		"g-9,,teacher,teacher@example.org,true,/Staff,,true,\n")
	d.write(ad, header+
		"a-1,1,s1,s1@example.org,true,\"OU=200,OU=Students\",students-200,false,\n"+
		"a-2,2,s2,s2@example.org,true,\"OU=300,OU=Students\",students-300,false,\n"+
		"a-3,3,s3,s3@example.org,false,\"OU=300,OU=Students\",students-300,false,\n")
	return d
}

// openDistrict uses a folder that newDistrict has filled.
func openDistrict(t *testing.T, folder string) *district {
	return &district{t: t, folder: folder, now: time.Now, stop: 20, disablePercent: 2}
}

func (d *district) path(target config.Target) string {
	return filepath.Join(d.folder, string(target)+".csv")
}

func (d *district) write(target config.Target, text string) {
	d.t.Helper()
	d.must(os.WriteFile(d.path(target), []byte(text), 0o600))
}

func (d *district) read(target config.Target) string {
	d.t.Helper()
	text, err := os.ReadFile(d.path(target))
	d.must(err)
	return string(text)
}

// edited replaces a part of a target's file, which must be there once.
func (d *district) edited(target config.Target, old, new string) {
	d.t.Helper()
	text := d.read(target)
	if strings.Count(text, old) != 1 {
		d.t.Fatalf("%q is not there once:\n%s", old, text)
	}
	d.write(target, strings.Replace(text, old, new, 1))
}

// passwordHashes finds what the file connector saves. Every hash has its own salt.
var passwordHashes = regexp.MustCompile(`pbkdf2-sha256\$[^,\n]+`)

// readPlain is read, but with the same word for every password.
func (d *district) readPlain(target config.Target) string {
	d.t.Helper()
	return passwordHashes.ReplaceAllString(d.read(target), "HASH")
}

// handOuts returns the passwords that a sheet would show, by student number, and
// checks that every account that the student was given has that password.
func (d *district) handOuts() map[string]string {
	d.t.Helper()
	found := map[string]string{}
	d.with(func(in Input) {
		list, err := in.DB.HandOuts(d.t.Context(), d.now())
		d.must(err)
		keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
		d.must(err)
		for _, h := range list {
			password, err := keys.Decrypt(h.Ciphertext, h.StudentNumber)
			d.must(err)
			found[h.StudentNumber] = password.Reveal()
			for _, use := range h.Uses {
				d.checkPassword(config.Target(strings.TrimSuffix(use.Connector, " (file)")), h.StudentNumber, password)
			}
			if h.Unclear && !d.lost {
				d.t.Errorf("student %s: the result is unclear", h.StudentNumber)
			}
		}
	})
	return found
}

func (d *district) checkPassword(target config.Target, number string, password core.Secret) {
	d.t.Helper()
	dir, err := file.OpenReader(string(target), d.path(target))
	d.must(err)
	accounts, err := dir.List(d.t.Context())
	d.must(err)
	for _, a := range accounts {
		if a.StudentNumber != number {
			continue
		}
		if ok, err := dir.CheckPassword(d.t.Context(), a.TargetID, password); err != nil || !ok {
			d.t.Errorf("%s: student %s has another password (%v)", target, number, err)
		}
		return
	}
	d.t.Errorf("%s: student %s has no account", target, number)
}

func (d *district) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

// with opens everything that a run needs, then closes it again.
func (d *district) with(use func(Input)) {
	d.t.Helper()
	ctx := d.t.Context()
	settings, err := config.Parse("test.yaml", fmt.Appendf(nil, `district: {timezone: UTC}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [active_directory, google]
google: {customer_id: C0test, group_domain: students.example.org}
file_targets: {active_directory: '%s', google: '%s'}
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students]}
limits: {stop_after_failures: %d, max_disable_percent: %d}
`, d.path(ad), d.path(google), d.stop, d.disablePercent))
	d.must(err)
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	d.must(err)
	db, err := store.Open(ctx, filepath.Join(d.folder, "e.db"))
	d.must(err)
	defer func() { d.must(db.Close()) }()
	plans, err := planstore.Open(ctx, db, keys, settings, d.now)
	d.must(err)
	log, err := audit.Open(ctx, db, keys, d.now)
	d.must(err)
	keeper, err := passwords.NewKeeper(db, keys, settings, d.now)
	d.must(err)
	in := Input{Settings: settings, DB: db, Plans: plans, Log: log, Passwords: keeper, Connectors: map[config.Target]core.Connector{}, Person: "tester", Now: d.now}
	for _, target := range settings.Targets {
		if target == d.off {
			continue
		}
		dir, err := file.Open(string(target), d.path(target))
		d.must(err)
		defer func() { d.must(dir.Close()) }()
		in.Connectors[target] = dir
		if d.wrap != nil {
			in.Connectors[target] = d.wrap(target, dir)
		}
	}
	use(in)
}

// plan saves a plan with every kind of change that a file can take, except
// set_password.
func (d *district) plan(targets ...config.Target) int64 {
	d.t.Helper()
	ctx := d.t.Context()
	var id int64
	d.with(func(in Input) {
		grade, err := core.ParseGrade("9")
		d.must(err)
		var students []core.Student
		saved := planstore.NewPlan{Person: "maker", TargetNames: map[config.Target]string{ad: "active_directory (file)", google: "google (file)"}}
		compare := plan.Input{
			Targets: targets, Existing: map[config.Target]plan.Existing{}, Groups: []string{"students-200"},
			Enable: map[config.Target][]string{google: {"3"}, ad: {"3"}}, SetPassword: d.passwords,
		}
		for i := 1; i <= 5; i++ {
			number := fmt.Sprint(i)
			students = append(students, core.Student{StudentNumber: number, Status: core.StatusActive, First: "Mei", Last: "Li", Grade: grade, School: "300"})
			compare.Students = append(compare.Students, number)
			saved.Usernames = append(saved.Usernames, rules.AssignedUsername{
				Username: rules.Username{StudentNumber: number, Username: "s" + number, First: "Mei", Last: "Li"}, Unsaved: true,
			})
			for _, target := range targets {
				placement := map[config.Target]string{ad: "OU=300,OU=Students", google: "/Students/300"}[target]
				compare.Desired = append(compare.Desired, core.DesiredAccount{
					Target: string(target), StudentNumber: number, Username: "s" + number, Email: "s" + number + "@example.org",
					Enabled: i != 2, Placement: placement, Groups: []string{"students-300", "all"}, Fields: map[string]string{core.FieldFirstName: "Mei"},
				})
			}
		}
		for _, target := range targets {
			compare.Existing[target], err = preview.ReadTarget(ctx, in.Connectors[target])
			d.must(err)
		}
		made, err := plan.Make(compare)
		d.must(err)
		saved.Checked, err = guard.Check(guard.Input{
			Plan: made, Existing: compare.Existing, Students: compare.Students,
			ManagedOUs: in.Settings.Placement.ManagedOUs, MaxDisablePercent: in.Settings.Limits.MaxDisablePercent,
			Scanned: map[config.Target]bool{ad: true, google: true},
		})
		d.must(err)
		imported, err := in.DB.SaveImport(ctx, store.Import{Source: "a.csv", FileHash: "x", ImportedAt: d.now()}, students)
		d.must(err)
		saved.ImportID = imported.ID
		created, err := in.Plans.Create(ctx, saved)
		d.must(err)
		id = created.ID
	})
	return id
}

// apply runs a plan with everything opened anew.
func (d *district) apply(ctx context.Context, id int64) (report *Report, err error) {
	d.t.Helper()
	d.with(func(in Input) { report, err = Run(ctx, in, id) })
	return report, err
}

func (d *district) state(id int64) (state planstore.State) {
	d.t.Helper()
	d.with(func(in Input) {
		p, err := in.Plans.Get(d.t.Context(), id)
		d.must(err)
		state = p.State
	})
	return state
}

func (d *district) turnedOff() (accounts []store.TurnedOff) {
	d.t.Helper()
	d.with(func(in Input) {
		var err error
		accounts, err = in.DB.TurnedOff(d.t.Context())
		d.must(err)
	})
	return accounts
}

func (d *district) edit(query string) {
	d.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(d.folder, "e.db"))
	d.must(err)
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(d.t.Context(), query)
	d.must(err)
}

// connector calls a function instead of Apply.
type connector struct {
	core.Connector
	apply func(context.Context, core.Change) (core.Result, error)
}

func (c connector) Apply(ctx context.Context, change core.Change) (core.Result, error) {
	return c.apply(ctx, change)
}

// failing makes the changes for which fail returns an error fail with it.
func failing(fail func(config.Target, core.Change) error) func(config.Target, core.Connector) core.Connector {
	return func(target config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			if err := fail(target, c); err != nil {
				return core.Result{}, err
			}
			return conn.Apply(ctx, c)
		}}
	}
}

func (d *district) wantDone(id int64) *Report {
	d.t.Helper()
	r, err := d.apply(d.t.Context(), id)
	d.must(err)
	if !r.Done() || len(r.Skipped) != 0 || r.Stopped != "" {
		d.t.Fatalf("not all was done: %+v", r)
	}
	if state := d.state(id); state != planstore.StateApplied {
		d.t.Errorf("the plan is %s", state)
	}
	return r
}

func TestApply(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	r := d.wantDone(id)
	if r.Made != len(r.Plan.Steps) || r.Made < 20 {
		t.Errorf("%d changes of %d", r.Made, len(r.Plan.Steps))
	}
	want := `target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash,field.first_name
g-1,1,s1,s1@example.org,true,/Students/300,students-300;all,false,,Mei
g-2,2,s2,s2@example.org,false,/Students/300,,false,,
g-3,3,s3,s3@example.org,true,/Students/300,students-300;all,false,,Mei
g-9,,teacher,teacher@example.org,true,/Staff,,true,,
file-4,4,s4,s4@example.org,true,/Students/300,students-300;all,false,HASH,Mei
file-5,5,s5,s5@example.org,true,/Students/300,students-300;all,false,HASH,Mei
`
	sorted := func(text string) string { // the order within a cell of groups follows the plan
		return strings.ReplaceAll(text, "all;students-300", "students-300;all")
	}
	if got := sorted(d.readPlain(google)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if off := d.turnedOff(); !slices.Equal(off, []store.TurnedOff{
		{Connector: "active_directory (file)", TargetID: "a-2", StudentNumber: "2"}, {Connector: "google (file)", TargetID: "g-2", StudentNumber: "2"},
	}) {
		t.Errorf("turned off: %+v", off)
	}

	if _, err := d.apply(t.Context(), id); !errors.Is(err, planstore.ErrWrongState) {
		t.Errorf("applying it again: %v", err)
	}
	d.with(func(in Input) {
		var events, started int
		runs := map[string]bool{}
		d.must(in.DB.EachAuditEvent(t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
			events++
			runs[e.Run] = true
			if e.Result == string(audit.ResultStarted) {
				started++
			} else if e.Result != string(audit.ResultOK) {
				t.Errorf("event %d: %s", e.ID, e.Result)
			}
			if e.PlanID != id || e.Person != "tester" {
				t.Errorf("event %d is for plan %d by %s", e.ID, e.PlanID, e.Person)
			}
			return nil
		}))
		if events != 2*r.Made || started != r.Made || len(runs) != 1 {
			t.Errorf("%d events, %d started, %d runs", events, started, len(runs))
		}
	})
}

// watched counts its lists. It has a search by student number, which a run must not
// use.
type watched struct {
	core.Connector
	t     *testing.T
	lists *int
}

func (w watched) List(ctx context.Context) ([]core.Account, error) {
	*w.lists++
	return w.Connector.List(ctx)
}

func (w watched) FindStudent(context.Context, string) ([]core.Account, error) {
	w.t.Error("only one student's accounts were read")
	return nil, errors.New("not in a run")
}

func TestListsEveryAccount(t *testing.T) {
	d := newDistrict(t)
	id, lists := d.plan(ad, google), 0
	d.wrap = func(_ config.Target, conn core.Connector) core.Connector { return watched{conn, t, &lists} }
	d.wantDone(id)
	if lists != 2 {
		t.Errorf("%d lists, want one of each target", lists)
	}
}

func TestLostResponseMakesNoSecondAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clean := newDistrict(t)
		clean.wantDone(clean.plan(ad, google))

		d := newDistrict(t)
		id := d.plan(ad, google)
		lost := map[string]bool{}
		// The first try of every change is made, but its response is lost.
		d.wrap = func(target config.Target, conn core.Connector) core.Connector {
			return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
				if !lost[c.ID] {
					lost[c.ID] = true
					conn = contracttest.NewFaulty(conn, contracttest.TimeoutAfterWrite())
				}
				return conn.Apply(ctx, c)
			}}
		}
		d.wantDone(id)
		for _, target := range []config.Target{ad, google} {
			if got, want := d.readPlain(target), clean.readPlain(target); got != want {
				t.Errorf("%s: got\n%s\nwant\n%s", target, got, want)
			}
		}
		if !reflect.DeepEqual(d.turnedOff(), clean.turnedOff()) {
			t.Errorf("turned off: %+v", d.turnedOff())
		}
	})
}

// A create that is cut off halfway leaves an account that is off. Applying the same
// plan again finishes it, but only because the audit log shows that it began it.
func TestHalfMadeAccount(t *testing.T) {
	clean := newDistrict(t)
	clean.wantDone(clean.plan(ad, google))

	halfway := func(target config.Target, c core.Change) bool {
		return target == google && c.StudentNumber == "4" && c.Kind == core.ChangeCreate
	}
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.wrap = func(target config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			if !halfway(target, c) {
				return conn.Apply(ctx, c)
			}
			c.After = maps.Clone(c.After)
			c.After[core.KeyEnabled] = "false"
			if _, err := conn.Apply(ctx, c); err != nil {
				return core.Result{}, err
			}
			return core.Result{}, errors.New("cut off")
		}}
	}
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || !strings.Contains(d.read(google), "s4@example.org,false") {
		t.Fatalf("report %+v", r)
	}
	// The real connectors find what they began and turn it on. The file connector
	// makes an account in one step, so do it here.
	d.wrap = func(target config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			if halfway(target, c) {
				d.edited(google, "s4@example.org,false", "s4@example.org,true")
			}
			return conn.Apply(ctx, c)
		}}
	}
	d.wantDone(id)
	if d.readPlain(google) != clean.readPlain(google) {
		t.Errorf("got\n%s\nwant\n%s", d.readPlain(google), clean.readPlain(google))
	}
	if d.handOuts()["4"] == "" { // this also checks that both targets have the password
		t.Error("there is no password to hand out")
	}

	// Someone else's account with the same values is left alone.
	d = newDistrict(t)
	id = d.plan(google)
	d.write(google, d.read(google)+"g-4,4,s4,s4@example.org,false,/Students/300,,false,\n")
	d.wrap = func(target config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			if halfway(target, c) {
				t.Error("the create was sent")
			}
			return conn.Apply(ctx, c)
		}}
	}
	if _, err := d.apply(t.Context(), id); err != nil {
		t.Log(err)
	}
	if !strings.Contains(d.read(google), "g-4,4,s4,s4@example.org,false") {
		t.Error("the account was changed")
	}
}

// Only in AD is an account there for a while before it is turned on. If the plan that
// began it is not applied again, a newer one finishes it.
func TestNewPlanFinishesAHalfMadeAccount(t *testing.T) {
	// again makes a plan as "plan create" does, applies it, and says whether
	// student 4's account is on after that.
	again := func(d *district) bool {
		t.Helper()
		var id int64
		d.with(func(in Input) {
			readers := map[config.Target]core.Reader{}
			for target, c := range in.Connectors {
				readers[target] = c
			}
			p, err := preview.Make(t.Context(), preview.Input{Settings: in.Settings, Students: &in.DB.View, Readers: readers, Today: d.now()})
			d.must(err)
			d.must(in.DB.SaveSeen(t.Context(), p.Seen, d.now()))
			made, err := in.Plans.Create(t.Context(), planstore.NewPlan{
				Checked: p.Checked, ImportID: p.Import.ID, Person: "maker", Usernames: p.Usernames, TargetNames: p.TargetNames, Groups: p.Groups,
			})
			d.must(err)
			id = made.ID
		})
		if id != 0 {
			d.wantDone(id)
		}
		return !strings.Contains(d.read(ad), "s4@example.org,false")
	}
	cutOff := func() *district {
		t.Helper()
		d := newDistrict(t)
		id := d.plan(ad, google)
		d.wrap = func(target config.Target, conn core.Connector) core.Connector {
			return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
				if target != ad || c.StudentNumber != "4" || c.Kind != core.ChangeCreate {
					return conn.Apply(ctx, c)
				}
				c.After, c.Password = maps.Clone(c.After), core.NewSecret("never handed out")
				c.After[core.KeyEnabled] = "false"
				if _, err := conn.Apply(ctx, c); err != nil {
					return core.Result{}, err
				}
				return core.Result{}, errors.New("cut off")
			}}
		}
		_, err := d.apply(t.Context(), id)
		d.must(err)
		d.wrap, d.lost = nil, true
		if !strings.Contains(d.read(ad), "s4@example.org,false") {
			t.Fatalf("no account was begun:\n%s", d.read(ad))
		}
		return d
	}

	d := cutOff()
	if !again(d) {
		t.Error("the account is still off")
	}
	if strings.Count(d.read(ad), ",4,s4,") != 1 {
		t.Errorf("got\n%s", d.read(ad))
	}
	if d.handOuts()["4"] == "" { // this also checks the password in both targets
		t.Error("there is no password to hand out")
	}
	// Later, a person turns it off.
	d.edited(ad, "s4@example.org,true", "s4@example.org,false")
	if again(d) {
		t.Error("an account that a person turned off was turned on")
	}

	// Another username means that a person has worked on it.
	d = cutOff()
	d.edited(ad, ",4,s4,", ",4,renamed,")
	if again(d) {
		t.Error("a changed account was turned on")
	}

	// An account that is off, but that Enrollwright never began.
	d = newDistrict(t)
	d.plan(ad, google)
	d.write(ad, d.read(ad)+"a-4,4,s4,s4@example.org,false,\"OU=300,OU=Students\",students-300,false,\n")
	if again(d) {
		t.Error("someone else's account was turned on")
	}
}

func TestTargetThatIsOff(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	before := d.read(google)
	d.off = google
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if !slices.Equal(r.Off, []config.Target{google}) || r.Made == 0 || r.Done() || len(r.Skipped) != 0 {
		t.Errorf("report %+v", r)
	}
	if d.read(google) != before {
		t.Error("the target that is off was changed")
	}
	if state := d.state(id); state != planstore.StatePartial {
		t.Errorf("the plan is %s", state)
	}

	// Only the target that is off has something left.
	if _, err := d.apply(t.Context(), id); !errors.Is(err, ErrTargetsOff) {
		t.Errorf("nothing to do: %v", err)
	}
	if state := d.state(id); state != planstore.StatePartial {
		t.Errorf("the plan is %s", state)
	}
	made := r.Made
	d.off = ""
	if r := d.wantDone(id); r.Earlier != made {
		t.Errorf("%d earlier changes, want %d", r.Earlier, made)
	}

	all := newDistrict(t)
	id = all.plan(google)
	all.off = google
	if _, err := all.apply(t.Context(), id); !errors.Is(err, ErrTargetsOff) {
		t.Errorf("every target is off: %v", err)
	}
	if state := all.state(id); state != planstore.StateReady {
		t.Errorf("the plan is %s", state)
	}
}

// A failure skips the rest for that student in that target, and nothing else.
func TestFailureSkipsOnlyThatAccount(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.wrap = failing(func(target config.Target, c core.Change) error {
		if target == google && c.StudentNumber == "1" && c.Kind == core.ChangeUpdate {
			return errors.New("Mei Li is odd")
		}
		return nil
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || r.Made != len(r.Plan.Steps)-r.Skipped[0].Changes {
		t.Fatalf("report %+v", r)
	}
	s := r.Skipped[0]
	if s.Target != google || s.StudentNumber != "1" || s.Kind != core.ChangeUpdate || s.Changes < 4 ||
		strings.Contains(s.Why, "Mei") || !strings.Contains(s.Detail, "Mei Li is odd") {
		t.Errorf("skipped %+v", s)
	}
	if !strings.Contains(d.read(google), "g-1,1,s1,s1@example.org,true,/Students/200,students-200,false") {
		t.Errorf("later changes for the student were made:\n%s", d.read(google))
	}
	if !strings.Contains(d.read(ad), `a-1,1,s1,s1@example.org,true,"OU=300,OU=Students"`) {
		t.Errorf("the other target was not changed:\n%s", d.read(ad))
	}
	if state := d.state(id); state != planstore.StatePartial {
		t.Errorf("the plan is %s", state)
	}
	d.wrap = nil
	d.wantDone(id)
}

func TestAccountChangedAfterThePlan(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(google)
	d.write(google, strings.Replace(d.read(google), "s1@example.org", "other@example.org", 1))
	for range 2 { // a second run must not make the change either
		r, err := d.apply(t.Context(), id)
		d.must(err)
		if len(r.Skipped) != 1 || r.Skipped[0].StudentNumber != "1" || r.Skipped[0].Why != "it changed after the plan was made" {
			t.Fatalf("report %+v", r)
		}
	}
	if !strings.Contains(d.read(google), "g-1,1,s1,other@example.org,true,/Students/200,students-200,false") {
		t.Errorf("the account was changed:\n%s", d.read(google))
	}
}

func TestStopsAfterFailuresInARow(t *testing.T) {
	for _, tt := range []struct {
		stop    int
		stopped bool
	}{{3, true}, {100, false}} {
		d := newDistrict(t)
		d.stop = tt.stop
		id := d.plan(ad, google)
		calls := 0
		d.wrap = failing(func(config.Target, core.Change) error {
			calls++
			return errors.New("broken")
		})
		r, err := d.apply(t.Context(), id)
		d.must(err)
		if (r.Stopped != "") != tt.stopped || r.Made != 0 {
			t.Errorf("stop after %d: %+v", tt.stop, r)
		}
		if tt.stopped && calls != tt.stop {
			t.Errorf("%d calls, want %d", calls, tt.stop)
		}
		if state := d.state(id); state != planstore.StatePartial {
			t.Errorf("the plan is %s", state)
		}
	}

	// A change that is made starts the count again.
	d := newDistrict(t)
	d.stop = 2
	id := d.plan(ad, google)
	calls := 0
	d.wrap = failing(func(config.Target, core.Change) error {
		if calls++; calls%2 == 1 {
			return errors.New("broken")
		}
		return nil
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if r.Stopped != "" || r.Made == 0 {
		t.Errorf("report %+v", r)
	}
}

func TestStopsWhenThePlanNoLongerFits(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	calls := 0
	d.wrap = failing(func(config.Target, core.Change) error {
		if calls++; calls == 3 {
			return fmt.Errorf("another server: %w", core.ErrNewPlan)
		}
		return nil
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if calls != 3 || r.Made != 2 || len(r.Skipped) != 1 || !strings.Contains(r.Stopped, "Make a new plan") {
		t.Errorf("%d calls, report %+v", calls, r)
	}
	if state := d.state(id); state != planstore.StatePartial {
		t.Errorf("the plan is %s", state)
	}

	// It can also show while the directory is read, before anything is changed.
	d = newDistrict(t)
	id = d.plan(google)
	before := d.read(google)
	d.wrap = func(_ config.Target, conn core.Connector) core.Connector { return unreadable{conn} }
	if _, err := d.apply(t.Context(), id); !errors.Is(err, core.ErrNewPlan) {
		t.Errorf("got error %v, want ErrNewPlan", err)
	}
	if state := d.state(id); state != planstore.StateReady || d.read(google) != before {
		t.Errorf("the plan is %s, or the directory was changed", state)
	}
}

// unreadable is a connector whose directory no longer fits any plan.
type unreadable struct{ core.Connector }

func (unreadable) List(context.Context) ([]core.Account, error) { return nil, core.ErrNewPlan }

func TestRetries(t *testing.T) {
	limited := func(after time.Duration) error {
		return &core.RetryableError{Err: errors.New("slow down"), After: after}
	}
	for name, tt := range map[string]struct {
		err      error
		failures int // how many tries fail
		tries    int
		min, max time.Duration
		made     bool
	}{
		"twice":            {limited(0), 2, 3, 1500 * time.Millisecond, 3 * time.Second, true},
		"always":           {limited(0), 99, maxTries, 15 * time.Second, 31 * time.Second, false},
		"asked to wait":    {limited(5 * time.Minute), 1, 2, 5 * time.Minute, 5*time.Minute + time.Second, true},
		"asked too much":   {limited(time.Hour), 99, 1, 0, 0, false},
		"timed out":        {fmt.Errorf("x: %w", context.DeadlineExceeded), 1, 2, 500 * time.Millisecond, time.Second, true},
		"another error":    {errors.New("no"), 99, 1, 0, 0, false},
		"changed account":  {core.ErrStaleVersion, 99, 1, 0, 0, false},
		"refused":          {core.ErrRefused, 99, 1, 0, 0, false},
		"plan doesn't fit": {core.ErrNewPlan, 99, 1, 0, 0, false},
		"account is gone":  {core.ErrNotFound, 99, 1, 0, 0, false},
		"nothing recorded": {errors.Join(limited(0), audit.ErrResultNotSaved), 99, 1, 0, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start, tries := time.Now(), 0
				err := Retry(t.Context(), func(context.Context) error {
					if tries++; tries <= tt.failures {
						return tt.err
					}
					return nil
				})
				if waited := time.Since(start); (err == nil) != tt.made || tries != tt.tries || waited < tt.min || waited > tt.max {
					t.Errorf("%v after %d tries and %v", err, tries, waited)
				}
			})
		})
	}
}

// planMany saves a plan that changes the first accounts of many in the same way. The
// students are numbered from 100.
func (d *district) planMany(accounts, changed int, want core.DesiredAccount) (id int64) {
	d.t.Helper()
	var rows strings.Builder
	for i := 100; i < 100+accounts; i++ {
		fmt.Fprintf(&rows, "g-%d,%d,s%d,s%d@example.org,true,/Students/300,students-300,false,\n", i, i, i, i)
	}
	d.write(google, header+rows.String())
	ctx := d.t.Context()
	d.with(func(in Input) {
		existing, err := preview.ReadTarget(ctx, in.Connectors[google])
		d.must(err)
		compare := plan.Input{Targets: []config.Target{google}, Existing: map[config.Target]plan.Existing{google: existing}}
		grade, err := core.ParseGrade("9")
		d.must(err)
		var students []core.Student
		for i := 100; i < 100+accounts; i++ {
			number := fmt.Sprint(i)
			compare.Students = append(compare.Students, number)
			students = append(students, core.Student{StudentNumber: number, Status: core.StatusInactive, First: "Mei", Last: "Li", Grade: grade, School: "300"})
			if i < 100+changed {
				want.Target, want.StudentNumber, want.Username, want.Email = string(google), number, "s"+number, "s"+number+"@example.org"
				compare.Desired = append(compare.Desired, want)
			}
		}
		made, err := plan.Make(compare)
		d.must(err)
		checked, err := guard.Check(guard.Input{
			Plan: made, Existing: compare.Existing, Students: compare.Students, ManagedOUs: in.Settings.Placement.ManagedOUs,
			MaxDisablePercent: in.Settings.Limits.MaxDisablePercent,
		})
		d.must(err)
		imported, err := in.DB.SaveImport(ctx, store.Import{Source: "a.csv", FileHash: "x", ImportedAt: d.now()}, students)
		d.must(err)
		created, err := in.Plans.Create(ctx, planstore.NewPlan{
			Checked: checked, ImportID: imported.ID, Person: "maker", TargetNames: map[config.Target]string{google: "google (file)"},
		})
		d.must(err)
		id = created.ID
	})
	if state := d.state(id); state != planstore.StateReady {
		d.t.Fatalf("the plan is %s, want it under the limits at first", state)
	}
	return id
}

// The limits count again, with the directory as it is now.
func TestLimitsAreCheckedAgain(t *testing.T) {
	groups := []string{"students-300"}
	for _, tt := range []struct {
		name  string
		count int // exactly at the limit of 2 or 10 percent
		want  core.DesiredAccount
		text  string
	}{
		{"disable", 20, core.DesiredAccount{Placement: "/Students/300"}, "20 accounts to disable"},
		{"move", 100, core.DesiredAccount{Enabled: true, Placement: "/Students/400", Groups: groups}, "100 accounts to move"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newDistrict(t)
			id := d.planMany(1000, tt.count, tt.want)
			// Someone turns off 500 others.
			text := d.read(google)
			for i := 600; i < 1100; i++ {
				text = strings.Replace(text, fmt.Sprintf("s%d@example.org,true", i), fmt.Sprintf("s%d@example.org,false", i), 1)
			}
			d.write(google, text)
			_, err := d.apply(t.Context(), id)
			if !errors.Is(err, ErrNeedsApproval) || !strings.Contains(err.Error(), tt.text) {
				t.Errorf("over a limit: %v", err)
			}
			if d.read(google) != text {
				t.Error("accounts were changed")
			}
			if state := d.state(id); state != planstore.StateReady {
				t.Errorf("the plan is %s", state)
			}
		})
	}
}

// A run that stops after the disables goes on. The moves to the holding OU that are
// left are more than the limit, but the accounts are off.
func TestMovesAfterDisablesNeedNoApproval(t *testing.T) {
	d := newDistrict(t)
	d.disablePercent = 25
	id := d.planMany(120, 30, core.DesiredAccount{Placement: "/Students/Disabled"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	disables := 0
	d.wrap = failing(func(_ config.Target, c core.Change) error {
		if c.Kind == core.ChangeMove {
			t.Error("an account was moved before the run stopped")
		}
		if c.Kind == core.ChangeDisable {
			if disables++; disables == 30 {
				cancel()
			}
		}
		return nil
	})
	r, err := d.apply(ctx, id)
	d.must(err)
	if disables != 30 || r.Made != 30 || r.Stopped == "" {
		t.Fatalf("%d disables, report %+v", disables, r)
	}
	d.wrap = nil
	d.wantDone(id)
	if n := strings.Count(d.read(google), ",false,/Students/Disabled,"); n != 30 {
		t.Errorf("%d accounts are off and in the holding OU, want 30", n)
	}
}

// What the guard refuses now is left out, and the rest is done.
func TestRefusalsAreCheckedAgain(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(google)
	d.write(google, strings.Replace(d.read(google), "students-200,false", "students-200,true", 1)) // student 1 is an admin now
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || r.Skipped[0].StudentNumber != "1" || !strings.Contains(r.Skipped[0].Why, "admin role") ||
		r.Made+r.Skipped[0].Changes != len(r.Plan.Steps) {
		t.Errorf("report %+v", r)
	}
}

// If a person turned the account off first, it isn't Enrollwright's to turn on.
func TestDisabledByAPersonFirst(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(google)
	d.write(google, strings.Replace(d.read(google), "s2@example.org,true", "s2@example.org,false", 1))
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if off := d.turnedOff(); len(off) != 0 {
		t.Errorf("turned off by Enrollwright: %+v", off)
	}
	// So it also stays where that person left it.
	if len(r.Skipped) != 1 || r.Skipped[0].Kind != core.ChangeRemoveGroup || !strings.Contains(r.Skipped[0].Why, "someone else") {
		t.Errorf("skipped %+v", r.Skipped)
	}
	if text := d.read(google); !strings.Contains(text, "s2@example.org,false,/Students/300,students-300,") {
		t.Errorf("the account was changed:\n%s", text)
	}
}

// An account that was made by hand after the plan could be the student's.
func TestNoSecondAccount(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.edited(google, "g-9,", "g-4,,mei.li,S4@Example.org,true,/Students/300,,false,\ng-9,")
	report, err := d.apply(t.Context(), id)
	d.must(err)
	for _, target := range []config.Target{ad, google} {
		if strings.Contains(d.read(target), ",4,s4,") {
			t.Errorf("student 4 got an account in %s", target)
		}
		if !strings.Contains(d.read(target), ",5,s5,") {
			t.Errorf("student 5 got no account in %s", target)
		}
		if !slices.ContainsFunc(report.Skipped, func(s Skip) bool {
			return s.Target == target && s.StudentNumber == "4" && strings.HasPrefix(s.Why, string(rules.ReviewAccountMayExist))
		}) {
			t.Errorf("%s: skipped %+v", target, report.Skipped)
		}
	}
}

// The plan can be older than the settings of the target, or its scan.
func TestNoNewAccountsWithoutAScan(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.edit("DELETE FROM adopt_targets WHERE target = 'google'")
	report, err := d.apply(t.Context(), id)
	d.must(err)
	if strings.Contains(d.read(google), ",5,s5,") || !strings.Contains(d.read(ad), ",5,s5,") {
		t.Errorf("only AD was scanned:\n%s\n%s", d.read(google), d.read(ad))
	}
	found := 0
	for _, s := range report.Skipped {
		if s.Kind == core.ChangeCreate && s.Target == google && strings.HasPrefix(s.Why, string(guard.ReviewScanNeeded)) {
			found++
		}
	}
	if found != 2 {
		t.Errorf("skipped %+v", report.Skipped)
	}
}

func TestInterrupted(t *testing.T) {
	clean := newDistrict(t)
	clean.wantDone(clean.plan(ad, google))

	d := newDistrict(t)
	id := d.plan(ad, google)
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	d.wrap = func(_ config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			if calls++; calls == 5 {
				cancel()
			}
			if err := ctx.Err(); err != nil {
				t.Error("the current change was cut off")
			}
			return conn.Apply(ctx, c)
		}}
	}
	r, err := d.apply(ctx, id)
	d.must(err)
	if r.Made != 5 || calls != 5 || r.Stopped == "" || d.state(id) != planstore.StatePartial {
		t.Errorf("report %+v", r)
	}
	d.wantDone(id)
	if d.readPlain(google) != clean.readPlain(google) || d.readPlain(ad) != clean.readPlain(ad) {
		t.Error("the result is not that of a run without a break")
	}

	// During a wait, the change is not made.
	d = newDistrict(t)
	id = d.plan(google)
	ctx, cancel = context.WithCancel(t.Context())
	d.wrap = failing(func(config.Target, core.Change) error {
		cancel()
		return &core.RetryableError{After: time.Minute}
	})
	r, err = d.apply(ctx, id)
	d.must(err)
	if r.Made != 0 || r.Stopped == "" || len(r.Skipped) != 0 {
		t.Errorf("report %+v", r)
	}
}

// Without the audit log, nothing may be changed.
func TestAuditLogCannotBeWritten(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(google)
	before := d.read(google)
	d.edit(`CREATE TRIGGER broken BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	r, err := d.apply(t.Context(), id)
	if !errors.Is(err, audit.ErrNotSent) || r == nil || r.Made != 0 || d.read(google) != before {
		t.Errorf("report %+v, error %v", r, err)
	}
	d.edit("DROP TRIGGER broken")

	// Only the result can't be saved.
	d.edit(`CREATE TRIGGER broken BEFORE INSERT ON audit_events WHEN new.result <> 'started' BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	r, err = d.apply(t.Context(), id)
	if !errors.Is(err, audit.ErrResultNotSaved) || r == nil || r.Made != 0 {
		t.Errorf("report %+v, error %v", r, err)
	}
	d.edit("DROP TRIGGER broken")
	d.wantDone(id)
}

func TestEditedProgress(t *testing.T) {
	for _, query := range []string{
		"UPDATE plan_progress SET target_id = 'g-9' WHERE position = 1",
		"UPDATE plan_progress SET version = 'x' WHERE position = 1",
		"UPDATE plan_progress SET position = 90 WHERE position = 1",
	} {
		d := newDistrict(t)
		id := d.plan(ad, google)
		d.off = google
		_, err := d.apply(t.Context(), id)
		d.must(err)
		d.off = ""
		before := d.read(google)
		d.edit("PRAGMA foreign_keys = 0; " + query)
		if _, err := d.apply(t.Context(), id); !errors.Is(err, planstore.ErrEdited) || d.read(google) != before {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestTargetsOn(t *testing.T) {
	enabled := []store.EnabledTarget{{Target: "google", Connector: "google (file)"}, {Target: "entra", Connector: "entra"}}
	on := TargetsOn(enabled, map[config.Target]string{google: "google", ad: "active_directory"})
	if on[google] || on[ad] || on[config.TargetEntra] {
		t.Errorf("on: %v, but google was a file when it was turned on", on)
	}
	if on := TargetsOn(enabled, map[config.Target]string{google: "google (file)"}); !on[google] {
		t.Error("google is off")
	}
}

// If an OU can't be created, only what needs it is skipped.
func TestFailedOU(t *testing.T) {
	step := func(kind core.ChangeKind, number, placement string) plan.Step {
		return plan.Step{Target: google, Change: core.Change{
			ID: string(kind) + number + placement, Kind: kind, StudentNumber: number, After: map[string]string{core.KeyPlacement: placement},
		}}
	}
	r := &run{failedOUs: map[config.Target][]string{google: {"/Students/New"}, ad: {`OU=A\, B,OU=Students`}}}
	for _, tt := range []struct {
		step plan.Step
		want bool
	}{
		{step(core.ChangeCreateOU, "", "/Students/New/Grade 9"), true},
		{step(core.ChangeMove, "1", "/students/new"), true},
		{step(core.ChangeCreate, "1", "/Students/New/Grade 9"), true},
		{step(core.ChangeMove, "1", "/Students/Newer"), false},
		{step(core.ChangeMove, "1", "/Students"), false},
		{plan.Step{Target: google, Change: core.Change{Kind: core.ChangeDisable}}, false},
		{plan.Step{Target: ad, Change: core.Change{Kind: core.ChangeMove, After: map[string]string{core.KeyPlacement: `OU=9,OU=A\, B,OU=Students`}}}, true},
	} {
		if got := r.needsFailedOU(tt.step); got != tt.want {
			t.Errorf("%s: %v", tt.step.Change.After, got)
		}
	}
}

// A new account gets the same first password in AD and Google, whether it is made
// in one plan or in two, on different days.
func TestSamePasswordInEveryTarget(t *testing.T) {
	d := newDistrict(t)
	d.wantDone(d.plan(ad, google))
	together := d.handOuts()
	if len(together) != 2 || together["4"] == "" || together["4"] == together["5"] {
		t.Fatalf("%d first passwords, want another one for each new student", len(together))
	}

	d = newDistrict(t)
	now := time.Now()
	d.now = func() time.Time { return now }
	d.wantDone(d.plan(ad))
	first := d.handOuts()
	now = now.Add(3 * 24 * time.Hour)
	d.wantDone(d.plan(google))
	if both := d.handOuts(); len(first) != 2 || !reflect.DeepEqual(first, both) { // it also checks the accounts
		t.Error("a later plan gave the students another password")
	}
	for number, password := range first {
		d.checkPassword(google, number, core.NewSecret(password))
	}
}

// The run is cut off after the account in one target was made. A resumed run
// must give the other target the password that is saved.
func TestResumedRunUsesTheSavedPassword(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.wrap = failing(func(target config.Target, c core.Change) error {
		if target == google && c.Kind == core.ChangeCreate {
			return errors.New("broken")
		}
		return nil
	})
	_, err := d.apply(t.Context(), id)
	d.must(err)
	var before map[string]string
	d.with(func(in Input) {
		list, err := in.DB.HandOuts(t.Context(), d.now())
		d.must(err)
		keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
		d.must(err)
		before = map[string]string{}
		for _, h := range list {
			password, err := keys.Decrypt(h.Ciphertext, h.StudentNumber)
			d.must(err)
			before[h.StudentNumber] = password.Reveal()
			d.checkPassword(ad, h.StudentNumber, password)
			if !h.Unclear || len(h.Uses) != 1 {
				t.Errorf("student %s: unclear %v, uses %+v", h.StudentNumber, h.Unclear, h.Uses)
			}
		}
	})
	d.wrap = nil
	d.wantDone(id)
	after := d.handOuts()
	if len(before) != 2 || !reflect.DeepEqual(before, after) {
		t.Error("the resumed run made other passwords")
	}
	for number, password := range after {
		d.checkPassword(google, number, core.NewSecret(password))
	}
}

// If the data key is lost after one account was made, only that student waits.
func TestLostDataKey(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.wrap = failing(func(target config.Target, c core.Change) error {
		if target == google {
			return errors.New("broken")
		}
		return nil
	})
	_, err := d.apply(t.Context(), id)
	d.must(err)
	d.wrap = nil
	d.must(os.Remove(filepath.Join(d.folder, "secrets", "data-key")))
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 2 || r.Stopped != "" {
		t.Fatalf("report %+v", r)
	}
	for _, s := range r.Skipped {
		if s.Kind != core.ChangeCreate || s.Target != google || !strings.Contains(s.Why, "data key") {
			t.Errorf("skipped %+v", s)
		}
	}
	if !strings.Contains(d.read(google), "g-3,3,s3,s3@example.org,true") {
		t.Error("the other students' changes were not made")
	}
}

// Nothing that a person can read about a run has a password in it.
func TestPasswordsStayOutOfTheReport(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(ad, google)
	d.wrap = failing(func(target config.Target, c core.Change) error {
		if c.StudentNumber == "4" && c.Kind == core.ChangeCreate && target == google {
			return fmt.Errorf("the password %s is not allowed", c.Password.Reveal())
		}
		return nil
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || !strings.Contains(r.Skipped[0].Detail, "is not allowed") {
		t.Fatalf("skipped %+v", r.Skipped)
	}
	d.wrap = nil
	report := fmt.Sprintf("%+v", r)
	d.wantDone(id)
	for number, password := range d.handOuts() {
		if strings.Contains(report, password) {
			t.Errorf("the report has the password of student %s in it", number)
		}
		d.with(func(in Input) {
			d.must(in.DB.EachAuditEvent(t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
				if strings.Contains(fmt.Sprintf("%+v", e), password) {
					t.Errorf("event %d has a password in it", e.ID)
				}
				return nil
			}))
		})
	}
}

// A hold that is newer than the plan stops the disable and what goes with it.
func TestHoldAddedAfterThePlan(t *testing.T) {
	today := time.Date(2027, time.June, 10, 12, 0, 0, 0, time.UTC)
	for name, tt := range map[string]struct {
		until time.Time
		held  bool
	}{
		"last day": {today.Truncate(24 * time.Hour), true},
		"ended":    {today.Truncate(24*time.Hour).AddDate(0, 0, -1), false},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDistrict(t)
			d.now = func() time.Time { return today }
			id := d.plan(ad, google)
			d.with(func(in Input) {
				d.must(in.DB.AddHold(t.Context(), store.Hold{StudentNumber: "2", Until: tt.until, Reason: "summer", Person: "tech", At: today}, tt.until))
			})
			r, err := d.apply(t.Context(), id)
			d.must(err)
			if on := strings.Contains(d.read(google), "s2@example.org,true"); on != tt.held {
				t.Errorf("the account is on: %t", on)
			}
			if !tt.held {
				if !r.Done() {
					t.Errorf("skipped %+v", r.Skipped)
				}
				return
			}
			if !strings.Contains(d.read(google), "s2@example.org,true,/Students/300,students-300,") {
				t.Error("the held account lost its OU or groups")
			}
			if len(r.Skipped) != 2 || r.Made != len(r.Plan.Steps)-4 || !strings.Contains(r.Skipped[0].Why, "on hold through 2027-06-10") {
				t.Errorf("made %d of %d, skipped %+v", r.Made, len(r.Plan.Steps), r.Skipped)
			}
			if state := d.state(id); state != planstore.StatePartial {
				t.Errorf("the plan is %s", state)
			}
			// Once the hold is removed, the same plan can finish.
			d.with(func(in Input) { d.must(in.DB.RemoveHold(t.Context(), "2")) })
			d.wantDone(id)
		})
	}
}

// If a later step fails, the account is off all the same, and applying the plan
// again does the rest.
func TestAccountIsOffFirst(t *testing.T) {
	d := newDistrict(t)
	id := d.plan(google)
	d.wrap = failing(func(_ config.Target, c core.Change) error {
		if c.StudentNumber == "2" && c.Kind == core.ChangeRemoveGroup {
			return errors.New("not now")
		}
		return nil
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || r.Skipped[0].Kind != core.ChangeRemoveGroup {
		t.Errorf("skipped %+v", r.Skipped)
	}
	if text := d.read(google); !strings.Contains(text, "s2@example.org,false,/Students/300,students-300,") {
		t.Errorf("the account is on:\n%s", text)
	}
	if off := d.turnedOff(); len(off) != 1 {
		t.Errorf("turned off by Enrollwright: %+v", off)
	}
	d.wrap = nil
	d.wantDone(id)
	if text := d.read(google); !strings.Contains(text, "s2@example.org,false,/Students/300,,") {
		t.Errorf("the group is still there:\n%s", text)
	}
}

func TestResetAfterThePlan(t *testing.T) {
	d := newDistrict(t)
	d.passwords = map[config.Target][]string{google: {"1", "3"}}
	d.now = func() time.Time { return time.Now().Add(-time.Hour) }
	id := d.plan(google)
	d.now = time.Now
	d.with(func(in Input) {
		for number, at := range map[string]time.Time{"1": time.Now(), "3": time.Now().Add(-2 * time.Hour)} {
			_, err := in.DB.AddPasswordReset(t.Context(), store.PasswordReset{
				StudentNumber: number, Person: "tester", At: at, ExpiresAt: at.Add(time.Hour),
				Accounts: []store.ResetAccount{{Target: string(google), Connector: "google (file)", TargetID: "g-" + number}},
			})
			d.must(err)
		}
	})
	r, err := d.apply(t.Context(), id)
	d.must(err)
	if len(r.Skipped) != 1 || r.Skipped[0].StudentNumber != "1" || !strings.Contains(r.Skipped[0].Why, "staff reset") {
		t.Errorf("skipped %+v", r.Skipped)
	}
	if got := d.handOuts(); got["1"] != "" || got["3"] == "" {
		t.Errorf("passwords of students 1 and 3: %q, %q", got["1"], got["3"])
	}
}
