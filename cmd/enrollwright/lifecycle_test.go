// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// school is a district whose exports are made row by row. Each run makes a plan
// and applies it.
type school struct {
	*district
	base    string            // the settings without these two sections
	rows    map[string]string // by student number, without the number
	exports int
	plans   int
}

func newSchool(t *testing.T, lifecycle string) *school {
	t.Helper()
	s := &school{district: newDistrict(t, "empty.csv"), rows: map[string]string{}}
	// Usernames without a graduation year, so that no run needs to be told the
	// school year.
	text := strings.ReplaceAll(readFile(t, s.settings), "\r\n", "\n") // git may check it out with these
	for line := range strings.Lines(text) {
		if !strings.Contains(line, ".GradYear") && !strings.HasPrefix(line, "lifecycle:") && !strings.Contains(line, "holding_ou:") {
			s.base += line
		}
		if strings.HasPrefix(line, "  templates:") {
			s.base += "    - 's{{ .StudentNumber }}'\n"
		}
	}
	s.setLifecycle(lifecycle)
	for i := 1; i <= 10; i++ {
		s.rows[fmt.Sprintf("%06d", i)] = active
	}
	return s
}

// setLifecycle writes the settings. Disabled accounts go to a holding OU.
func (s *school) setLifecycle(lifecycle string) {
	s.t.Helper()
	lifecycle = strings.TrimSuffix("holding_ou: /Students/Disabled, "+lifecycle, ", ")
	write(s.t, s.settings, s.base+"lifecycle: {"+lifecycle+"}\nlimits: {max_import_drop_percent: 25}\n")
}

// export writes a file that is never the same as the one before.
func (s *school) export() {
	s.t.Helper()
	s.exports++
	text := "Student_Number,Enroll_Status,First_Name,Middle_Name,Last_Name,Grade_Level,SchoolID,ExitDate,ExitCode\n"
	for _, number := range slices.Sorted(maps.Keys(s.rows)) {
		text += number + "," + s.rows[number] + "\n"
	}
	// The preset wants to see at least one inactive student.
	text += "999998,2,Riley,,Stone,7,200,2027-02-12,T1\n"
	text += fmt.Sprintf("999999,0,Omar,Export %d,Haddad,5,100,,\n", s.exports)
	write(s.t, s.district.export, text)
}

// run makes a plan from the newest export, or from the last import, and applies
// it. It checks the kinds of change for one student.
func (s *school) run(number string, want ...core.ChangeKind) *preview.Preview {
	s.t.Helper()
	p := s.latest()
	var got []core.ChangeKind
	for _, step := range p.Checked.Steps() {
		if step.Change.StudentNumber == number {
			got = append(got, step.Change.Kind)
		}
	}
	if !slices.Equal(got, want) {
		s.t.Errorf("%s: changes %q, want %q", time.Now().Format(time.DateOnly), got, want)
	}
	if len(p.Checked.Steps()) == 0 {
		s.plan(0, "create")
		return p
	}
	s.plan(10, "create")
	if s.plans++; s.plans == 1 {
		s.target(0, "enable", "google")
	}
	s.applyPlan(0, fmt.Sprint(s.plans))
	return p
}

func (s *school) hold(wantCode int, args ...string) {
	s.t.Helper()
	s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return holdCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
}

// start imports everyone on March 1 and gives them accounts.
func (s *school) start() {
	s.t.Helper()
	sleepUntil(2027, time.March, 1)
	s.export()
	s.plan(10, "create", "--create-db")
	s.plans++
	s.target(0, "enable", "google")
	s.applyPlan(0, "1")
}

func (s *school) enabled(number string) bool {
	s.t.Helper()
	for line := range strings.Lines(readFile(s.t, s.directory)) {
		if cells := strings.Split(line, ","); len(cells) > 4 && cells[1] == number {
			return cells[4] == "true"
		}
	}
	s.t.Fatalf("student %s has no account", number)
	return false
}

