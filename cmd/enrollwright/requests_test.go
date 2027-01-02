// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

// dashboardRuns is a district whose service does what people ask for in a browser. Use
// it in a synctest bubble.
type dashboardRuns struct {
	*scheduled
	files     serviceFiles
	runs      *scheduler
	send      func(method, path string, form url.Values) (status int, text string)
	monitored bool // look for problems too, which makes long tests slow
}

const testSchedule = "\nschedule:"

// newDashboardRuns adds the dashboard to the settings. Call start before anything else.
func newDashboardRuns(t *testing.T, d *scheduled) *dashboardRuns {
	t.Helper()
	before, schedule, found := strings.Cut(strings.ReplaceAll(readFile(t, d.settings), "\r\n", "\n"), testSchedule)
	text := strings.TrimRight(before, "\n") + "\n" + deskSettings
	if found {
		text += testSchedule + schedule
	}
	write(t, d.settings, text)
	return &dashboardRuns{scheduled: d, files: serviceFiles{d.settings, d.db, filepath.Join(d.folder, "secrets")}}
}

// start is what serve does, without a network.
func (d *dashboardRuns) start() {
	d.t.Helper()
	settings, err := config.Load(d.settings)
	if err != nil {
		d.t.Fatal(err)
	}
	if err := updateDatabase(d.t.Context(), d.db); err != nil {
		d.t.Fatal(err)
	}
	logger := log.New(d.log, "", 0)
	d.runs = newScheduler(d.files, settings, "tester", logger, logger)
	ctx, cancel := context.WithCancel(d.t.Context())
	d.cancel = cancel
	watched := make(chan struct{})
	d.stop = func() {
		cancel()
		<-d.runs.ended
		<-watched
	}
	d.signIn()
	go func() {
		defer close(watched)
		if d.monitored {
			d.runs.watch.run(ctx)
		}
	}()
	go d.runs.run(ctx)
	synctest.Wait()
}

// signIn is needed again after an hour.
func (d *dashboardRuns) signIn() { d.send = signedInTo(d.t, d.files, d.runs) }

// page returns a page, which must have these texts.
func (d *dashboardRuns) page(path string, texts ...string) string {
	d.t.Helper()
	status, page := d.send("GET", path, nil)
	if status != http.StatusOK {
		d.t.Fatalf("%s: status %d\n%s", path, status, page)
	}
	for _, text := range texts {
		if !strings.Contains(page, text) {
			d.t.Errorf("%s has no %q:\n%s", path, text, page)
		}
	}
	return page
}

// fill returns the fields that the page has hidden in the form, and adds others.
func (d *dashboardRuns) fill(path, action string, others url.Values) url.Values {
	d.t.Helper()
	text := d.page(path)
	_, form, found := strings.Cut(text, `action="`+action+`"`)
	if !found {
		d.t.Fatalf("%s has no form for %s:\n%s", path, action, text)
	}
	form, _, _ = strings.Cut(form, "</form>")
	values := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(form, -1) {
		values.Set(m[1], m[2])
	}
	for key, value := range others {
		values[key] = value
	}
	return values
}

// press sends a form from a page, and returns the address that it leads to.
func (d *dashboardRuns) press(path, action string, others url.Values) string {
	d.t.Helper()
	status, to := d.send("POST", action, d.fill(path, action, others))
	if status != http.StatusSeeOther {
		d.t.Fatalf("%s: status %d\n%s", action, status, to)
	}
	to, _, _ = strings.Cut(to, "?")
	return to
}

// ends waits for the end of a run and returns its page.
func (d *dashboardRuns) ends(path string, texts ...string) string {
	d.t.Helper()
	for range 600 {
		synctest.Wait()
		if d.runs.now.ID() == 0 {
			return d.page(path, texts...)
		}
		time.Sleep(time.Second)
	}
	d.t.Fatalf("%s doesn't end", path)
	return ""
}

// applySlowly lets a person apply a plan, and calls do in the middle of it.
func (d *dashboardRuns) applySlowly(do func()) {
	d.t.Helper()
	d.scheduled.applySlowly(do, func() {
		d.start()
		d.ends(d.press("/", "/plans/new", nil), "Plan 1 has 20 changes.")
		d.press("/plans/1", "/plans/1/apply", nil)
	})
}

