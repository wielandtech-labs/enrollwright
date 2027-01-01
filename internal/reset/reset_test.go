// SPDX-License-Identifier: AGPL-3.0-or-later

package reset

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const (
	ad     = config.TargetAD
	entra  = config.TargetEntra
	google = config.TargetGoogle
	header = "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash,must_change_password\n"
)

// district has three students in grade 9, one in grade 1 and one who left. Each
// target is a file.
type district struct {
	t       *testing.T
	folder  string
	targets []config.Target
	off     []config.Target
	// fail can make a change fail. Made says that it was made all the same.
	fail func(config.Target) (err error, made bool)
	sent []config.Target // every change that was tried
	// unseen holds the IDs of accounts that the search doesn't show yet.
	unseen []string
	listed []config.Target // every target that was listed
}

func newDistrict(t *testing.T, targets ...config.Target) *district {
	t.Helper()
	d := &district{t: t, folder: t.TempDir(), targets: targets}
	for _, target := range targets {
		text := header
		for _, n := range []string{"1", "2", "3", "4", "5"} {
			ou := "/Students/300"
			if target == ad {
				ou = "\"OU=300,OU=Students\""
			}
			text += fmt.Sprintf("%s-%s,%s,s%s,s%s@example.org,true,%s,,false,,\n", target, n, n, n, n, ou)
		}
		d.write(target, text)
	}
	grade := func(text string) core.Grade {
		g, err := core.ParseGrade(text)
		d.must(err)
		return g
	}
	d.with(func(in Input) {
		student := func(number string, g core.Grade, status core.Status) core.Student {
			return core.Student{StudentNumber: number, Status: status, First: "Mei", Last: "Li", Grade: g, School: "300"}
		}
		_, err := in.DB.SaveImport(t.Context(), store.Import{Source: "a.csv", FileHash: "x", ImportedAt: time.Now()}, []core.Student{
			student("1", grade("9"), core.StatusActive), student("2", grade("9"), core.StatusActive), student("3", grade("9"), core.StatusActive),
			student("4", grade("1"), core.StatusActive), student("5", grade("9"), core.StatusInactive),
		})
		d.must(err)
	})
	return d
}

func (d *district) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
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

func (d *district) edit(target config.Target, old, new string) {
	d.t.Helper()
	text := d.read(target)
	if strings.Count(text, old) != 1 {
		d.t.Fatalf("%q is not there once:\n%s", old, text)
	}
	d.write(target, strings.Replace(text, old, new, 1))
}

type connector struct {
	core.Connector
	target config.Target
	d      *district
}

func (c connector) Apply(ctx context.Context, change core.Change) (core.Result, error) {
	c.d.sent = append(c.d.sent, c.target)
	if c.d.fail != nil {
		if err, made := c.d.fail(c.target); err != nil {
			if made {
				_, applyErr := c.Connector.Apply(ctx, change)
				c.d.must(applyErr)
			}
			// As bad as a directory can be.
			return core.Result{}, fmt.Errorf("Mei Li: %q: %w", change.Password.Reveal(), err)
		}
	}
	return c.Connector.Apply(ctx, change)
}

// search says whether the targets have a search by student number. TestWithTheSearch
// turns it on, and the other tests list every account.
var search bool

// lister is a Reader without a search.
type lister struct {
	core.Reader
	target config.Target
	d      *district
}

func (l lister) List(ctx context.Context) ([]core.Account, error) {
	l.d.listed = append(l.d.listed, l.target)
	return l.Reader.List(ctx)
}

// finder is the search, which can miss accounts.
type finder struct {
	core.StudentFinder
	d *district
}

func (f finder) FindStudent(ctx context.Context, number string) ([]core.Account, error) {
	accounts, err := f.StudentFinder.FindStudent(ctx, number)
	return slices.DeleteFunc(accounts, func(a core.Account) bool { return slices.Contains(f.d.unseen, a.TargetID) }), err
}

func (c connector) List(ctx context.Context) ([]core.Account, error) {
	return lister{c.Connector, c.target, c.d}.List(ctx)
}

