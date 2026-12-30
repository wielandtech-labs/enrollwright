// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// roll runs a rollover command, and checks what it prints.
func (s *school) roll(wantCode int, args []string, texts ...string) {
	s.t.Helper()
	s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return rolloverCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
	for _, text := range texts {
		if !strings.Contains(s.stdout+s.stderr, text) {
			s.t.Errorf("rollover %s: no %q in\n%s%s", args[0], text, s.stdout, s.stderr)
		}
	}
}

// lastPlan returns the ID of the newest plan.
func (s *school) lastPlan() string {
	s.t.Helper()
	view, err := store.OpenReadOnly(s.t.Context(), s.db)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	rows, err := view.Plans(s.t.Context())
	if err != nil || len(rows) == 0 {
		s.t.Fatalf("%d plans, %v", len(rows), err)
	}
	return fmt.Sprint(rows[0].ID)
}

// settle imports the same students on two days, so that the SIS counts as moved.
func (s *school) settle(month time.Month, day int) {
	s.t.Helper()
	for i := range 2 {
		sleepUntil(2027, month, day+i)
		s.export()
		s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
			return importCommand(ctx, args[:len(args)-2], stdout, stderr) // without --secrets
		}, 0)
	}
}

// rollOver makes a rollover plan, approves it and applies it.
func (s *school) rollOver(args ...string) string {
	s.t.Helper()
	s.roll(11, append([]string{"preview"}, args...))
	id := s.lastPlan()
	s.roll(0, []string{"approve", id, "--reason", "July"})
	s.roll(0, []string{"apply", id})
	return id
}

func TestRolloverFromPreviewToSheet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.change("groups:\n", "password: {initial: 'Pw-{{ .StudentNumber }}-{{ .School }}'}\nrollover: {reset_passwords: true}\ngroups:\n")
		s.setLifecycle("")
		s.rows["000010"] = "0,Ana,,Cruz,12,300,,"
		for i := 20; i < 34; i++ {
			s.rows[fmt.Sprintf("%06d", i)] = active
		}
		s.start()
		s.moveUp()
		s.rows["000002"] = active                            // retained
		s.rows["000003"] = "0,Mei,,Li,11,400,,"              // skipped a grade
		s.rows["000010"] = "3,Ana,,Cruz,12,300,2027-06-11,G" // graduated
		s.rows["000004"] = "2,Mei,,Li,10,400,2027-06-09,T1"  // left
		sleepUntil(2027, time.July, 6)
		s.export()
		s.roll(2, []string{"preview"}, "has not clearly moved", "20 of 23 students", "add --school-year 2028")
		s.roll(2, []string{"preview", "--school-year", "2029"}, "leads to the school year that ends in 2028")

		sleepUntil(2027, time.July, 7)
		s.export()
		before := readFile(t, s.directory)
		s.roll(11, []string{"preview"}, "this plan gives nobody a new password")
		s.roll(11, []string{"preview", "--reset-passwords", "10,11", "--details"},
			"easy to guess", "GRADE", "rollover_retained", "rollover_skipped_grade", "rollover_graduate", "New passwords for grades 10,11.",
			"000002", "was in grade 9 before the summer and is in grade 9 now", "need a person's approval", "rollover approve")
		if strings.Contains(s.stdout, "Cruz") {
			t.Errorf("a name without --show-names: %s", s.stdout)
		}
		id := s.lastPlan()
		s.roll(11, []string{"apply", id}, "rollover approve "+id)
		s.plan(1, "approve", id, "--reason", "x")
		if !strings.Contains(s.stderr, "rollover approve "+id) {
			t.Errorf("plan approve: %s", s.stderr)
		}
		s.applyPlan(1, id)
		if !strings.Contains(s.stderr, "rollover apply "+id) {
			t.Errorf("apply: %s", s.stderr)
		}
		s.roll(2, []string{"finish", "--reason", "x"}, "Only one that has started")
		s.roll(1, []string{"approve", "1", "--reason", "x"}, "plan 1 is not for a rollover")
		s.roll(0, []string{"approve", id, "--reason", "July"}, "Approved plan "+id, "rollover apply "+id)
		s.rollover(11, "Rollover of 2027: approved", "rollover apply "+id)

		// Nothing else may import or plan until it is done.
		s.export()
		s.plan(1, "create")
		if !strings.Contains(s.stderr, "a rollover is waiting to be applied: plan "+id) {
			t.Errorf("plan create: %s", s.stderr)
		}
		s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
			return importCommand(ctx, args[:len(args)-2], stdout, stderr)
		}, 1)
		s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
			return previewCommand(ctx, args[:len(args)-2], stdout, stderr)
		}, 1)
		s.account(1, "grad-year", pupil, "--set", "2031", "--reason", "x")
		if readFile(t, s.directory) != before {
			t.Error("the directory changed before the rollover was applied")
		}

		s.roll(0, []string{"apply", id}, "The rollover of 2027 is finished.", `passwords export --school "400" --out "passwords-400.html"`)
		if strings.Contains(s.stdout, `--school "300"`) {
			t.Errorf("a school without new passwords: %s", s.stdout)
		}
		if row := s.row(pupil); !strings.Contains(row, "/Students/400/Grade 10") {
			t.Errorf("a student who moved up: %s", row)
		}
		if row := s.row("000002"); !strings.Contains(row, "/Students/300/Grade 9") {
			t.Errorf("a retained student: %s", row)
		}
		sheet := filepath.Join(s.folder, "400.html")
		s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
			return passwordsCommand(ctx, args, stdout, stderr)
		}, 0, "export", "--school", "400", "--out", sheet)
		if page := readFile(t, sheet); !strings.Contains(page, "Pw-"+pupil+"-400") {
			t.Error("the sheet doesn't have the new password")
		}

		// Doing it again does nothing.
		log := func() string {
			var out bytes.Buffer
			if code := auditCommand(t.Context(), []string{"search", "--db", s.db}, &out, &out); code != 0 {
				t.Errorf("audit search: %d", code)
			}
			return out.String()
		}
		after, logged := readFile(t, s.directory), log()
		s.roll(0, []string{"apply", id}, "made 0 changes", "The rollover of 2027 is finished.")
		s.roll(2, []string{"preview"}, "the rollover of 2027 is finished")
		if readFile(t, s.directory) != after || log() != logged {
			t.Error("the second time changed something")
		}
		s.rollover(0, "Rollover of 2027: complete")
		s.plans += 2 // the rollover's
		s.run(pupil)
		sleepUntil(2027, time.September, 3)
		s.run(pupil)
	})
}

