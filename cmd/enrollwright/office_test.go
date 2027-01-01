// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const leftLongAgo = "2,Ada,,Byron,9,300,2027-02-01,T1"

// newOffice is a school with two directories where 11 students have left. Plan 4
// turns off their 22 accounts and needs approval.
func newOffice(t *testing.T) (*school, officeWork) {
	t.Helper()
	s, _, work, _ := newDesk(t)
	for id := 2; id <= 3; id++ { // in steps, so that there aren't too many new accounts at once
		for i := range 20 {
			s.rows[fmt.Sprintf("%06d", id*100+i)] = active
		}
		s.export()
		s.plan(10, "create")
		s.applyPlan(0, fmt.Sprint(id))
	}
	for i := range 11 {
		s.rows[fmt.Sprintf("%06d", 200+i)] = leftLongAgo
	}
	s.export()
	s.plan(11, "create")
	return s, officeWork{files: work.files}
}

// addDashboard puts the section back after setLifecycle has written the settings.
func (s *school) addDashboard() {
	s.t.Helper()
	write(s.t, s.settings, readFile(s.t, s.settings)+deskSettings)
}

func runImportOnly(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
	return importCommand(ctx, args[:len(args)-2], stdout, stderr) // without --secrets
}

// edit changes the database behind Enrollwright's back.
func (s *school) edit(query string) {
	s.t.Helper()
	db, err := sql.Open("sqlite", s.db)
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = db.ExecContext(s.t.Context(), query)
	if err := errors.Join(err, db.Close()); err != nil {
		s.t.Fatal(err)
	}
}

// refused checks that the office gives this reason for doing nothing.
func refused(t *testing.T, err error, texts ...string) {
	t.Helper()
	refusal, ok := errors.AsType[web.Refusal](err)
	if !ok {
		t.Fatalf("the error is %v, want a refusal with %q", err, texts)
	}
	for _, text := range texts {
		if !strings.Contains(string(refusal), text) {
			t.Errorf("no %q in %q", text, refusal)
		}
	}
}

func (o officeWork) wantState(t *testing.T, id int64, want planstore.State) *web.PlanData {
	t.Helper()
	p, err := o.Plan(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != want {
		t.Errorf("plan %d is %s, want %s", id, p.State, want)
	}
	return p
}

func TestApproveOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, office := newOffice(t)
		ctx := t.Context()
		p := office.wantState(t, 4, planstore.StateNeedsApproval)
		if p.Disables() != 22 || len(p.Report.Limits) == 0 || p.Report.Changes[0].Name == "" || p.Made != nil {
			t.Fatalf("the plan has %d disables: %+v", p.Disables(), p)
		}
		home, err := office.Home(ctx)
		if err != nil || len(home.Waiting) != 1 || home.Waiting[0].ID != 4 || home.Import == nil || home.Import.ID != 4 {
			t.Errorf("home: %+v, %v", home, err)
		}

		decision := web.Decision{Plan: 4, Approve: true, Person: "op@example.org", Reason: "checked", AccountsToTurnOff: 11}
		for _, wrong := range []int{11, -1, 0, 23} { // eleven is the number of students
			decision.AccountsToTurnOff = wrong
			refused(t, office.Decide(ctx, decision), "not the number that this plan turns off")
		}
		office.wantState(t, 4, planstore.StateNeedsApproval)
		if strings.Contains(s.auditLog(), "approve_plan") {
			t.Error("a refused approval is in the audit log as one")
		}

		// A run has the database.
		run, err := store.Open(ctx, s.db)
		if err != nil {
			t.Fatal(err)
		}
		decision.AccountsToTurnOff = 22
		start := time.Now()
		if err := office.Decide(ctx, decision); !errors.Is(err, web.ErrBusy) || time.Since(start) < lockWait {
			t.Errorf("after %s: %v", time.Since(start), err)
		}
		go func() {
			time.Sleep(10 * time.Second)
			_ = run.Close()
		}()
		if err := office.Decide(ctx, decision); err != nil {
			t.Fatal(err)
		}
		p = office.wantState(t, 4, planstore.StateApproved)
		if p.ApprovedBy != "op@example.org" || p.ApprovalReason != "checked" || p.ApprovedAt.Location().String() == "UTC" {
			t.Errorf("approved by %q: %q, at %s", p.ApprovedBy, p.ApprovalReason, p.ApprovedAt)
		}
		if n := strings.Count(s.auditLog(), "approve_plan"); n != 2 {
			t.Errorf("%d events for the approval, want 2", n)
		}
		refused(t, office.Decide(ctx, decision), "its state has changed")

		s.applyPlan(0, "4")
		p = office.wantState(t, 4, planstore.StateApplied)
		if len(p.Made) != p.Changes || slices.Contains(p.Made, false) || s.enabled("000200") {
			t.Errorf("made: %v", p.Made)
		}
		refused(t, office.Decide(ctx, web.Decision{Plan: 4, Person: "op@example.org"}), "was not rejected")
		if err := office.Decide(ctx, web.Decision{Plan: 99, Person: "op@example.org"}); !errors.Is(err, store.ErrNoPlan) {
			t.Error(err)
		}
	})
}