// with opens everything anew, as each command does.
func (d *district) with(use func(Input)) {
	d.t.Helper()
	ctx := d.t.Context()
	var names, files []string
	for _, target := range d.targets {
		names = append(names, string(target))
		files = append(files, fmt.Sprintf("%s: '%s'", target, d.path(target)))
	}
	settings, err := config.Parse("test.yaml", fmt.Appendf(nil, `district: {timezone: UTC}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [%s]
allow_ad_and_entra: %t
google: {customer_id: C0test, group_domain: students.example.org}
file_targets: {%s}
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students]}
password: {initial: 'Welcome-{{ .StudentNumber }}'}
`, strings.Join(names, ", "), slices.Contains(d.targets, ad) && slices.Contains(d.targets, entra), strings.Join(files, ", ")))
	d.must(err)
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	d.must(err)
	db, err := store.Open(ctx, filepath.Join(d.folder, "e.db"))
	d.must(err)
	defer func() { d.must(db.Close()) }()
	log, err := audit.Open(ctx, db, keys, time.Now)
	d.must(err)
	in := Input{Settings: settings, DB: db, Keys: keys, Log: log, Person: "tester", Now: time.Now,
		Readers: map[config.Target]core.Reader{}, Connectors: map[config.Target]core.Connector{}}
	for _, target := range d.targets {
		reader, err := file.OpenReader(string(target), d.path(target))
		d.must(err)
		in.Readers[target] = lister{reader, target, d}
		if search {
			in.Readers[target] = struct {
				lister
				finder
			}{lister{reader, target, d}, finder{reader, d}}
		}
		if slices.Contains(d.off, target) {
			continue
		}
		dir, err := file.Open(string(target), d.path(target))
		d.must(err)
		defer func() { d.must(dir.Close()) }()
		in.Connectors[target] = connector{dir, target, d}
		if search {
			in.Connectors[target] = struct {
				connector
				finder
			}{connector{dir, target, d}, finder{dir, d}}
		}
	}
	use(in)
}

func (d *district) reset(number string) (r *Result, err error) {
	d.t.Helper()
	d.with(func(in Input) { r, err = Reset(d.t.Context(), in, number) })
	return r, err
}

func (d *district) retry() (list []Retried) {
	d.t.Helper()
	d.with(func(in Input) {
		var err error
		list, err = Retry(d.t.Context(), in)
		d.must(err)
	})
	return list
}

// status returns the students who are out of step, with a "+" if a retry can help.
func (d *district) status() (found string) {
	d.t.Helper()
	d.with(func(in Input) {
		list, err := Status(d.t.Context(), &in.DB.View)
		d.must(err)
		for _, s := range list {
			found += s.StudentNumber
			if s.Waiting {
				found += "+"
			}
		}
	})
	return found
}

func (d *district) works(target config.Target, number string, password core.Secret) bool {
	d.t.Helper()
	dir, err := file.OpenReader(string(target), d.path(target))
	d.must(err)
	ok, err := dir.CheckPassword(d.t.Context(), string(target)+"-"+number, password)
	d.must(err)
	return ok
}

// noTrace fails if a password is in the database, its files or the secrets, or if
// the audit log says too much.
func (d *district) noTrace(passwords ...core.Secret) {
	d.t.Helper()
	files, err := filepath.Glob(filepath.Join(d.folder, "*"))
	d.must(err)
	more, err := filepath.Glob(filepath.Join(d.folder, "secrets", "*"))
	d.must(err)
	for _, path := range append(files, more...) {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			continue
		}
		data, err := os.ReadFile(path)
		d.must(err)
		for _, p := range passwords {
			if bytes.Contains(data, []byte(p.Reveal())) {
				d.t.Errorf("%s has a password in it", filepath.Base(path))
			}
		}
	}
	d.with(func(in Input) {
		d.must(in.DB.EachAuditEvent(d.t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
			if e.Kind != "set_password" || e.Person != "tester" || e.PlanID != 0 || strings.Contains(fmt.Sprintf("%+v", e), "Mei") {
				d.t.Errorf("event %+v", e)
			}
			return nil
		}))
	})
}