// From the export to the end of the rollover, and only in the browser.
func TestRolloverOnlyInTheBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		for i := 20; i < 34; i++ {
			s.rows[fmt.Sprintf("%06d", i)] = active
		}
		s.start()
		d := newDashboardRuns(t, &scheduled{district: s.district, log: &syncBuffer{}})
		d.start() // the settings have no schedule
		first := s.row("000001")

		// Before the summer.
		s.rows["000050"] = active
		s.export()
		d.ends(d.press("/", "/plans/new", nil), "Made a plan to apply", "Plan 2 has ", "Import the export and make a plan")
		d.page("/plans/2", "by emergency link from ")
		d.ends(d.press("/plans/2", "/plans/2/apply", nil), "Applied")
		s.row("000050")
		if text := d.page("/rollover"); strings.Contains(text, `action="/rollover/preview"`) {
			t.Errorf("there can be a rollover in March:\n%s", text)
		}

		d.stop() // or it looks at the clock each minute until July
		sleepUntil(2027, time.July, 10)
		s.moveUp()
		s.export()
		d.start()
		if text := d.page("/rollover"); strings.Contains(text, `name="school-year"`) {
			t.Errorf("it asks for the school year before it has to:\n%s", text)
		}
		stopped := d.ends(d.press("/rollover", "/rollover/preview", url.Values{"grade": {"10"}}), "Needs the school year")
		if strings.Contains(stopped, "--school-year") {
			t.Errorf("the page is about the command line:\n%s", stopped)
		}
		d.page("/rollover", "I checked the SIS.", "moved up one grade", `name="school-year" type="checkbox" value="2028"`)
		d.ends(d.press("/rollover", "/rollover/preview", url.Values{"grade": {"10"}, "school-year": {"2028"}}), "Made a plan that needs approval", "Plan 3 has ")
		if text := d.page("/plans/3", "with new passwords for grades 10"); strings.Contains(text, `action="/plans/3/apply"`) {
			t.Error("a plan without approval has a button to apply it")
		}
		d.press("/plans/3", "/plans/3/approve", url.Values{"reason": {"July"}})
		// A plan would end the rollover.
		if status, text := d.send("POST", "/plans/new", d.fill("/", "/plans/new", nil)); status != http.StatusConflict || !strings.Contains(text, "A rollover plan is approved or has started") {
			t.Errorf("status %d:\n%s", status, text)
		}
		d.ends(d.press("/plans/3", "/plans/3/apply", nil), "Applied", "The rollover of 2027 is finished.", "enrollwright passwords export --school", `<a href="/sheets">`)
		if status, text := d.send("POST", "/sheets/open", url.Values{"school": {"400"}}); status != http.StatusOK || !strings.Contains(text, `class="password"`) {
			t.Errorf("no sheet after the rollover: status %d\n%s", status, text)
		}
		d.page("/rollover", "The rollover is finished.")
		if now := s.row("000001"); now == first || !strings.Contains(now, "Grade 10") {
			t.Errorf("the student was not moved: %s", now)
		}
		d.stop()
		s.rollover(0, "complete")

		events := d.auditLog()
		for _, want := range []string{"start_run", "Import the export and make a plan for the rollover.", "emergency link from "} {
			if !strings.Contains(events, want) {
				t.Errorf("the audit log has no %q", want)
			}
		}
		for line := range strings.Lines(events) {
			if strings.Contains(line, ",set_password,") && !strings.Contains(line, "emergency link from ") {
				t.Errorf("a change without the person who pressed the button: %s", line)
			}
		}
	})
}

// However often and wherever someone presses a button, there is one run.
func TestOnePressOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.receive("01-spring.csv")
		d.target(0, "enable", "google")
		d.start()
		for _, button := range []struct{ page, action string }{{"/", "/plans/new"}, {"/plans/1", "/plans/1/apply"}} {
			before := len(d.saved())
			form, other := d.fill(button.page, button.action, nil), signedInTo(t, d.files, d.runs)
			var wait sync.WaitGroup
			answers := make([]string, 20)
			for i := range answers {
				send := d.send
				if i%2 == 1 {
					send = other
				}
				wait.Go(func() { _, answers[i] = send("POST", button.action, form) })
			}
			wait.Wait()
			d.ends(strings.Split(answers[0], "?")[0])
			_, late := d.send("POST", button.action, form)
			d.ends(strings.Split(late, "?")[0])
			started := 0
			for _, to := range append(answers, late) {
				if strings.HasSuffix(to, "?done=started") {
					started++
				} else if !strings.HasSuffix(to, "?done=other") {
					t.Errorf("%s leads to %s", button.action, to)
				}
				if strings.Split(to, "?")[0] != strings.Split(answers[0], "?")[0] {
					t.Errorf("%s leads to %s and to %s", button.action, to, answers[0])
				}
			}
			if runs := d.saved(); started != 1 || len(runs) != before+1 {
				t.Errorf("%s: %d started, and there are %d more runs", button.action, started, len(runs)-before)
			}
		}
		d.stop()
		if d.createEvents() != 20 {
			t.Errorf("%d events for 10 accounts", d.createEvents())
		}
	})
}