func (s *school) pending() map[string]string {
	s.t.Helper()
	view, err := store.OpenReadOnly(s.t.Context(), s.db)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	list, err := view.PendingDisables(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	due := map[string]string{}
	for _, p := range list {
		due[p.StudentNumber] = p.Due.Format(time.DateOnly)
	}
	return due
}

func (s *school) wantPending(want map[string]string) {
	s.t.Helper()
	if got := s.pending(); !maps.Equal(got, want) {
		s.t.Errorf("%s: pending %v, want %v", time.Now().Format(time.DateOnly), got, want)
	}
}

// What happens to an account when a student leaves, and when they return.
var (
	leaves  = []core.ChangeKind{core.ChangeDisable, core.ChangeRemoveGroup, core.ChangeMove}
	returns = []core.ChangeKind{core.ChangeMove, core.ChangeAddGroup, core.ChangeSetPassword, core.ChangeEnable}
)

const (
	pupil  = "000001"
	active = "0,Mei,,Li,9,300,,"
)

// One test for each row of the table under "Account lifecycle" in docs/SPEC.md.
func TestLifecycleTable(t *testing.T) {
	for name, run := range map[string]func(*testing.T){
		"Student first appears as active": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows["000099"] = active
			s.export()
			s.run("000099", core.ChangeCreate, core.ChangeAddGroup)
			if !s.enabled("000099") {
				t.Error("the new account is off")
			}
		},
		"Student is pre-enrolled": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows["000099"] = "-1,Theo,,Marsh,9,300,,"
			s.export()
			s.run("000099") // off by default
			s.setLifecycle("create_pre_enrolled: true")
			s.run("000099", core.ChangeCreate, core.ChangeAddGroup)
			if s.enabled("000099") {
				t.Error("the account of a pre-enrolled student is on")
			}
			s.run("000099")
			sleepUntil(2027, time.March, 9)
			s.rows["000099"] = "0,Theo,,Marsh,9,200,,"
			s.export()
			s.run("000099", core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup, core.ChangeSetPassword, core.ChangeEnable)
			if !s.enabled("000099") {
				t.Error("the account is still off after the student started")
			}
			s.run("000099")
		},
		"Name, school or grade changes": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows[pupil] = "0,May,,Li,10,200,,"
			s.export()
			s.run(pupil, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup)
		},
		"Student becomes inactive": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows[pupil] = "2,Mei,,Li,9,300,2027-03-01,T1"
			s.export()
			s.run(pupil, leaves...)
			s.run(pupil)
		},
		"Student graduates": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows[pupil] = "3,Mei,,Li,12,300,2027-06-04,G"
			sleepUntil(2027, time.June, 5)
			s.export()
			s.run(pupil)
			s.wantPending(map[string]string{pupil: "2027-08-03"})
			sleepUntil(2027, time.August, 2)
			s.run(pupil)
			sleepUntil(2027, time.August, 3)
			s.run(pupil, leaves...)
			s.wantPending(nil)
		},
		"Student vanishes from the export": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			delete(s.rows, pupil)
			for i := 2; i <= 3; i++ {
				sleepUntil(2027, time.March, i)
				s.export()
				p := s.run(pupil)
				if len(p.Missing) != 1 || p.Missing[0].Imports != i-1 {
					t.Errorf("March %d: missing %+v", i, p.Missing)
				}
			}
			sleepUntil(2027, time.March, 4)
			s.export()
			s.run(pupil, leaves...)
		},
		"Student returns": func(t *testing.T) {
			s := newSchool(t, "")
			s.start()
			s.rows[pupil] = "2,Mei,,Li,9,300,2027-03-01,T1"
			s.export()
			s.run(pupil, leaves...)
			sleepUntil(2027, time.March, 9)
			s.rows[pupil] = active
			s.export()
			s.run(pupil, returns...)
			if !s.enabled(pupil) {
				t.Error("the account is still off")
			}
			s.run(pupil)
		},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, run) })
	}
}

func TestSameFileCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		row := s.rows[pupil]
		delete(s.rows, pupil)
		s.export()
		file := readFile(t, s.district.export)
		missed := func(want int) {
			t.Helper()
			if p := s.run(pupil); len(p.Missing) != 1 || p.Missing[0].Imports != want {
				t.Errorf("%s: missing %+v, want %d imports", time.Now().Format(time.DateOnly), p.Missing, want)
			}
		}
		for i := 2; i <= 4; i++ {
			sleepUntil(2027, time.March, i)
			write(t, s.district.export, file)
			missed(1)
		}
		// Another file in between does not make the first one count again.
		sleepUntil(2027, time.March, 5)
		s.export()
		missed(2)
		sleepUntil(2027, time.March, 6)
		write(t, s.district.export, file)
		missed(2)
		// Once the student is back, the count starts over.
		sleepUntil(2027, time.March, 7)
		s.rows[pupil] = row
		s.export()
		if p := s.run(pupil); len(p.Missing) != 0 {
			t.Errorf("missing %+v", p.Missing)
		}
		sleepUntil(2027, time.March, 8)
		delete(s.rows, pupil)
		s.export()
		missed(1)
	})
}

func TestPendingDisable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "inactive_disable_after: 10d")
		s.start()
		s.rows[pupil], s.rows["000002"] = "2,Mei,,Li,9,300,2027-03-02,T1", "2,Mei,,Li,9,300,,T1"
		sleepUntil(2027, time.March, 3)
		s.export()
		s.run(pupil)
		s.wantPending(map[string]string{pupil: "2027-03-12", "000002": "2027-03-13"})

		// Another delay counts from the next run, without a new export.
		s.setLifecycle("inactive_disable_after: 20d")
		s.run(pupil)
		s.wantPending(map[string]string{pupil: "2027-03-22", "000002": "2027-03-23"})

		// Active again.
		sleepUntil(2027, time.March, 5)
		s.rows[pupil] = active
		s.export()
		s.run(pupil)
		s.wantPending(map[string]string{"000002": "2027-03-23"})

		// Nothing runs for two weeks around the due date.
		sleepUntil(2027, time.March, 30)
		if !s.enabled("000002") {
			t.Fatal("the account is off already")
		}
		s.run("000002", leaves...)
		if s.enabled("000002") || !s.enabled(pupil) {
			t.Error("the wrong account was turned off")
		}
		s.wantPending(nil)
	})
}

func TestHoldCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.hold(0, "list")
		s.rows[pupil] = "2,Mei,,Li,9,300,2027-03-01,T1"
		s.export()
		s.plan(10, "create")

		for _, args := range [][]string{
			{"add", pupil, "--until", "2027-03-04"},
			{"add", pupil, "--reason", "summer"},
			{"add", "--until", "2027-03-04", "--reason", "summer"},
			{"add", pupil, "--until", "03/04/2027", "--reason", "summer"},
			{"add", pupil, "--until", "2027-02-28", "--reason", "summer"},
			{"add", pupil, "--until", "2028-03-02", "--reason", "summer"},
			{"remove", pupil}, {"list", pupil}, {"end", pupil}, {},
		} {
			s.hold(2, args...)
		}
		s.hold(1, "add", "1", "--until", "2027-03-04", "--reason", "summer") // the zeros are missing
		if !strings.Contains(s.stderr, "ever imported") {
			t.Errorf("unknown student: %s", s.stderr)
		}
		s.hold(1, "remove", pupil, "--reason", "done")

		s.hold(0, "add", pupil, "--until", "2027-03-04", "--reason", "credit recovery")
		s.hold(1, "add", pupil, "--until", "2027-03-05", "--reason", "more")
		s.hold(0, "list")
		s.wantOutput(pupil, "2027-03-04", "credit recovery")

		// The plan is older than the hold.
		s.applyPlan(12, "2")
		s.wantOutput("on hold through 2027-03-04")
		s.plans++
		s.run(pupil)
		s.wantPending(map[string]string{pupil: "2027-03-05"})
		sleepUntil(2027, time.March, 4)
		s.run(pupil)
		s.hold(0, "remove", pupil, "--reason", "finished early")
		s.run(pupil, leaves...)
		s.hold(0, "add", pupil, "--until", "2027-03-20", "--reason", "too late")
		s.wantOutput("doesn't turn it on again")
		if s.enabled(pupil) {
			t.Error("a hold turned the account on")
		}

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", s.db, "--student-number", pupil}, &out, &out); code != 0 {
			t.Errorf("audit search: %d", code)
		}
		s.stdout = out.String()
		s.wantOutput("add_hold", "remove_hold", "credit recovery", "finished early")
	})
}