func down(targets ...config.Target) func(config.Target) (error, bool) {
	return func(target config.Target) (error, bool) {
		if slices.Contains(targets, target) {
			return &core.RetryableError{Err: errors.New("no answer")}, false
		}
		return nil, false
	}
}

func TestOnePasswordEverywhere(t *testing.T) {
	d := newDistrict(t, google, entra, ad) // the order in the settings doesn't matter
	r, err := d.reset("1")
	d.must(err)
	if !r.Done() || r.Unclear || len(r.Missing) != 0 || r.Student.School != "300" {
		t.Fatalf("%+v", r)
	}
	if !slices.Equal(d.sent, []config.Target{ad, entra, google}) {
		t.Errorf("written in the order %v", d.sent)
	}
	for _, target := range d.targets {
		if !d.works(target, "1", r.Password) {
			t.Errorf("the password doesn't work in %s", target)
		}
		if strings.Count(d.read(target), "pbkdf2") != 1 {
			t.Errorf("%s: other accounts were changed", target)
		}
	}
	// Not the district's template, which anyone can guess.
	if strings.Contains(r.Password.Reveal(), "Welcome") || strings.Count(r.Password.Reveal(), "-") != 3 {
		t.Error("the password is not a passphrase")
	}
	if got := d.status(); got != "" {
		t.Errorf("out of step: %s", got)
	}
	d.with(func(in Input) {
		list, err := in.DB.PasswordResets(t.Context())
		d.must(err)
		if len(list) != 1 || list[0].Ciphertext != nil {
			t.Error("the password is still saved")
		}
	})
	d.noTrace(r.Password)
	again, err := d.reset("1")
	d.must(err)
	if again.Password == r.Password || !d.works(google, "1", again.Password) || d.works(google, "1", r.Password) {
		t.Error("the second reset gave no new password")
	}
}

func TestMustChange(t *testing.T) {
	for _, c := range []struct {
		targets []config.Target
		number  string
		want    config.Target // the one that asks
	}{
		{[]config.Target{ad, google}, "1", ad},
		{[]config.Target{google}, "1", google},
		{[]config.Target{entra}, "1", entra},
		{[]config.Target{entra, google}, "1", ""}, // it would never reach Google
		{[]config.Target{ad, entra, google}, "1", ad},
		{[]config.Target{ad, google}, "4", ""}, // too young
	} {
		d := newDistrict(t, c.targets...)
		r, err := d.reset(c.number)
		d.must(err)
		if r.MustChange != (c.want != "") {
			t.Errorf("%v, student %s: must change = %v", c.targets, c.number, r.MustChange)
		}
		for _, target := range c.targets {
			dir, err := file.OpenReader(string(target), d.path(target))
			d.must(err)
			got, err := dir.CheckMustChange(t.Context(), string(target)+"-"+c.number)
			d.must(err)
			if got != (target == c.want) {
				t.Errorf("%v, student %s: %s asks = %v", c.targets, c.number, target, got)
			}
		}
	}
}

func TestRetryClearsTheWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		r, err := d.reset("1")
		d.must(err)
		if r.Password.IsZero() || r.Done() || !r.Accounts[0].Done || r.Accounts[1].Done || !d.works(ad, "1", r.Password) || d.works(google, "1", r.Password) {
			t.Fatalf("%+v", r)
		}
		if strings.Contains(r.Accounts[1].Why, "Mei") || strings.Contains(r.Accounts[1].Detail, r.Password.Reveal()) {
			t.Errorf("it says too much: %+v", r.Accounts[1])
		}
		if got := d.status(); got != "1+" {
			t.Errorf("out of step: %q", got)
		}
		d.noTrace(r.Password)

		time.Sleep(time.Hour)
		if list := d.retry(); len(list) != 1 || list[0].Done() || list[0].NewReset || d.status() != "1+" {
			t.Errorf("while Google is still down: %+v", list)
		}
		d.fail, d.sent = nil, nil
		if list := d.retry(); len(list) != 1 || !list[0].Done() {
			t.Errorf("%+v", list)
		}
		if !d.works(google, "1", r.Password) || !d.works(ad, "1", r.Password) || d.status() != "" {
			t.Errorf("after the retry, out of step: %q", d.status())
		}
		if !slices.Equal(d.sent, []config.Target{google}) {
			t.Errorf("the retry wrote %v", d.sent)
		}
		if list := d.retry(); len(list) != 0 {
			t.Errorf("a second retry: %+v", list)
		}
		d.noTrace(r.Password)
	})
}

func TestNewerResetCancelsTheRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		older, err := d.reset("1")
		d.must(err)

		// One that is refused changes nothing, so the older retry goes on.
		d.fail = func(config.Target) (error, bool) { return core.ErrRefused, false }
		refused, err := d.reset("1")
		d.must(err)
		if !refused.Password.IsZero() || refused.Unclear || len(refused.Accounts) != 1 || d.status() != "1+" {
			t.Fatalf("%+v, out of step %q", refused, d.status())
		}

		d.fail = down(google)
		newer, err := d.reset("1")
		d.must(err)
		d.fail = nil
		if list := d.retry(); len(list) != 1 || !list[0].Done() {
			t.Errorf("%+v", list)
		}
		for _, target := range d.targets {
			if !d.works(target, "1", newer.Password) || d.works(target, "1", older.Password) {
				t.Errorf("%s has the wrong password", target)
			}
		}

		// Also if the newer one works everywhere at once.
		d.fail = down(google)
		older, err = d.reset("2")
		d.must(err)
		d.fail = nil
		newer, err = d.reset("2")
		d.must(err)
		if list := d.retry(); len(list) != 0 || !d.works(google, "2", newer.Password) || d.status() != "" {
			t.Errorf("the older password was sent: %+v", list)
		}
		d.noTrace(older.Password, newer.Password)
	})
}

func TestRetryNeverOverwritesANewerPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		_, err := d.reset("1")
		d.must(err)
		hash := func(text string) string {
			i := strings.Index(text, "pbkdf2")
			return text[i : i+strings.IndexAny(text[i:], ",\n")]
		}
		// The student chooses another one, here the one from another reset.
		donor := newDistrict(t, ad)
		_, err = donor.reset("1")
		d.must(err)
		d.edit(ad, hash(d.read(ad)), hash(donor.read(ad)))

		d.fail, d.sent = nil, nil
		before := d.read(google)
		if list := d.retry(); len(list) != 1 || !list[0].NewReset || list[0].Done() {
			t.Errorf("%+v", list)
		}
		if d.read(google) != before || len(d.sent) != 0 {
			t.Error("the older password was sent")
		}
		if got := d.status(); got != "1" {
			t.Errorf("out of step: %q", got)
		}
		if list := d.retry(); len(list) != 0 {
			t.Errorf("it was kept: %+v", list)
		}
		r, err := d.reset("1")
		d.must(err)
		if !r.Done() || d.status() != "" {
			t.Errorf("another reset doesn't clear the warning: %q", d.status())
		}
	})
}

func TestUnclearFirstWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, made := range []bool{true, false} {
			d := newDistrict(t, ad, google)
			tries := 0
			// Then the account is not as it was, or the directory refuses. Neither
			// says that the first try failed.
			d.fail = func(target config.Target) (error, bool) {
				if tries++; tries == 1 {
					return &core.RetryableError{Err: errors.New("no answer")}, made
				}
				return core.ErrRefused, false
			}
			r, err := d.reset("1")
			d.must(err)
			if !r.Unclear || !r.Password.IsZero() || r.Done() || slices.Contains(d.sent, google) {
				t.Errorf("made %v: %+v, sent to %v", made, r, d.sent)
			}
			if got := d.status(); got != "1" {
				t.Errorf("out of step: %q", got)
			}
			d.fail = nil
			if list := d.retry(); len(list) != 0 {
				t.Errorf("the password is still saved: %+v", list)
			}
			r, err = d.reset("1")
			d.must(err)
			if !r.Done() || d.status() != "" {
				t.Errorf("a second reset: %+v", r)
			}
		}
	})
}