// saved is scheduled.runs, which the field runs hides.
func (d *dashboardRuns) saved() []store.ServiceRun { d.t.Helper(); return d.scheduled.runs() }

// The form is sent although the page has no button.
func TestPlansThatCantBeApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.receiveMany()
		d.target(0, "enable", "google")
		before := readFile(t, d.directory)
		d.start()
		d.ends(d.press("/", "/plans/new", nil), "Made a plan that needs approval")
		refused := func(id, newest int, why string) {
			t.Helper()
			status, text := d.send("POST", fmt.Sprintf("/plans/%d/apply", id), url.Values{"newest": {fmt.Sprint(newest)}})
			if status != http.StatusConflict && status != http.StatusNotFound || !strings.Contains(text, why) {
				t.Errorf("plan %d: status %d, and no %q in\n%s", id, status, why, text)
			}
		}
		refused(1, 1, "Plan 1 needs approval first.")
		refused(9, 1, "There is no such plan")
		d.press("/plans/1", "/plans/1/approve", url.Values{"reason": {"new school"}})
		d.page("/plans/1", "Apply this plan")
		time.Sleep(25 * time.Hour) // the scheduled run comes in between
		d.signIn()
		refused(1, len(d.saved()), "was not applied, because it has expired")
		d.plan(11, "create")
		d.plan(0, "reject", "2")
		refused(2, len(d.saved()), "because it is rejected")
		d.stop()
		if readFile(t, d.directory) != before {
			t.Error("accounts were changed")
		}
		for _, r := range d.saved() {
			if r.Job == store.JobApply {
				t.Errorf("a run was saved: %+v", r)
			}
		}
	})
}

// goOn checks that the page says what happened, and finishes the plan there.
func (d *dashboardRuns) goOn(outcome string) {
	d.t.Helper()
	if n := d.accounts(); n < 1 || n > 9 {
		d.t.Fatalf("%d accounts are made", n)
	}
	d.page("/", outcome)
	d.page("/runs/2", outcome, " of 20 changes of the plan are made")
	d.wait(20 * time.Minute) // nothing goes on by itself
	if n := len(d.saved()); n != 2 {
		d.t.Fatalf("%d runs", n)
	}
	d.signIn()
	d.ends(d.press("/runs/2", "/plans/1/apply", nil), "Applied", "20 of 20 changes of the plan are made")
	d.stop()
	if n := d.createEvents(); n < 20 || n > 25 {
		d.t.Errorf("%d events for 10 new accounts", n)
	}
}

func TestGoOnInTheBrowserAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30'], auto_apply: true}"))
		d.applySlowly(func() { d.cancel() })
		<-d.runs.ended
		d.start()
		d.goOn("Cut off, because the service stopped")
	})
}

func TestGoOnInTheBrowserAfterCrash(t *testing.T) {
	folder := crash(t, crashPerson+"=1")
	synctest.Test(t, func(t *testing.T) {
		sleepUntil(2027, time.March, 1)
		s := &scheduled{district: &district{t: t}, log: &syncBuffer{}}
		s.at(folder)
		d := &dashboardRuns{scheduled: s, files: serviceFiles{s.settings, s.db, filepath.Join(folder, "secrets")}}
		d.wait(10 * time.Minute)
		d.start()
		d.goOn("Cut off, because the service stopped")
	})
}

func TestStopButton(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30'], auto_apply: true}"))
		d.applySlowly(func() {
			if status, to := d.send("POST", "/runs/2/stop", nil); status != http.StatusSeeOther || to != "/runs/2?done=stopping" {
				t.Errorf("status %d: %s", status, to)
			}
		})
		d.ends("/runs/2", "Someone stopped the run.")
		if status, text := d.send("POST", "/runs/2/stop", nil); status != http.StatusConflict || !strings.Contains(text, "This run has ended already.") {
			t.Errorf("status %d:\n%s", status, text)
		}
		if !strings.Contains(d.auditLog(), "stop_run") {
			t.Error("the stop is not in the audit log")
		}
		d.goOn("Stopped by a person")
	})
}

// brokenDirectory puts a name in every error.
type brokenDirectory struct {
	core.Connector
	list bool // List fails too
}

