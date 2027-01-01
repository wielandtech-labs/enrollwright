// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// syncBuffer can be read while the service writes to it.
type syncBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// scheduled is a district with a running service. Use it in a synctest bubble.
type scheduled struct {
	*district
	log    *syncBuffer
	cancel context.CancelFunc // tells the service to stop
	stop   func()             // the same, and waits until it has
}

// newScheduled has students and no accounts yet. The time is noon on March 1, 2027.
func newScheduled(t *testing.T, schedule string) *scheduled {
	t.Helper()
	d := &scheduled{district: newDistrict(t, "empty.csv"), log: &syncBuffer{}}
	sleepUntil(2027, time.March, 1)
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	d.scanned([]string{"--create-db"})
	d.schedule(schedule)
	return d
}

// schedule replaces the section in the settings.
func (d *scheduled) schedule(text string) {
	d.t.Helper()
	before, _, _ := strings.Cut(strings.ReplaceAll(readFile(d.t, d.settings), "\r\n", "\n"), "\nschedule:")
	write(d.t, d.settings, before+"\nschedule: "+text+"\n")
}

func (d *scheduled) serve() {
	d.t.Helper()
	ctx, cancel := context.WithCancel(d.t.Context())
	d.cancel = cancel
	done := make(chan int, 1)
	ready := make(chan struct{})
	go func() {
		done <- serveCommand(ctx, []string{"--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets")},
			io.Discard, d.log, newLoggers(d.log, d.log), func() { close(ready) })
	}()
	select {
	case <-ready:
	case code := <-done:
		d.t.Fatalf("the service ended with %d:\n%s", code, d.log)
	}
	d.stop = func() {
		cancel()
		if code := <-done; code != 0 {
			d.t.Errorf("the service ended with %d", code)
		}
	}
	synctest.Wait()
}

// wait lets time pass while the service runs.
func (d *scheduled) wait(length time.Duration) {
	time.Sleep(length)
	synctest.Wait()
}

func (d *scheduled) runs() []store.ServiceRun {
	d.t.Helper()
	view, err := store.OpenReadOnly(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	runs, err := view.ServiceRuns(d.t.Context(), 1000)
	if err != nil {
		d.t.Fatal(err)
	}
	return runs
}

// wantRuns compares every run, oldest first, as "slot or reason, outcome".
func (d *scheduled) wantRuns(want ...string) {
	d.t.Helper()
	var got []string
	for _, r := range d.runs() {
		when := r.Slot
		if when == "" {
			when = string(r.Reason)
		}
		got = append([]string{when + " " + string(r.Outcome)}, got...)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		d.t.Fatalf("the runs are\n  %s\nwant\n  %s\nlog:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), d.log)
	}
}

func (d *scheduled) accounts() int {
	return strings.Count(strings.TrimSpace(readFile(d.t, d.directory)), "\n")
}

// createEvents counts the audit events for new accounts, two for each.
func (d *scheduled) createEvents() int {
	d.t.Helper()
	var out bytes.Buffer
	if code := auditCommand(d.t.Context(), []string{"search", "--db", d.db, "--format", "csv"}, &out, &out); code != 0 {
		d.t.Fatal(out.String())
	}
	return strings.Count(out.String(), ",create,")
}

func TestScheduleFromPreviewToApply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30']}")
		d.receive("01-spring.csv")
		d.serve()
		d.wait(time.Hour)
		d.wantRuns() // the time had passed before the first start

		d.wait(24 * time.Hour)
		d.wantRuns("2027-03-02 05:30 previewed")
		if n := d.usernames(); n != 0 {
			t.Errorf("%d usernames were saved before a target was turned on", n)
		}

		d.target(0, "enable", "google")
		d.wait(24 * time.Hour)
		d.wantRuns("2027-03-02 05:30 previewed", "2027-03-03 05:30 plan_ready")
		if d.accounts() != 0 {
			t.Error("a plan was applied without auto_apply")
		}

		// The change counts without a restart. The plan is the same as before.
		d.schedule("{times: ['05:30'], auto_apply: true}")
		d.wait(24 * time.Hour)
		d.wantRuns("2027-03-02 05:30 previewed", "2027-03-03 05:30 plan_ready", "2027-03-04 05:30 applied")
		if d.accounts() == 0 {
			t.Error("the plan was not applied")
		}
		d.wait(24 * time.Hour)
		d.stop()
		if runs := d.runs(); len(runs) != 4 || runs[0].Outcome != store.RunNothing {
			t.Errorf("another run: %+v", runs)
		}
		if text := d.log.String(); strings.Contains(text, "0010") || strings.Contains(strings.ToLower(text), "smith") {
			t.Errorf("a student is in the log:\n%s", text)
		}
		var out bytes.Buffer
		if auditCommand(t.Context(), []string{"search", "--db", d.db, "--format", "csv"}, &out, &out); !strings.Contains(out.String(), "enrollwright service (") {
			t.Errorf("the audit log doesn't name the service:\n%.500s", &out)
		}
	})
}

func TestScheduleCatchesUpOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30', '17:00']}")
		d.receive("01-spring.csv")
		d.serve()
		d.wait(6 * time.Hour)
		d.stop()
		d.wantRuns("2027-03-01 17:00 previewed")
		time.Sleep(5 * 24 * time.Hour) // until 18:00 on March 6
		d.serve()
		d.wait(5 * time.Minute)
		d.wantRuns("2027-03-01 17:00 previewed", "2027-03-06 17:00 previewed")

		// A new time that has passed today isn't one that was missed.
		d.schedule("{times: ['17:30']}")
		d.wait(5 * time.Minute)
		d.stop()
		d.serve()
		d.wait(5 * time.Minute)
		d.wantRuns("2027-03-01 17:00 previewed", "2027-03-06 17:00 previewed")
		d.stop()
	})
}

// The clocks go forward on March 14 and back on November 7.
func TestScheduleWhenTheClocksChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			month      time.Month
			day        int
			at         string
			hour, zone int // of the run, in UTC
		}{{time.March, 14, "02:30", 7, 0}, {time.November, 7, "01:30", 5, 30}} {
			d := newScheduledAt(t, "{times: ['"+tt.at+"']}", tt.month, tt.day-1)
			d.receive("01-spring.csv")
			d.serve()
			d.wait(36 * time.Hour)
			d.stop()
			runs := d.runs()
			if len(runs) != 1 {
				t.Fatalf("%s: %d runs", tt.at, len(runs))
			}
			started := runs[0].StartedAt.UTC()
			if started.Hour() != tt.hour || started.Minute() != tt.zone || started.Day() != tt.day {
				t.Errorf("%s: started at %s", tt.at, started)
			}
		}
	})
}

func newScheduledAt(t *testing.T, schedule string, month time.Month, day int) *scheduled {
	t.Helper()
	if time.Now().Before(time.Date(2027, time.March, 1, 0, 0, 0, 0, time.UTC)) {
		d := newScheduled(t, schedule)
		sleepUntil(2027, month, day)
		return d
	}
	sleepUntil(2027, month, day)
	d := &scheduled{district: newDistrict(t, "empty.csv"), log: &syncBuffer{}}
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	d.schedule(schedule)
	return d
}

// 26 more students than in the sample export need approval.
func (d *scheduled) receiveMany() {
	d.t.Helper()
	text := readFile(d.t, filepath.Join(sampleData, "powerschool", "01-spring.csv"))
	row := strings.Split(text, "\n")[1]
	for i := range 26 {
		text += strings.ReplaceAll(row, "001001", fmt.Sprintf("0020%02d", i)) + "\n"
	}
	write(d.t, d.export, text)
}

func TestScheduleNeverAppliesWithoutApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30', '05:40'], auto_apply: true}")
		d.receiveMany()
		d.target(0, "enable", "google")
		before := readFile(t, d.directory)
		d.serve()
		d.wait(17*time.Hour + 35*time.Minute) // 05:35
		d.wantRuns("2027-03-02 05:30 needs_approval")
		// Even an approved plan is for a person to apply.
		d.plan(0, "approve", "1", "--reason", "new school")
		d.wait(time.Hour)
		d.stop()
		d.wantRuns("2027-03-02 05:30 needs_approval", "2027-03-02 05:40 plan_ready")
		d.serve() // and it isn't picked up at a start either
		d.wait(time.Hour)
		d.stop()
		if len(d.runs()) != 2 || readFile(t, d.directory) != before {
			t.Error("the plan was applied")
		}
		d.applyPlan(0, "1")
	})
}