// The program can be killed at any write.
func TestKilledDuringAReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, at := range []config.Target{ad, google} {
			d := newDistrict(t, ad, google)
			d.fail = func(target config.Target) (error, bool) {
				if target == at {
					panic("killed")
				}
				return nil, false
			}
			func() {
				defer func() { _ = recover() }()
				_, _ = d.reset("1")
			}()
			d.fail = nil
			want := map[config.Target]string{ad: "1", google: "1+"}[at]
			if got := d.status(); got != want {
				t.Errorf("killed at %s: out of step %q, want %q", at, got, want)
			}
			before := d.read(google)
			list := d.retry()
			if at == ad && (len(list) != 1 || !list[0].NewReset || d.read(google) != before || d.status() != "1") {
				t.Errorf("killed at %s: %+v", at, list)
			}
			if at == google && (len(list) != 1 || !list[0].Done() || d.status() != "") {
				t.Errorf("killed at %s: %+v", at, list)
			}
		}
	})
}

func TestRefusals(t *testing.T) {
	for _, c := range []struct {
		name, number string
		change       func(*district)
		want         string
	}{
		{"unknown", "77", nil, "ever imported"},
		{"inactive", "5", nil, "not active"},
		{"disabled in the first", "1", func(d *district) { d.edit(ad, "s1@example.org,true", "s1@example.org,false") }, "active_directory is turned off"},
		{"disabled in the second", "1", func(d *district) { d.edit(google, "s1@example.org,true", "s1@example.org,false") }, "google is turned off"},
		{"target off", "1", func(d *district) { d.off = []config.Target{google} }, "target enable google"},
		{"admin", "1", func(d *district) {
			d.edit(google, "s1@example.org,true,/Students/300,,false", "s1@example.org,true,/Students/300,,true")
		}, "protected_account"},
		{"outside", "1", func(d *district) { d.edit(google, "s1@example.org,true,/Students/300", "s1@example.org,true,/Staff") }, "outside_managed_ous"},
		{"two accounts", "1", func(d *district) { d.edit(google, "google-2,2,", "google-2,1,") }, "duplicate_accounts"},
		{"no account", "1", func(d *district) { d.edit(google, "google-1,1,", "google-1,,"); d.edit(ad, "-1,1,", "-1,,") }, "no account"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDistrict(t, ad, google)
			if c.change != nil {
				c.change(d)
			}
			before := d.read(ad) + d.read(google)
			r, err := d.reset(c.number)
			refusal, ok := errors.AsType[Refusal](err)
			if !ok || r != nil || !strings.Contains(refusal.Error(), c.want) || strings.Contains(refusal.Error(), "Mei") {
				t.Errorf("%+v, %v", r, err)
			}
			if d.read(ad)+d.read(google) != before || len(d.sent) != 0 || d.status() != "" {
				t.Error("something was changed")
			}
		})
	}
}

func TestNoAccountInOneTarget(t *testing.T) {
	d := newDistrict(t, ad, google)
	d.edit(google, "google-1,1,", "google-1,,")
	d.off = []config.Target{google} // it doesn't matter, as there is no account
	r, err := d.reset("1")
	d.must(err)
	if !r.Done() || !d.works(ad, "1", r.Password) || !slices.Equal(r.Missing, []string{"google (file)"}) || d.status() != "" {
		t.Errorf("%+v", r)
	}
}

// What was allowed at the reset may not be any more.
func TestRetryChecksAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		_, err := d.reset("1")
		d.must(err)
		d.fail, d.sent = nil, nil
		d.edit(google, "s1@example.org,true", "s1@example.org,false")
		if list := d.retry(); len(list) != 1 || list[0].Why == "" || list[0].NewReset {
			t.Errorf("%+v", list)
		}
		d.edit(google, "s1@example.org,false", "s1@example.org,true")
		d.off = []config.Target{google}
		if list := d.retry(); len(list) != 1 || list[0].Why == "" || list[0].NewReset || len(d.sent) != 0 {
			t.Errorf("%+v", list)
		}
		d.off = nil
		if list := d.retry(); len(list) != 1 || !list[0].Done() {
			t.Errorf("%+v", list)
		}
	})
}

func TestSavedPasswordExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		_, err := d.reset("1")
		d.must(err)
		d.fail, d.sent = nil, nil
		time.Sleep(Lifetime + time.Minute)
		if list := d.retry(); len(list) != 0 || len(d.sent) != 0 || d.status() != "1" {
			t.Errorf("%+v, sent %v, out of step %q", list, d.sent, d.status())
		}
		d.with(func(in Input) {
			list, err := in.DB.PasswordResets(t.Context())
			d.must(err)
			if len(list) != 1 || list[0].Ciphertext != nil {
				t.Error("the password is still saved")
			}
		})
	})
}

func TestLostDataKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		_, err := d.reset("1")
		d.must(err)
		d.fail, d.sent = nil, nil
		d.must(os.Remove(filepath.Join(d.folder, "secrets", "data-key")))
		if list := d.retry(); len(list) != 1 || !list[0].NewReset || len(d.sent) != 0 || d.status() != "1" {
			t.Errorf("%+v", list)
		}
	})
}

// Three targets, and the one in the middle is down.
func TestMiddleTargetDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, entra, google)
		d.fail = down(entra)
		r, err := d.reset("1")
		d.must(err)
		if r.Done() || !d.works(ad, "1", r.Password) || !d.works(google, "1", r.Password) || d.status() != "1+" {
			t.Fatalf("%+v", r)
		}
		d.fail = nil
		if list := d.retry(); len(list) != 1 || !list[0].Done() || !d.works(entra, "1", r.Password) {
			t.Errorf("%+v", list)
		}
	})
}

func TestInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		ctx, stop := context.WithCancel(t.Context())
		d.fail = func(target config.Target) (error, bool) {
			if target == google {
				stop() // while it waits for the next try
				return &core.RetryableError{Err: errors.New("no answer")}, false
			}
			return nil, false
		}
		d.with(func(in Input) {
			r, err := Reset(ctx, in, "1")
			d.must(err)
			if r.Password.IsZero() || r.Done() || !d.works(ad, "1", r.Password) {
				t.Errorf("%+v", r)
			}
		})
		if got := d.status(); got != "1+" {
			t.Errorf("out of step: %q", got)
		}
	})
}

// Every other test again, with the search.
func TestWithTheSearch(t *testing.T) {
	search = true
	defer func() { search = false }()
	for name, test := range map[string]func(*testing.T){
		"TestOnePasswordEverywhere":              TestOnePasswordEverywhere,
		"TestMustChange":                         TestMustChange,
		"TestRetryClearsTheWarning":              TestRetryClearsTheWarning,
		"TestNewerResetCancelsTheRetry":          TestNewerResetCancelsTheRetry,
		"TestRetryNeverOverwritesANewerPassword": TestRetryNeverOverwritesANewerPassword,
		"TestUnclearFirstWrite":                  TestUnclearFirstWrite,
		"TestKilledDuringAReset":                 TestKilledDuringAReset,
		"TestRefusals":                           TestRefusals,
		"TestNoAccountInOneTarget":               TestNoAccountInOneTarget,
		"TestRetryChecksAgain":                   TestRetryChecksAgain,
		"TestSavedPasswordExpires":               TestSavedPasswordExpires,
		"TestLostDataKey":                        TestLostDataKey,
		"TestMiddleTargetDown":                   TestMiddleTargetDown,
		"TestInterrupted":                        TestInterrupted,
	} {
		t.Run(name, test)
	}
}

// know saves which accounts the student had before, as a run does.
func (d *district) know(number string, ids map[config.Target]string) {
	d.t.Helper()
	d.with(func(in Input) {
		var seen []store.SeenAccount
		for target, id := range ids {
			seen = append(seen, store.SeenAccount{Enabled: true, KnownAccount: store.KnownAccount{
				Connector: in.Readers[target].Name(), Target: string(target), StudentNumber: number, TargetID: id,
			}})
		}
		d.must(in.DB.SaveSeen(d.t.Context(), seen, time.Now()))
	})
}