var errWithName = errors.New("CN=Alex Secretname already exists")

func (b *brokenDirectory) Apply(context.Context, core.Change) (core.Result, error) {
	return core.Result{}, errWithName
}

func (b *brokenDirectory) List(ctx context.Context) ([]core.Account, error) {
	if b.list {
		return nil, errWithName
	}
	return b.Connector.List(ctx)
}

func TestRunsHideTheDirectorysErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.receive("01-spring.csv")
		d.target(0, "enable", "google")
		real, err := file.Open("google", d.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = real.Close() }()
		broken := &brokenDirectory{Connector: real}
		memoryFiles.Store(d.directory, broken)
		defer memoryFiles.Delete(d.directory)
		d.start()
		d.ends(d.press("/", "/plans/new", nil))
		pages := d.ends(d.press("/plans/1", "/plans/1/apply", nil), "Partly applied", "<h2>Not made", "the directory reported an error")
		broken.list = true
		pages += d.ends(d.press("/runs/2", "/plans/1/apply", nil), "Failed", "Something went wrong with a directory")
		pages += d.ends(d.press("/", "/plans/new", nil), "Failed")
		pages += d.page("/") + d.page("/runs") + d.page("/plans/1")
		d.stop()
		saved := fmt.Sprint(d.saved())
		view, err := store.OpenReadOnly(t.Context(), d.db)
		if err != nil {
			t.Fatal(err)
		}
		skips, err := view.RunSkips(t.Context(), 2)
		if err := errors.Join(err, view.Close()); err != nil || len(skips) == 0 {
			t.Fatalf("%d skips, %v", len(skips), err)
		}
		for where, text := range map[string]string{"a page": pages, "the messages": d.log.String(), "the database": saved + fmt.Sprint(skips)} {
			if strings.Contains(text, "Secretname") {
				t.Errorf("%s has the directory's own error:\n%s", where, text)
			}
		}
	})
}

// A command on the server has the database, or the service is stopping.
func TestRunsThatCantStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.receive("01-spring.csv")
		d.start()
		form := d.fill("/", "/plans/new", nil)
		db, err := store.OpenExisting(t.Context(), d.db)
		if err != nil {
			t.Fatal(err)
		}
		var wait sync.WaitGroup
		for range 3 {
			wait.Go(func() {
				if status, text := d.send("POST", "/plans/new", form); status != http.StatusServiceUnavailable || !strings.Contains(text, "A run is in progress") {
					t.Errorf("status %d:\n%s", status, text)
				}
			})
		}
		wait.Wait()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if n := len(d.saved()); n != 0 {
			t.Errorf("%d runs", n)
		}
		d.ends(d.press("/", "/plans/new", nil), "Plan 1 has 20 changes.") // also while no target is on
		d.page("/", "No target is turned on")
		d.stop()
		if status, text := d.send("POST", "/plans/new", d.fill("/", "/plans/new", nil)); status != http.StatusConflict || !strings.Contains(text, string(errStopping)) {
			t.Errorf("status %d:\n%s", status, text)
		}
	})
}

func TestFinishTheRolloverInTheBrowser(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		for i := 20; i < 34; i++ {
			s.rows[fmt.Sprintf("%06d", i)] = active
		}
		s.start()
		s.moveUp()
		s.settle(time.July, 7)
		office := officeWork{files: serviceFiles{s.settings, s.db, filepath.Join(s.folder, "secrets")}}
		refused(t, office.FinishRollover(t.Context(), "op@example.org", "done"), "Only a rollover that has started")
		s.roll(11, []string{"preview"})
		id := s.lastPlan()
		s.roll(0, []string{"approve", id, "--reason", "July"})
		// One account changes after the plan was made.
		row := s.row("000020")
		write(t, s.directory, strings.Replace(readFile(t, s.directory), row, strings.Replace(row, "true", "false", 1), 1))
		s.roll(12, []string{"apply", id})
		data, err := office.Rollover(t.Context())
		if err != nil || !data.CanFinish {
			t.Fatalf("%+v, %v", data, err)
		}
		if err := office.FinishRollover(t.Context(), "op@example.org", "one account fails"); err != nil {
			t.Fatal(err)
		}
		s.rollover(0, "complete")
		if events := s.auditLog(); !strings.Contains(events, "one account fails") || !strings.Contains(events, "op@example.org") {
			t.Errorf("the audit log:\n%s", events)
		}
		if _, err := office.StartRun(t.Context(), web.RunForm{}); !errors.Is(err, errStopping) {
			t.Errorf("without a service: %v", err)
		}
	})
}