// Placed by class, nobody moves in the summer, and a retained student stays with
// the old class until a person says otherwise.
func TestRolloverCohortMovesNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.schoolYear = ""
		s.change("mode: grade", "mode: cohort")
		s.change("/Students/{{ .School }}/Grade {{ .Grade }}", "/Students/Class of {{ .GradYear }}")
		s.setLifecycle("")
		s.start()
		s.moveUp()
		s.rows["000002"] = active
		s.settle(time.July, 6)
		s.roll(11, []string{"preview", "--details"}, "rollover_retained", "000002", "The graduation year stays 2030", "account grad-year")
		if strings.Contains(s.stdout, " move ") {
			t.Errorf("a cohort district has moves:\n%s", s.stdout)
		}
		id := s.lastPlan()
		s.roll(0, []string{"approve", id, "--reason", "July"})
		s.roll(0, []string{"apply", id})
		for _, day := range []time.Time{time.Date(2027, 9, 3, 0, 0, 0, 0, time.UTC), time.Date(2028, 3, 3, 0, 0, 0, 0, time.UTC)} {
			sleepUntil(day.Year(), day.Month(), day.Day())
			s.export()
			for _, step := range s.run("000002").Checked.Steps() {
				t.Errorf("%s: %s of %s", day.Format(time.DateOnly), step.Change.Kind, step.Change.StudentNumber)
			}
		}
		for _, number := range []string{pupil, "000002"} {
			if row := s.row(number); !strings.Contains(row, "/Students/Class of 2030") {
				t.Errorf("student %s: %s", number, row)
			}
		}

		s.account(2, "grad-year", "000002", "--reason", "x")
		s.account(2, "grad-year", "000002", "--set", "31", "--reason", "x")
		s.account(2, "grad-year", "000002", "--set", "2031")
		s.account(1, "grad-year", "000777", "--set", "2031", "--reason", "x")
		s.account(0, "grad-year", "000002", "--set", "2031", "--reason", "retained")
		s.plan(10, "create")
		s.applyPlan(0, s.lastPlan())
		if row := s.row("000002"); !strings.Contains(row, "/Students/Class of 2031") {
			t.Errorf("after account grad-year: %s", row)
		}
		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", s.db}, &out, &out); code != 0 || !strings.Contains(out.String(), "Graduation year 2031: retained") {
			t.Errorf("audit search: %d\n%s", code, out.String())
		}
		// A corrected grade in the same school year corrects the year.
		s.rows["000003"] = "0,Mei,,Li,11,400,,"
		s.export()
		s.plan(10, "create")
		s.applyPlan(0, s.lastPlan())
		if row := s.row("000003"); !strings.Contains(row, "/Students/Class of 2029") {
			t.Errorf("after a corrected grade: %s", row)
		}
	})
}