// A mistake in placement.ou would move every student, so a person has to look first.
func TestPlacementChangeNeedsApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30'], auto_apply: true}")
		d.receiveMany()
		d.target(0, "enable", "google")
		d.plan(11, "create")
		d.plan(0, "approve", "1", "--reason", "new school")
		d.applyPlan(0, "1")
		before := readFile(t, d.directory)

		settings := readFile(t, d.settings)
		const ou = "/Students/{{ .School }}/Grade {{ .Grade }}"
		if strings.Count(settings, ou) != 1 {
			t.Fatalf("the settings don't have %s once", ou)
		}
		write(t, d.settings, strings.Replace(settings, ou, "/Students/Grade {{ .Grade }}", 1))
		d.serve()
		d.wait(18 * time.Hour)
		d.stop()
		d.wantRuns("2027-03-02 05:30 needs_approval")
		d.plan(0, "show", "2")
		d.wantOutput("Plan 2: needs_approval", "Over a limit: google: ", " accounts to move, which is over the limit of 10% of ")
		d.applyPlan(11, "2")
		if readFile(t, d.directory) != before {
			t.Error("accounts were moved without approval")
		}

		d.plan(0, "approve", "2", "--reason", "new OUs")
		d.applyPlan(0, "2")
		if text := readFile(t, d.directory); strings.Contains(text, "/Students/100/") || !strings.Contains(text, "/Students/Grade ") {
			t.Errorf("not every account was moved:\n%s", text)
		}
	})
}

func TestScheduleOnNewExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{on_new_export: true}")
		d.serve()
		d.wait(time.Hour)
		d.wantRuns()
		d.receive("01-spring.csv")
		d.wait(5 * time.Minute)
		d.wantRuns("new_export previewed")

		// One that is rejected is tried once, until it changes.
		write(t, d.export, "nonsense\n")
		d.wait(time.Hour)
		d.wantRuns("new_export previewed", "new_export rejected")
		d.receive("02-transfers.csv")
		d.wait(time.Hour)
		d.wantRuns("new_export previewed", "new_export rejected", "new_export previewed")
		d.stop()
	})
}

func TestScheduleWaitsForOtherCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['12:30']}")
		d.receive("01-spring.csv")
		d.serve()
		db, err := store.OpenExisting(t.Context(), d.db)
		if err != nil {
			t.Fatal(err)
		}
		d.wait(time.Hour)
		d.wantRuns()
		if n := strings.Count(d.log.String(), "another Enrollwright command"); n != 1 {
			t.Errorf("said %d times that it waits:\n%s", n, d.log)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		d.wait(5 * time.Minute)
		d.wantRuns("2027-03-01 12:30 previewed")

		// Between runs, others can use the database.
		if db, err = store.OpenExisting(t.Context(), d.db); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		d.stop()
	})
}

func TestScheduleWithProblems(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['12:30', '13:30', '14:30']}")
		d.receive("01-spring.csv")
		d.serve()
		good := readFile(t, d.settings)
		write(t, d.settings, good+"\nunknown: 1\n")
		d.wait(time.Hour)
		d.wantRuns("2027-03-01 12:30 failed")
		if n := strings.Count(d.log.String(), "The settings can't be used, so runs will fail"); n != 1 {
			t.Errorf("complained %d times:\n%s", n, d.log)
		}
		write(t, d.settings, good)
		d.wait(time.Hour)
		d.wantRuns("2027-03-01 12:30 failed", "2027-03-01 13:30 previewed")
		d.stop()
	})
}

func TestServeNeedsSomethingToDo(t *testing.T) {
	d := newDistrict(t, "empty.csv")
	var out bytes.Buffer
	args := []string{"--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets")}
	serve := func() int {
		out.Reset()
		return serveCommand(t.Context(), args, &out, &out, newLoggers(&out, &out), func() {})
	}
	if code := serve(); code != 2 || !strings.Contains(out.String(), "neither a schedule nor a dashboard section") {
		t.Errorf("no section: %d, %s", code, &out)
	}
	write(t, d.settings, readFile(t, d.settings)+"\nschedule: {times: ['05:30']}\n")
	if code := serve(); code != 1 || !strings.Contains(out.String(), "open the database") {
		t.Errorf("no database: %d, %s", code, &out)
	}
}

// crashFolder tells TestCrashingService where its files are.
const crashFolder = "ENROLLWRIGHT_TEST_SERVICE_FOLDER"

// crashPerson makes the run one that a person started.
const crashPerson = "ENROLLWRIGHT_TEST_SERVICE_PERSON"

const crashCode = 86

// atThirdAccount is called when the service has made about three accounts in a run,
// and is about to save the last. The database calls it, so that the service can't go on
// meanwhile. Waiting for this in a loop would stop the clock of the bubble, and
// with it a service that waits before it tries a change again.
var atThirdAccount func()

func init() {
	sqlite.MustRegisterScalarFunction("test_third_account", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		if atThirdAccount != nil {
			atThirdAccount()
			atThirdAccount = nil
		}
		return int64(0), nil
	})
}

// startPlan lets the service begin to apply a plan of 20 changes, and calls do in
// the middle of it.
func (d *scheduled) startPlan(do func()) {
	d.t.Helper()
	d.applySlowly(do, d.serve)
}

