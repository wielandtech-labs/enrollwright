// SPDX-License-Identifier: AGPL-3.0-or-later

package helpdesk

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

var start = time.Date(2027, 9, 1, 8, 0, 0, 0, time.UTC)

// fixture has made-up students and no targets, so package reset refuses every reset.
type fixture struct {
	t   *testing.T
	in  reset.Input
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, now: start}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	f.must(err)
	t.Cleanup(func() { f.must(db.Close()) })
	keys, err := secrets.Open(filepath.Join(t.TempDir(), "secrets"))
	f.must(err)
	now := func() time.Time { return f.now }
	log, err := audit.Open(t.Context(), db, keys, now)
	f.must(err)
	f.in = reset.Input{Settings: &config.Settings{}, DB: db, Keys: keys, Log: log, Person: "the server's account", Now: now}
	f.save("100")
	f.must(db.ReserveUsernames(t.Context(), []store.Reservation{
		{Username: "Mli27", StudentNumber: "0001", First: "Mei", Last: "Li", ReservedAt: start},
		{Username: "jobrien", StudentNumber: "0002", First: "José", Last: "O'Brien", ReservedAt: start},
	}))
	return f
}

// save imports the students. The first one is in the given school.
func (f *fixture) save(school string) {
	f.t.Helper()
	grade, err := core.ParseGrade("9")
	f.must(err)
	student := func(number, first, middle, last, preferred, school string) core.Student {
		return core.Student{StudentNumber: number, Status: core.StatusActive, First: first, Middle: middle, Last: last, Preferred: preferred, School: school, Grade: grade}
	}
	_, err = f.in.DB.SaveImport(f.t.Context(), store.Import{Source: "a.csv", FileHash: school, ImportedAt: f.now}, []core.Student{
		student("0001", "Mei", "", "Li", "", school), student("0002", "José", "Luis", "O'Brien", "Pepe", "200"),
		student("0003", "Ada", "", "Smith-Jones", "", "100"), student("0004", "Mei", "", "Abara", "", "100"),
	})
	f.must(err)
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) reset(who Person, limit int, number string) error {
	f.t.Helper()
	r, err := Reset(f.t.Context(), f.in, who, limit, number)
	if r != nil || err == nil {
		f.t.Fatalf("result %+v, %v", r, err)
	}
	return err
}

// events returns the kind, student, person and result of every event.
func (f *fixture) events() (list []string) {
	f.t.Helper()
	f.must(f.in.DB.EachAuditEvent(f.t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
		list = append(list, strings.Join([]string{e.Kind, e.StudentNumber, e.Person, e.Result}, " "))
		return nil
	}))
	return list
}

func TestSearch(t *testing.T) {
	f := newFixture(t)
	all, one, none := Scope{All: true}, Scope{Schools: []string{"100"}}, Scope{}
	for _, tt := range []struct {
		scope Scope
		text  string
		want  string
	}{
		{all, "0001", "0001"},
		{all, " 0001 ", "0001"},
		{all, "1", ""}, // the zeros count
		{all, "mLI27", "0001"},
		{all, "mli2", ""}, // only a whole username
		{all, "mei", "0004 0001"},
		{all, "li mei", "0001"},
		{all, "Li, Mei", "0001"},
		{all, "mei x", ""},
		{all, "jose", "0002"},
		{all, "JOSE\u0301 obr", "0002"},
		{all, "obrien", "0002"},
		{all, "o'brien", "0002"},
		{all, "pepe", "0002"},
		{all, "luis", "0002"},
		{all, "jones", "0003"},
		{all, "mith", ""},
		{all, "", ""},
		{all, "%", ""},
		{all, "' OR 1=1", ""},
		{one, "0002", ""},
		{one, "jobrien", ""},
		{one, "jose", ""},
		{one, "mei", "0004 0001"},
		{none, "0001", ""},
		{Scope{Schools: []string{"10"}}, "mei", ""},
	} {
		found, more, err := Search(t.Context(), &f.in.DB.View, tt.scope, tt.text)
		f.must(err)
		var numbers []string
		for _, s := range found {
			numbers = append(numbers, s.StudentNumber)
		}
		if got := strings.Join(numbers, " "); got != tt.want || more {
			t.Errorf("%q in %+v: %q, want %q", tt.text, tt.scope, got, tt.want)
		}
	}

	grade, err := core.ParseGrade("9")
	f.must(err)
	var many []core.Student
	for i := range maxFound + 1 {
		many = append(many, core.Student{StudentNumber: fmt.Sprint("9", i), Status: core.StatusActive, First: "Zed", Last: "Quill", School: "300", Grade: grade})
	}
	_, err = f.in.DB.SaveImport(t.Context(), store.Import{Source: "b.csv", FileHash: "b", ImportedAt: start}, many)
	f.must(err)
	if found, more, err := Search(t.Context(), &f.in.DB.View, all, "zed"); err != nil || len(found) != maxFound || !more {
		t.Errorf("%d found, more %v, %v", len(found), more, err)
	}
}