// The page showed a plan that waits, and then something ended it.
func TestExpiredPlanIsNotApproved(t *testing.T) {
	for name, test := range map[string]struct {
		expire func(*school)
		want   string
	}{
		"too old":            {func(*school) { time.Sleep(planstore.Lifetime + time.Minute) }, "24 hours"},
		"a newer import":     {func(s *school) { s.export(); s.command(runImportOnly, 0) }, "import"},
		"changed settings":   {func(s *school) { s.setLifecycle("inactive_disable_after: 1d"); s.addDashboard() }, "settings"},
		"a newer plan":       {func(s *school) { s.rows["000200"] = active; s.export(); s.plan(10, "create") }, "plan 5 replaced it"},
		"edited in database": {func(s *school) { s.edit("UPDATE plan_changes SET reason = 'x' WHERE plan_id = 4 AND position = 1") }, "changed in the database"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, office := newOffice(t)
				office.wantState(t, 4, planstore.StateNeedsApproval)
				before := readFile(t, s.directory)
				test.expire(s)
				err := office.Decide(t.Context(), web.Decision{Plan: 4, Approve: true, Person: "op@example.org", Reason: "checked", AccountsToTurnOff: 22})
				refused(t, err, test.want, "Make a new plan on the home page")
				t.Log(err)
				if strings.Contains(s.auditLog(), "approve_plan") || readFile(t, s.directory) != before {
					t.Error("something was approved or changed")
				}
				if name == "edited in database" {
					_, err := office.Plan(t.Context(), 4)
					refused(t, err, test.want)
					return
				}
				office.wantState(t, 4, planstore.StateExpired)
			})
		})
	}
}

func TestHoldsOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, work, _ := newDesk(t)
		office, ctx := officeWork{files: work.files}, t.Context()
		s.setLifecycle("inactive_disable_after: 30d")
		s.addDashboard()
		s.rows["000001"] = "2,Ada,,Byron,9,300,2027-02-20,T1"
		s.export()
		s.plan(0, "create") // nothing to change yet

		pending, err := office.Pending(ctx)
		if err != nil || len(pending) == 0 || !slices.ContainsFunc(pending, func(p web.PendingRow) bool {
			return p.Number == "000001" && p.Name != "" && p.School == "300" && p.Due != "" && p.HoldUntil == ""
		}) {
			t.Fatalf("pending: %+v, %v", pending, err)
		}
		form := web.HoldForm{Person: "op@example.org", Number: "000001", Until: "2027-06-01", Reason: "summer"}
		for until, want := range map[string]string{"2027-02-01": "between today", "June": "must be a date", "2029-01-01": "a year from now"} {
			form.Until = until
			refused(t, office.AddHold(ctx, form), want)
		}
		form.Until, form.Number = "2027-06-01", "nobody"
		refused(t, office.AddHold(ctx, form), "ever imported")
		form.Number = "000001"
		if err := office.AddHold(ctx, form); err != nil {
			t.Fatal(err)
		}
		refused(t, office.AddHold(ctx, form), "already has a hold")
		holds, err := office.Holds(ctx)
		if err != nil || len(holds.Holds) != 1 || holds.Holds[0].Person != "op@example.org" || holds.Holds[0].Until != "2027-06-01" || holds.Holds[0].Name == "" || holds.Earliest != "2027-03-01" || holds.Latest != "2028-03-01" {
			t.Errorf("holds: %+v, %v", holds, err)
		}
		if pending, err = office.Pending(ctx); err != nil || pending[0].HoldUntil != "2027-06-01" {
			t.Errorf("pending: %+v, %v", pending, err)
		}
		if err := office.EndHold(ctx, form); err != nil {
			t.Fatal(err)
		}
		refused(t, office.EndHold(ctx, form), "no hold any more")
		if log := s.auditLog(); strings.Count(log, "add_hold") != 2 || strings.Count(log, "remove_hold") != 2 || !strings.Contains(log, "op@example.org") {
			t.Errorf("the audit log:\n%s", log)
		}

		// The audit page has the same events, newest first and in local time.
		found, err := office.Audit(ctx, web.AuditForm{Number: "000001", From: "2027-03-01", To: "2027-03-01"})
		if err != nil || len(found.Events) < 4 || found.Events[0].Kind != "remove_hold" || found.Events[0].Time.Format(time.DateOnly) != "2027-03-01" {
			t.Errorf("audit: %+v, %v", found, err)
		}
		if found, err = office.Audit(ctx, web.AuditForm{To: "2027-02-28"}); err != nil || len(found.Events) != 0 {
			t.Errorf("events before the first one: %+v, %v", found, err)
		}
		if found, err = office.Audit(ctx, web.AuditForm{Before: 3}); err != nil || len(found.Events) != 2 || found.More {
			t.Errorf("the events before number 3: %+v, %v", found, err)
		}
	})
}

func TestTargetsOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, work, _ := newDesk(t)
		office, ctx := officeWork{files: work.files}, t.Context()
		data, err := office.Targets(ctx)
		if err != nil || len(data.Targets) != 2 || !data.Targets[0].On || !data.Targets[1].On || data.AutoApply {
			t.Fatalf("targets: %+v, %v", data, err)
		}
		google := data.Targets[1]
		if err := office.SwitchTarget(ctx, "boss@example.org", "google", google.Name, false); err != nil {
			t.Fatal(err)
		}
		refused(t, office.SwitchTarget(ctx, "boss@example.org", "google", "google: another.example", true), "another directory")
		refused(t, office.SwitchTarget(ctx, "boss@example.org", "entra", "entra", true), "no such target")
		if data, err = office.Targets(ctx); err != nil || data.Targets[1].On {
			t.Errorf("google is still on: %+v, %v", data, err)
		}
		if err := office.SwitchTarget(ctx, "boss@example.org", "google", google.Name, true); err != nil {
			t.Fatal(err)
		}
		if data, err = office.Targets(ctx); err != nil || !data.Targets[1].On || data.Targets[1].By != "boss@example.org" {
			t.Errorf("google is off: %+v, %v", data, err)
		}
		if log := s.auditLog(); strings.Count(log, "boss@example.org") != 4 {
			t.Errorf("the audit log:\n%s", log)
		}
	})
}

// A run that has nothing to change still leaves what it could not decide.
func TestReviewItemsOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		office := officeWork{files: serviceFiles{s.settings, s.db, filepath.Join(s.folder, "secrets")}}
		s.start()
		s.editRow("000001", ",true,", ",false,") // staff turned it off
		s.export()
		s.plan(0, "create")
		data, err := office.Review(t.Context())
		if err != nil || len(data.Items) != 1 || data.Items[0].Number != "000001" || data.Items[0].Name == "" || !data.At.Equal(time.Now()) {
			t.Fatalf("review: %+v, %v", data, err)
		}
		home, err := office.Home(t.Context())
		if err != nil || !slices.ContainsFunc(home.Warnings, func(w web.Warning) bool { return w.Link == "/review" }) {
			t.Errorf("home: %+v, %v", home, err)
		}
	})
}

func TestRolloverOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		office, ctx := officeWork{files: serviceFiles{s.settings, s.db, filepath.Join(s.folder, "secrets")}}, t.Context()
		s.start()
		data, err := office.Rollover(ctx)
		if err != nil || data.Year != 2026 || data.Plan != nil || len(data.Text) < 3 {
			t.Fatalf("rollover: %+v, %v", data, err)
		}
		s.moveUp()
		s.rows["000002"] = active // retained
		s.settle(time.July, 10)
		if data, err = office.Rollover(ctx); err != nil || data.Year != 2027 || !data.NeedsHelp {
			t.Fatalf("rollover: %+v, %v", data, err)
		}
		s.roll(11, []string{"preview"})
		var id int64
		if _, err := fmt.Sscan(s.lastPlan(), &id); err != nil {
			t.Fatal(err)
		}
		data, err = office.Rollover(ctx)
		if err != nil || data.Plan == nil || data.Plan.ID != id || len(data.Exceptions) != 2 || data.Exceptions[0].Number != "000002" {
			t.Fatalf("rollover: %+v, %v", data, err)
		}
		if err := office.Decide(ctx, web.Decision{Plan: id, Approve: true, Person: "op@example.org", Reason: "July", AccountsToTurnOff: -1}); err != nil {
			t.Fatal(err)
		}
		s.roll(0, []string{"apply", fmt.Sprint(id)})
	})
}

// Nothing was ever imported, and there is no audit key.
func TestOfficeBeforeTheFirstImport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		office, ctx := officeWork{files: serviceFiles{s.settings, s.db, filepath.Join(s.folder, "secrets")}}, t.Context()
		db, err := store.Open(ctx, s.db)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		_, homeErr := office.Home(ctx)
		_, plansErr := office.Plans(ctx)
		_, pendingErr := office.Pending(ctx)
		_, holdsErr := office.Holds(ctx)
		_, reviewErr := office.Review(ctx)
		_, rolloverErr := office.Rollover(ctx)
		_, auditErr := office.Audit(ctx, web.AuditForm{})
		_, targetsErr := office.Targets(ctx)
		if err := errors.Join(homeErr, plansErr, pendingErr, holdsErr, reviewErr, rolloverErr, auditErr, targetsErr); err != nil {
			t.Error(err)
		}
	})
}

// The dashboard's log must not have the name of a student.
func TestOfficeErrorsHideNames(t *testing.T) {
	err := officeError("plan show 2", errors.New("CN=Ada Byron already exists"))
	if text := err.Error(); strings.Contains(text, "Byron") || !strings.Contains(text, `run "enrollwright plan show 2"`) {
		t.Error(text)
	}
}

// signedIn returns a browser of an admin who used an emergency link.
func signedIn(t *testing.T, files serviceFiles) func(method, path string, form url.Values) (status int, text string) {
	t.Helper()
	return signedInTo(t, files, nil)
}

// signedInTo is signedIn for a service that carries out runs. What it returns can be
// used by several goroutines.
func signedInTo(t *testing.T, files serviceFiles, runs *scheduler) func(method, path string, form url.Values) (status int, text string) {
	t.Helper()
	settings, err := config.Load(files.settings)
	if err != nil {
		t.Fatal(err)
	}
	options := dashboardOptions(files, settings.Dashboard, runs, log.New(t.Output(), "", 0))
	options.SourceURL = "https://example.org/source"
	dashboard, err := web.New(options)
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	send := func(method, path string, form url.Values) (int, string) {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(form.Encode()))
		r.Host = "enrollwright.example.org"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://enrollwright.example.org")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		dashboard.ServeHTTP(w, r)
		if c := w.Result().Cookies(); len(c) > 0 {
			cookie = c[0]
		}
		if to := w.Header().Get("Location"); to != "" {
			return w.Code, to
		}
		return w.Code, html.UnescapeString(w.Body.String())
	}
	var link bytes.Buffer
	if err := localLogin(t.Context(), files, settings, &link, io.Discard); err != nil {
		t.Fatal(err)
	}
	token := regexp.MustCompile(`token=(\S+)`).FindStringSubmatch(link.String())[1]
	if status, text := send("POST", "/local-login", url.Values{"token": {token}}); status != http.StatusSeeOther {
		t.Fatalf("not signed in: status %d\n%s", status, text)
	}
	return send
}