func TestSearch(t *testing.T) {
	search = true
	defer func() { search = false }()
	for _, c := range []struct {
		name    string
		change  func(*district)
		refused string          // part of the refusal, or empty
		listed  []config.Target // what had to be listed
	}{
		{"finds both", func(*district) {}, "", nil},
		{"knows the account before", func(d *district) { d.know("1", map[config.Target]string{google: "google-1"}) }, "", nil},
		{"misses a known account", func(d *district) {
			d.unseen = []string{"google-1"}
			d.know("1", map[config.Target]string{google: "google-1"})
		}, "", nil},
		{"misses an unknown account", func(d *district) { d.unseen = []string{"google-1"} }, "", []config.Target{google}},
		{"misses it, and the known one is gone", func(d *district) {
			d.unseen = []string{"google-1"}
			d.know("1", map[config.Target]string{google: "google-77"})
		}, "", []config.Target{google}},
		{"the known one is another student's now", func(d *district) { d.know("1", map[config.Target]string{google: "google-2"}) }, "", nil},
		{"misses a second account that is known", func(d *district) {
			d.edit(google, "google-2,2,", "google-2,1,")
			d.unseen = []string{"google-2"}
			d.know("1", map[config.Target]string{google: "google-2"})
		}, "duplicate_accounts", nil},
		{"misses both accounts", func(d *district) {
			d.edit(google, "google-2,2,", "google-2,1,")
			d.unseen = []string{"google-1", "google-2"}
		}, "duplicate_accounts", []config.Target{google}},
		{"misses an account that is turned off", func(d *district) {
			d.edit(google, "s1@example.org,true", "s1@example.org,false")
			d.unseen = []string{"google-1"}
			d.know("1", map[config.Target]string{google: "google-1"})
		}, "google is turned off", nil},
		{"the target is off", func(d *district) { d.off = []config.Target{google} }, "target enable google", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDistrict(t, ad, google)
			c.change(d)
			r, err := d.reset("1")
			if !slices.Equal(d.listed, c.listed) {
				t.Errorf("listed %v, want %v", d.listed, c.listed)
			}
			if c.refused != "" {
				if _, ok := errors.AsType[Refusal](err); !ok || !strings.Contains(err.Error(), c.refused) || len(d.sent) != 0 {
					t.Errorf("got %+v, %v", r, err)
				}
				return
			}
			d.must(err)
			if !r.Done() || len(r.Missing) != 0 || !d.works(ad, "1", r.Password) || !d.works(google, "1", r.Password) {
				t.Errorf("%+v", r)
			}
		})
	}

	// Nobody is looked for who can't have a password.
	d := newDistrict(t, ad, google)
	if _, err := d.reset("77"); err == nil || len(d.listed) != 0 {
		t.Errorf("an unknown student: %v, listed %v", err, d.listed)
	}
}

func TestRetryWithTheSearch(t *testing.T) {
	search = true
	defer func() { search = false }()
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, ad, google)
		d.fail = down(google)
		passwords := map[string]core.Secret{}
		for _, number := range []string{"1", "2", "3"} {
			r, err := d.reset(number)
			d.must(err)
			passwords[number] = r.Password
		}
		d.fail = nil
		// The reset saved which accounts they have.
		d.unseen = []string{"google-1", "ad-1", "google-2", "ad-2", "google-3", "ad-3"}
		if list := d.retry(); len(list) != 3 || !list[0].Done() || !list[1].Done() || !list[2].Done() {
			t.Fatalf("%+v", list)
		}
		if len(d.listed) != 0 {
			t.Errorf("listed %v", d.listed)
		}
		for number, password := range passwords {
			if !d.works(google, number, password) {
				t.Errorf("student %s has another password", number)
			}
		}

		// Two accounts are gone. One list is enough to see that.
		d.fail, d.unseen = down(google), nil
		for _, number := range []string{"1", "2", "3"} {
			_, err := d.reset(number)
			d.must(err)
		}
		d.fail, d.listed = nil, nil
		d.edit(google, "google-1,1,", "google-1,,")
		d.edit(google, "google-2,2,", "google-2,,")
		if list := d.retry(); len(list) != 3 || !list[0].NewReset || !list[1].NewReset || !list[2].Done() {
			t.Errorf("%+v", list)
		}
		if !slices.Equal(d.listed, []config.Target{google}) {
			t.Errorf("listed %v, want one list of google", d.listed)
		}
	})
}