// applySlowly calls do in the middle of a plan that start leads to. The export is
// imported already, so nothing has to settle.
func (d *scheduled) applySlowly(do, start func()) {
	d.t.Helper()
	d.receive("01-spring.csv")
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return importCommand(ctx, args[:4], stdout, stderr)
	}, 0)
	d.target(0, "enable", "google")
	db, err := sql.Open("sqlite", d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	// Each account has two events, before and after it is made.
	_, err = db.ExecContext(d.t.Context(), `CREATE TRIGGER test_third_account BEFORE INSERT ON audit_events
		WHEN NEW.kind = 'create' AND (SELECT count(*) FROM audit_events WHERE kind = 'create') = 5
		BEGIN SELECT test_third_account(); END`)
	if err := errors.Join(err, db.Close()); err != nil {
		d.t.Fatal(err)
	}
	reached := make(chan struct{})
	atThirdAccount = func() {
		do()
		close(reached)
	}
	start()
	select {
	case <-reached:
	case <-time.After(time.Hour):
		d.t.Fatalf("the service made no third account:\n%s", d.log)
	}
}

// TestCrashingService is not a test of its own. TestGoOnAfterCrash runs it in
// another process, which dies in the middle of a run.
func TestCrashingService(t *testing.T) {
	folder := os.Getenv(crashFolder)
	if folder == "" {
		t.Skip("only for TestGoOnAfterCrash")
	}
	synctest.Test(t, func(t *testing.T) {
		byPerson := os.Getenv(crashPerson) != ""
		at := "12:30"
		if byPerson {
			at = "05:30" // no run by itself
		}
		d := newScheduled(t, "{times: ['"+at+"'], auto_apply: true}")
		d.move(folder)
		crash := func() { os.Exit(crashCode) } // nothing gets to clean up
		if byPerson {
			newDashboardRuns(t, d).applySlowly(crash)
			return
		}
		d.startPlan(crash)
	})
}

// move puts the files in another folder.
func (d *scheduled) move(folder string) {
	d.t.Helper()
	if err := os.CopyFS(folder, os.DirFS(d.folder)); err != nil {
		d.t.Fatal(err)
	}
	write(d.t, filepath.Join(folder, "e.yaml"), strings.ReplaceAll(readFile(d.t, d.settings), d.folder, folder))
	d.at(folder)
}

func (d *scheduled) at(folder string) {
	d.folder, d.settings, d.db = folder, filepath.Join(folder, "e.yaml"), filepath.Join(folder, "e.db")
	d.export, d.directory = filepath.Join(folder, "in", "students.csv"), filepath.Join(folder, "google.csv")
}

// wantRest starts the service again and checks that every change of the plan is
// made, and only once.
func (d *scheduled) wantRest(first string) {
	d.t.Helper()
	d.serve()
	d.wait(time.Minute)
	d.stop()
	d.wantRuns("2027-03-01 12:30 "+first, "resume applied", "2027-03-01 12:30 nothing_to_change")
	// In that file, students choose their password in AD, so Google has no column for it.
	var rows []string
	for line := range strings.Lines(strings.ReplaceAll(readFile(d.t, d.directory), "\r\n", "\n")) {
		rows = append(rows, line[:strings.LastIndex(line, ",")]+"\n")
	}
	path := filepath.Join(d.t.TempDir(), "google.csv")
	write(d.t, path, strings.Join(rows, ""))
	wantFile(d.t, path, "google-1-spring.csv")
	// Two events each, and more for a change that was tried or sent again. Making
	// every account again would take at least 26.
	if n := d.createEvents(); n < 20 || n > 25 {
		d.t.Errorf("%d events for 10 new accounts", n)
	}
	d.plan(0, "show", "1")
	d.wantOutput("Plan 1: applied", "All 20 changes are made.")
}

// The change that is being made is finished. The rest comes at the next start,
// before the catch-up run.
func TestGoOnAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['12:30'], auto_apply: true}")
		d.startPlan(func() { d.cancel() })
		d.stop()
		if n := d.accounts(); n > 9 {
			t.Fatalf("the service went on until it had made %d accounts", n)
		}
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: partial")
		d.wantRest("interrupted")
	})
}

// crash lets another process die in the middle of a run, and returns its folder.
func crash(t *testing.T, environment ...string) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "district")
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.timeout=3m", "-test.run=^TestCrashingService$")
	command.Env = append(append(os.Environ(), crashFolder+"="+folder), environment...)
	text, err := command.CombinedOutput()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != crashCode {
		t.Fatalf("the service did not crash: %v\n%s", err, text)
	}
	return folder
}

