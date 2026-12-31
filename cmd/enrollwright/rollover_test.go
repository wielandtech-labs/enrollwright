// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// finishRollover does what a later version does once a rollover is applied.
func (d *district) finishRollover(year int) {
	d.t.Helper()
	db, err := sql.Open("sqlite", d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := db.ExecContext(d.t.Context(), `
		INSERT INTO rollovers (year, state) VALUES (?, 'complete')
		ON CONFLICT (year) DO UPDATE SET state = excluded.state`, year); err != nil {
		d.t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		d.t.Fatal(err)
	}
}

func (d *district) rollover(wantCode int, texts ...string) {
	d.t.Helper()
	d.stdout = ""
	var stdout, stderr bytes.Buffer
	if code := rolloverCommand(d.t.Context(), []string{"status", "--config", d.settings, "--db", d.db}, &stdout, &stderr); code != wantCode {
		d.t.Fatalf("rollover status: exit code %d, want %d\n%s%s", code, wantCode, &stdout, &stderr)
	}
	d.stdout = stdout.String()
	d.wantOutput(texts...)
}

// change edits the settings. SetLifecycle writes them.
func (s *school) change(old, new string) {
	s.t.Helper()
	if strings.Count(s.base, old) != 1 {
		s.t.Fatalf("the settings don't have %q once", old)
	}
	s.base = strings.Replace(s.base, old, new, 1)
}

// moveUp puts everyone in the next grade and school.
func (s *school) moveUp() {
	for number, row := range s.rows {
		s.rows[number] = strings.Replace(row, ",9,300,", ",10,400,", 1)
	}
}

// look makes a preview. Unlike preview, it works once the directory was changed.
func (s *school) look() {
	s.t.Helper()
	s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return previewCommand(ctx, args[:len(args)-2], stdout, stderr) // without --secrets
	}, 0)
}

func (s *school) row(number string) string {
	s.t.Helper()
	for line := range strings.Lines(readFile(s.t, s.directory)) {
		if cells := strings.Split(line, ","); len(cells) > 1 && cells[1] == number {
			return line
		}
	}
	s.t.Fatalf("student %s has no account", number)
	return ""
}

func TestRolloverHoldsGradeChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.change("groups:\n", `fields: {department: 'Grade {{ .Grade }}', title: '{{ .Last }}'}
groups:
  - name: 'family-{{ .Last }}'
`)
		s.setLifecycle("")
		s.start()
		s.rollover(0, "Rollover of 2026: closed", "There is nothing to do.")

		// The SIS moves before the window opens. Most changes still wait, but
		// these go on: a name, with the group and field that come from it, a new
		// student and one who left.
		sleepUntil(2027, time.June, 10)
		s.moveUp()
		s.rows[pupil] = "0,May,,Lee,10,400,,"
		s.rows["000002"] = "2,Mei,,Li,10,400,2027-06-09,T1"
		s.rows["000099"] = active
		s.export()
		p := s.run(pupil, core.ChangeUpdate, core.ChangeAddGroup, core.ChangeRemoveGroup)
		held := map[core.ChangeKind]int{}
		for _, step := range p.Held {
			held[step.Change.Kind]++
		}
		// Eight students moved up and stayed; the ninth is pupil.
		if held[core.ChangeMove] != 9 || held[core.ChangeAddGroup] != 9 || held[core.ChangeRemoveGroup] != 9 || held[core.ChangeUpdate] != 9 || len(held) != 4 {
			t.Errorf("held: %v", held)
		}
		if row := s.row(pupil); !strings.Contains(row, "/Students/300/Grade 9") || !strings.Contains(row, "students-300") ||
			!strings.Contains(row, "family-Lee") || strings.Contains(row, "family-Li") || !strings.Contains(row, "Grade 9,") {
			t.Errorf("the account of a student who moved up: %s", row)
		}
		if s.enabled("000002") || !s.enabled("000099") {
			t.Error("a disable or a create waited")
		}
		s.run(pupil)
		s.rollover(0, "Rollover of 2027: closed", "not open yet", "So far: 1.")
		s.look()
		s.wantOutput("Waiting for the rollover of 2027 (closed), and not made now: 36 changes.")

		// The same export on another day shows that the SIS has settled.
		sleepUntil(2027, time.July, 1)
		s.rollover(0, "Rollover of 2027: waiting_for_sis", "So far: 1.")
		s.exports--
		s.export()
		s.run(pupil)
		s.rollover(11, "Rollover of 2027: ready", "A person can review and approve", "So far: 2.")

		// Once the rollover is done, nothing waits any more.
		s.finishRollover(2027)
		s.run(pupil, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup)
		if row := s.row(pupil); !strings.Contains(row, "/Students/400/Grade 10") || strings.Contains(row, "students-300") {
			t.Errorf("after the rollover: %s", row)
		}
		s.rollover(0, "Rollover of 2027: complete", "Runs handle grade changes as usual.")
		sleepUntil(2027, time.September, 2)
		s.run(pupil)
		s.rollover(0, "complete")
	})
}

func TestRolloverMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		sleepUntil(2027, time.July, 20)
		s.moveUp()
		s.export()
		s.run(pupil)
		sleepUntil(2027, time.August, 31)
		s.export()
		s.run(pupil)
		if strings.Contains(s.stderr, "Warning") {
			t.Errorf("a warning before the window closed: %s", s.stderr)
		}
		s.rollover(11, "ready")

		before := readFile(t, s.directory)
		for day := 1; day <= 3; day++ {
			sleepUntil(2027, time.September, day)
			s.export()
			p := s.run(pupil)
			if len(p.Checked.Steps()) != 0 || len(p.Held) == 0 {
				t.Errorf("September %d: %d changes, %d held", day, len(p.Checked.Steps()), len(p.Held))
			}
			if !strings.Contains(s.stderr, "Warning: The rollover window of 2027 closed on August 31") {
				t.Errorf("September %d: no warning from a plan: %s", day, s.stderr)
			}
		}
		s.look()
		if !strings.Contains(s.stderr, "Warning: The rollover window") {
			t.Errorf("no warning from a preview: %s", s.stderr)
		}
		s.export()
		s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
			return importCommand(ctx, args[:len(args)-2], stdout, stderr) // without --secrets
		}, 0)
		if !strings.Contains(s.stderr, "Warning: The rollover window") {
			t.Errorf("no warning from an import: %s", s.stderr)
		}
		if readFile(t, s.directory) != before {
			t.Error("the directory changed after the missed window")
		}
		s.rollover(11, "Rollover of 2027: missed", "No student was moved.")

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", s.db}, &out, &out); code != 0 || strings.Count(out.String(), "rollover_missed") != 1 {
			t.Errorf("audit search: %d\n%s", code, out.String())
		}
	})
}

// An empty export is rejected, and one that a person accepted although most
// students are missing does not count as a rollover.
func TestRolloverBadExports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.moveUp()
		for i := 4; i <= 10; i++ {
			delete(s.rows, fmt.Sprintf("%06d", i))
		}
		for day := 5; day <= 7; day++ {
			sleepUntil(2027, time.July, day)
			write(t, s.district.export, "Student_Number,Enroll_Status,First_Name,Middle_Name,Last_Name,Grade_Level,SchoolID,ExitDate,ExitCode\n")
			s.plan(2, "create")
			s.export()
			if day == 5 {
				s.plan(2, "create")
				_, rest, _ := strings.Cut(s.stderr, "import accept ")
				id, _, _ := strings.Cut(rest, " ")
				s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
					return importCommand(ctx, args, stdout, stderr)
				}, 0, "accept", id, "--reason", "summer school")
			}
			s.run(pupil)
			s.rollover(0, "waiting_for_sis", "3 of 11 students moved up")
		}
	})
}

// Without a graduation year from the SIS, new students wait for the new school
// year to be certain. Then they need no --school-year.
func TestRolloverSchoolYear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.schoolYear = ""
		s.change("s{{ .StudentNumber }}", "{{ .GradYear }}{{ .StudentNumber }}")
		s.change("groups:\n", "password: {initial: 'Pw-{{ .GradYear }}-{{ .StudentNumber }}'}\ngroups:\n")
		s.setLifecycle("")
		s.start()
		s.moveUp()
		s.rows["000099"] = "0,Theo,,Marsh,10,400,,"
		sleepUntil(2027, time.July, 6)
		s.export()
		p := s.run("000099")
		if !strings.Contains(s.stderr, "1 student waits") {
			t.Errorf("after one import: %s", s.stderr)
		}
		if len(p.Held) == 0 || p.HeldProblem != "" {
			t.Errorf("held: %d changes, %q, although only the new student needs a year", len(p.Held), p.HeldProblem)
		}
		sleepUntil(2027, time.July, 7)
		s.export()
		s.plan(2, "create", "--school-year", "2027") // it contradicts the SIS
		p = s.run("000099", core.ChangeCreate, core.ChangeAddGroup)
		for _, u := range p.Usernames {
			if u.StudentNumber == "000099" && u.Username.Username != "2030000099" {
				t.Errorf("username %s, want 2030000099", u.Username.Username)
			}
		}
		if row := s.row("000099"); !strings.Contains(row, "/Students/400/Grade 10") {
			t.Errorf("the new account: %s", row)
		}
	})
}

// A cohort OU needs no graduation year from the SIS, because the one from before the
// summer is kept.
func TestRolloverCohort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.schoolYear = ""
		s.change("mode: grade", "mode: cohort")
		s.change("/Students/{{ .School }}/Grade {{ .Grade }}", "/Students/Class of {{ .GradYear }}")
		s.setLifecycle("")
		s.start()
		sleepUntil(2027, time.July, 6)
		s.rows[pupil] = "0,May,,Li,9,300,,"
		s.export()
		p := s.run(pupil, core.ChangeUpdate)
		if len(p.Held) != 0 || p.HeldProblem != "" {
			t.Errorf("held: %d changes, %q", len(p.Held), p.HeldProblem)
		}
	})
}

func TestRolloverUsage(t *testing.T) {
	d := newDistrict(t, "empty.csv")
	for _, tt := range []struct {
		args []string
		want int
	}{
		{nil, 2}, {[]string{"approve"}, 2}, {[]string{"undo"}, 2}, {[]string{"status"}, 2},
		{[]string{"approve", "1", "--config", d.settings}, 2}, {[]string{"approve", "--reason", "x", "--config", d.settings}, 2},
		{[]string{"apply", "one", "--config", d.settings}, 2}, {[]string{"finish", "--config", d.settings}, 2},
		{[]string{"preview", "1", "--config", d.settings}, 2}, {[]string{"preview", "--reset-passwords", "13", "--config", d.settings}, 2},
		{[]string{"preview", "--reset-passwords", "", "--config", d.settings}, 2}, {[]string{"preview"}, 2},
		{[]string{"preview", "--config", d.settings, "--db", d.db, "--secrets", d.folder + "/secrets"}, 1}, {[]string{"status", "--config", d.settings, "x"}, 2},
		{[]string{"status", "--config", d.settings + "x"}, 1}, {[]string{"status", "--config", d.settings, "--db", d.db}, 1},
	} {
		var out bytes.Buffer
		if code := rolloverCommand(t.Context(), tt.args, &out, &out); code != tt.want {
			t.Errorf("%q: exit code %d, want %d: %s", tt.args, code, tt.want, out.String())
		}
	}
}