func TestOnlyInScope(t *testing.T) {
	f := newFixture(t)
	who := Person{"desk@example.org", "Google 1", Scope{Schools: []string{"100"}}}
	for number, want := range map[string]error{"0001": nil, "0002": ErrOtherSchool, "9999": ErrNotFound} {
		if s, err := Find(t.Context(), &f.in.DB.View, who.Scope, number); !errors.Is(err, want) || (err == nil) != (s.StudentNumber == number) {
			t.Errorf("find %q: %+v, %v", number, s, err)
		}
	}
	if err := f.reset(who, 30, "0002"); !errors.Is(err, ErrOtherSchool) {
		t.Error(err)
	}
	if err := f.reset(who, 30, "9999"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	// The student moved after the person found them.
	f.now = f.now.Add(time.Minute)
	f.save("200")
	if err := f.reset(who, 30, "0001"); !errors.Is(err, ErrOtherSchool) {
		t.Error(err)
	}
	want := []string{"password_reset 0002 desk@example.org refused", "password_reset 0001 desk@example.org refused"}
	if got := f.events(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

func TestLimit(t *testing.T) {
	f := newFixture(t)
	who := Person{"desk@example.org", "Google 1", Scope{Schools: []string{"100"}}}
	other := Person{"other@example.org", "Google 2", Scope{All: true}}
	refused := func(who Person) {
		t.Helper()
		if _, ok := errors.AsType[reset.Refusal](f.reset(who, 2, "0001")); !ok {
			t.Error("the reset did not get to package reset")
		}
	}
	limits := func(want int) {
		t.Helper()
		list, err := LimitsReached(t.Context(), &f.in.DB.View, start)
		f.must(err)
		if len(list) != want || want > 0 && list[0].Person != who.Name {
			t.Errorf("limits %+v, want %d", list, want)
		}
	}
	refused(who)
	limits(0)
	f.now = f.now.Add(10 * time.Minute)
	refused(who)
	limits(1) // reaching it is enough
	for range 3 {
		if err := f.reset(who, 2, "0001"); err != ErrLimit { //nolint:errorlint // nothing may be joined to it
			t.Error(err)
		}
	}
	limits(1)
	refused(other)
	want := []string{
		"password_reset 0001 desk@example.org started", "password_reset 0001 desk@example.org refused",
		"password_reset 0001 desk@example.org started", "password_reset_limit  desk@example.org refused", "password_reset 0001 desk@example.org refused",
		"password_reset 0001 other@example.org started", "password_reset 0001 other@example.org refused",
	}
	if got := f.events(); !slices.Equal(got, want) {
		t.Errorf("events %q\nwant %q", got, want)
	}
	f.now = start.Add(time.Hour + time.Second) // the first one no longer counts
	refused(who)
	limits(1) // an admin was told less than an hour ago
	if err := f.reset(who, 2, "0001"); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	f.now = f.now.Add(2 * time.Hour)
	refused(who)
	refused(who)
	limits(2)
	// A lower limit applies at once, and the admins hear of it.
	refused(other)
	if err := f.reset(other, 1, "0001"); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	limits(3)
}