// Every page works with a real database, and a form that was open too long is refused.
func TestOfficePagesWithRealData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, office := newOffice(t)
		send := signedIn(t, office.files)
		for path, want := range map[string]string{
			"/": "Plan 4", "/plans": "Needs approval", "/plans/4": "Byron", "/plans/4/review": "Review items of plan 4", "/pending": "Pending disables",
			"/holds": "Add a hold", "/review": "Review items", "/rollover": "Rollover of 2026", "/audit": "Add group", "/targets": "Turn off google",
		} {
			if status, text := send("GET", path, nil); status != http.StatusOK || !strings.Contains(text, want) {
				t.Errorf("%s: status %d, and no %q in\n%s", path, status, want, text)
			}
		}
		// A plan lasts longer than a sign-in is good for without a new check, so
		// it expires here while the page is open for only a few minutes.
		p := office.wantState(t, 4, planstore.StateNeedsApproval)
		time.Sleep(time.Until(p.Expires().Add(-5 * time.Minute)))
		send = signedIn(t, office.files)
		if _, text := send("GET", "/plans/4", nil); !strings.Contains(text, "/plans/4/approve") {
			t.Fatalf("no form:\n%s", text)
		}
		time.Sleep(6 * time.Minute)
		status, text := send("POST", "/plans/4/approve", url.Values{"reason": {"checked"}, "accounts": {"22"}})
		if status != http.StatusConflict || !strings.Contains(text, "was not approved, because it has expired: it is more than 24 hours old") || strings.Contains(text, `action="/plans/4/approve"`) {
			t.Errorf("status %d:\n%s", status, text)
		}
		office.wantState(t, 4, planstore.StateExpired)
	})
}

// A plan opens in less than two seconds. "make test" gives this 11,000 students and
// so more than 10,000 changes, without the race detector, which makes it ten times
// as slow. Without the variable there are 1,000.
func TestLargePlanOpensQuickly(t *testing.T) {
	size := 1000
	if text := os.Getenv("ENROLLWRIGHT_TEST_STUDENTS"); text != "" {
		var err error
		if size, err = strconv.Atoi(text); err != nil {
			t.Fatal(err)
		}
	}
	students, err := devdata.Students(size, 1)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := devdata.Export(students, devdata.FormatPowerSchool, devdata.FaultNone)
	if err != nil {
		t.Fatal(err)
	}
	d := newDistrict(t, "empty.csv") // outside the bubble, so that the files stay
	write(t, d.settings, readFile(t, d.settings)+deskSettings)
	write(t, d.export, string(exported[0].Data))
	synctest.Test(t, func(t *testing.T) {
		d.t = t
		sleepUntil(2027, time.March, 1)
		d.plan(11, "create", "--create-db")
	})
	// Time is real from here on.
	files := serviceFiles{d.settings, d.db, filepath.Join(d.folder, "secrets")}
	send := signedIn(t, files)
	for _, path := range []string{"/plans/1", "/plans/1?change=create&page=50", "/plans/1/review"} {
		start := time.Now()
		status, text := send("GET", path, nil)
		took := time.Since(start)
		t.Logf("%s took %s", path, took)
		if status != http.StatusOK || took > 2*time.Second {
			t.Errorf("%s: status %d after %s", path, status, took)
		}
		if path != "/plans/1" {
			continue
		}
		m := regexp.MustCompile(`<dt>Changes</dt><dd>(\d+)`).FindStringSubmatch(text)
		if m == nil {
			t.Fatal("the page does not say how many changes there are")
		}
		t.Logf("%s changes", m[1])
		if n, err := strconv.Atoi(m[1]); err != nil || n < size*9/10 {
			t.Errorf("%d changes for %d students, %v", n, size, err)
		}
	}
}