func TestGoOnAfterCrash(t *testing.T) {
	folder := crash(t)
	synctest.Test(t, func(t *testing.T) {
		sleepUntil(2027, time.March, 1)
		d := &scheduled{district: &district{t: t}, log: &syncBuffer{}}
		d.at(folder)
		d.wait(40 * time.Minute)
		if n := d.accounts(); n < 1 || n > 9 {
			t.Fatalf("the service crashed after %d accounts", n)
		}
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: applying")
		d.wantRest("interrupted")
	})
}

// Turning auto_apply off also stops the service from going on with a plan.
func TestNoGoingOnWithoutAutoApply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['12:30'], auto_apply: true}")
		d.startPlan(func() { d.cancel() })
		d.stop()
		made := d.accounts()
		d.schedule("{times: ['12:30']}")
		d.serve()
		d.wait(time.Minute)
		d.stop()
		d.wantRuns("2027-03-01 12:30 interrupted", "2027-03-01 12:30 plan_ready")
		if d.accounts() != made {
			t.Error("the service went on with the plan")
		}
	})
}

// A person asked for the reset, so it is finished even without auto_apply.
func TestScheduleRetriesPasswordResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.addAD()
		d := &scheduled{district: s.district, log: &syncBuffer{}}
		sleepUntil(2027, time.March, 1)
		s.export()
		d.plan(10, "create", "--create-db")
		d.target(0, "enable", "active_directory")
		d.target(0, "enable", "google")
		d.applyPlan(0, "1")
		username := strings.Split(s.row(pupil), ",")[2]
		time.Sleep(time.Minute)
		d.reset(0, "reset", "--student-number", pupil)
		const late = "Quiet-Maple-Lantern-42"
		d.leaveReset(late)

		d.schedule("{times: ['12:30', '13:30']}")
		d.serve()
		d.target(0, "disable", "google")
		d.wait(time.Hour)
		if signsIn(t, d.directory, username, late) || !strings.Contains(d.log.String(), "did not reach every account: 1.") {
			t.Errorf("while Google is off:\n%s", d.log)
		}
		d.target(0, "enable", "google")
		d.wait(time.Hour)
		d.stop()
		if !signsIn(t, d.directory, username, late) || !strings.Contains(d.log.String(), "finished now: 1.") {
			t.Errorf("the reset is not finished:\n%s", d.log)
		}
		d.wantRuns("2027-03-01 12:30 nothing_to_change", "2027-03-01 13:30 nothing_to_change")
		for _, private := range []string{late, username, pupil} {
			if strings.Contains(d.log.String(), private) {
				t.Errorf("the log has %q:\n%s", private, d.log)
			}
		}
		d.reset(0, "status")
	})
}

// A run would end a rollover that a person approved, so it waits.
func TestScheduleWaitsForTheRollover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		for i := 20; i < 34; i++ {
			s.rows[fmt.Sprintf("%06d", i)] = active
		}
		s.start()
		s.moveUp()
		s.settle(time.July, 7) // and 8
		d := &scheduled{district: s.district, log: &syncBuffer{}}
		d.schedule("{times: ['13:30', '14:30'], auto_apply: true}") // it is 13:00
		s.roll(11, []string{"preview"})
		id := s.lastPlan()
		s.roll(0, []string{"approve", id, "--reason", "July"})
		d.serve()
		d.wait(45 * time.Minute)
		d.wantRuns()
		if n := strings.Count(d.log.String(), "A run is due, but it waits: a rollover is waiting to be applied"); n != 1 {
			t.Errorf("it said %d times that it waits:\n%s", n, d.log)
		}
		s.roll(0, []string{"apply", id})
		s.export()
		d.wait(5 * time.Minute)
		d.wantRuns("2027-07-08 13:30 nothing_to_change")
		d.stop()
	})
}

// A directory's own message can hold a student's name.
func TestReasonOf(t *testing.T) {
	secret := errors.New("Alex Smith already exists")
	for _, err := range []error{
		secret, fmt.Errorf("list: %w", &core.RetryableError{Err: secret}), fmt.Errorf("Alex Smith: %w", preview.ErrNoStudents),
		errors.Join(secret, planstore.ErrExpired),
	} {
		if text := reasonOf(err); text == "" || strings.Contains(text, "Smith") {
			t.Errorf("%v is logged as %q", err, text)
		}
	}
	if text := reasonOf(fmt.Errorf("open: %w: the folder", secrets.ErrExposed)); !strings.Contains(text, "the folder") {
		t.Errorf("exposed credentials: %q", text)
	}
}