// The database's lock keeps a nightly run and the rollover apart.
func TestRolloverAndNightlyRunTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.moveUp()
		s.settle(time.July, 6)
		s.rows["000099"] = active
		s.export()
		s.plan(10, "create")
		nightly := s.lastPlan()
		s.roll(11, []string{"preview"})
		id := s.lastPlan()
		s.applyPlan(1, nightly) // the rollover's plan is newer
		s.roll(0, []string{"approve", id, "--reason", "July"})
		before := readFile(t, s.directory)

		db, err := store.OpenExisting(t.Context(), s.db) // a run that is still going
		if err != nil {
			t.Fatal(err)
		}
		s.roll(1, []string{"apply", id})
		s.plan(1, "create")
		s.applyPlan(1, nightly)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if readFile(t, s.directory) != before {
			t.Error("a run changed the directory while another had the lock")
		}

		// If nobody applies the plan, the nightly runs go on after it expires.
		s.rows["000098"] = active
		sleepUntil(2027, time.July, 9)
		s.export()
		s.plan(10, "create")
		s.applyPlan(0, s.lastPlan())
		if row := s.row(pupil); !strings.Contains(row, "/Students/300/Grade 9") {
			t.Errorf("a nightly run moved a student: %s", row)
		}
		s.roll(1, []string{"apply", id})
		s.rollOver()
		if row := s.row(pupil); !strings.Contains(row, "/Students/400/Grade 10") {
			t.Errorf("after the rollover: %s", row)
		}
	})
}

// A rejected plan ends the waiting for it.
func TestRolloverRejected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.moveUp()
		s.settle(time.July, 6)
		s.roll(11, []string{"preview"})
		s.run(pupil) // one that nobody approved holds up nothing
		s.roll(11, []string{"preview"})
		id := s.lastPlan()
		s.roll(0, []string{"approve", id, "--reason", "July"})
		s.plan(0, "reject", id)
		s.export()
		s.run(pupil)
		s.rollover(11, "Rollover of 2027: ready")
	})
}

// A person ends a rollover that can't be done in full. Later runs do the rest, but
// set no password.
func TestRolloverFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.moveUp()
		s.settle(time.July, 6)
		s.roll(11, []string{"preview", "--reset-passwords", "all"})
		id := s.lastPlan()
		s.roll(0, []string{"approve", id, "--reason", "July"})
		// A person moved one account after the plan was made.
		text := readFile(t, s.directory)
		row := s.row(pupil)
		write(t, s.directory, strings.Replace(text, row, strings.Replace(row, "/Students/300/Grade 9", "/Students/Elsewhere", 1), 1))
		s.roll(12, []string{"apply", id}, "Not changed:", "rollover preview", "passwords export")
		s.rollover(11, "Rollover of 2027: applying")
		s.plan(1, "create")
		s.roll(0, []string{"finish", "--reason", "one account is fixed by hand"}, "The rollover of 2027 is finished.")
		s.rollover(0, "Rollover of 2027: complete")
		s.roll(1, []string{"apply", id})
		s.roll(2, []string{"finish", "--reason", "x"})
		s.plans++ // the rollover's
		s.run(pupil, core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup)
		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", s.db}, &out, &out); code != 0 || strings.Count(out.String(), "finish_rollover") != 2 {
			t.Errorf("audit search: %d\n%s", code, out.String())
		}
	})
}

// Without anything to change, the rollover still has to be approved, because that
// ends the waiting. It works after the window was missed, and without an import
// from before the summer.
func TestRolloverWithNothingToDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		sleepUntil(2027, time.July, 6)
		s.export()
		s.plan(10, "create", "--create-db")
		s.target(0, "enable", "google")
		s.applyPlan(0, "1")
		s.plans++
		s.rollover(0, "Rollover of 2027: waiting_for_sis")
		s.roll(2, []string{"preview"}, "no grades from before the summer")
		sleepUntil(2027, time.September, 2)
		s.export()
		s.rollover(11, "Rollover of 2027: missed")
		id := func() string {
			s.roll(11, []string{"preview", "--school-year", "2028"}, "There is no import from before the summer", "0 changes")
			return s.lastPlan()
		}()
		s.roll(0, []string{"approve", id, "--reason", "nothing to do"})
		s.roll(0, []string{"apply", id}, "The rollover of 2027 is finished.")
		s.rollover(0, "Rollover of 2027: complete")
		s.rows[pupil] = "0,Mei,,Li,10,400,,"
		s.export()
		s.plan(10, "create") // changes of grade go on again
	})
}

func TestRolloverBeforeTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.roll(2, []string{"preview"}, "nothing waits for the rollover")
		s.moveUp()
		s.settle(time.June, 20)
		s.roll(2, []string{"preview"}, "the window for the rollover of 2027 opens on July 1")
		sleepUntil(2027, time.July, 1)
		s.rollOver()
	})
}
