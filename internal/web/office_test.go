// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// script is in every text that comes from the SIS or a person.
const script = `<script>alert('x')</script>`

// fakeOffice has something on every page, and remembers what it was asked to do.
type fakeOffice struct {
	err          error // of everything that changes something
	readErr      error
	state        planstore.State // of plan 7; the zero value means that it needs approval
	changes      int             // of plan 7, besides the two that turn accounts off
	asked        []string
	audits       []AuditForm
	on           bool
	ended        bool
	going        int64 // the run that is going, or zero
	newPasswords bool  // from run 3
}

var (
	testDay     = time.Date(2027, 7, 1, 8, 30, 0, 0, time.UTC)
	testStudent = preview.Student{Number: "000123", Name: "Li, " + script, School: "S1" + script}
)

func (o *fakeOffice) plan() planstore.Plan {
	p := planstore.Plan{ID: 7, State: o.state, CreatedAt: testDay, CreatedBy: "service" + script, ImportID: 1, Changes: o.changes + 2}
	if p.State == "" {
		p.State = planstore.StateNeedsApproval
	}
	return p
}

func (o *fakeOffice) Home(context.Context) (*HomeData, error) {
	return &HomeData{
		Import:  &store.Import{ID: 1, Source: "students" + script, ImportedAt: testDay, StudentCount: 12, ActiveCount: 11},
		Run:     &RunRow{ServiceRun: store.ServiceRun{ID: 1, Reason: store.RunSchedule, StartedAt: testDay, Outcome: store.RunRejected, Detail: "line 3" + script, PlanID: 7}},
		Now:     o.now(),
		Waiting: []planstore.Plan{o.plan()}, Open: []planstore.Plan{{ID: 6, State: planstore.StateReady, CreatedAt: testDay, Changes: 1}},
		Warnings: []Warning{{"The last run rejected the export.", "/review", "Look"}},
	}, o.readErr
}

func (o *fakeOffice) Plans(context.Context) ([]planstore.Listed, error) {
	return []planstore.Listed{{Plan: o.plan()}, {Plan: planstore.Plan{ID: 5}, Problem: planstore.ErrEdited}}, o.readErr
}

func (o *fakeOffice) Plan(_ context.Context, id int64) (*PlanData, error) {
	switch {
	case o.readErr != nil:
		return nil, o.readErr
	case id == 5:
		return nil, Refusal("Plan 5 can't be shown")
	case id != 7:
		return nil, store.ErrNoPlan
	}
	data := &PlanData{Plan: o.plan(), Now: o.now(), Report: preview.Report{
		Import:  preview.ImportReport{Source: "students" + script, At: testDay},
		Limits:  []preview.LimitReport{{Target: "google", Kind: core.ChangeDisable, Accounts: 2, ActiveAccounts: 10, Detail: "2 of 10 accounts would be turned off"}},
		Summary: []preview.Count{{Target: "google", School: testStudent.School, Kind: core.ChangeDisable, Count: 1}},
		Review:  o.review("missing_group"),
	}}
	off := func(target, school string) preview.ChangeReport {
		s := testStudent
		s.School = school
		return preview.ChangeReport{Target: target, Kind: core.ChangeDisable, Student: s, Fields: []string{"enabled"},
			Before: map[string]string{"enabled": "true"}, After: map[string]string{"enabled": "false"}, Reason: "left" + script}
	}
	data.Report.Changes = []preview.ChangeReport{off("google", testStudent.School), off("active_directory", "S2")}
	for i := range o.changes {
		data.Report.Changes = append(data.Report.Changes, preview.ChangeReport{Target: "google", Kind: core.ChangeCreate,
			Student: preview.Student{Number: fmt.Sprintf("%06d", i+1000), Name: fmt.Sprintf("Student %d", i), School: "S3"}, Reason: "new"})
	}
	if o.state == planstore.StatePartial {
		data.Made = make([]bool, len(data.Report.Changes))
		data.Made[0] = true
	}
	return data, nil
}

func (o *fakeOffice) review(kind string) []preview.ReviewReport {
	return []preview.ReviewReport{{Kind: rules.ReviewKind(kind), Student: testStudent, Detail: "the group" + script}}
}

func (o *fakeOffice) do(format string, args ...any) error {
	o.asked = append(o.asked, fmt.Sprintf(format, args...))
	return o.err
}

func (o *fakeOffice) Decide(_ context.Context, d Decision) error {
	if o.err == nil {
		o.state = planstore.StateApproved
	}
	return o.do("%d approve=%t by %s: %s (%d)", d.Plan, d.Approve, d.Person, d.Reason, d.AccountsToTurnOff)
}

func (o *fakeOffice) Pending(context.Context) ([]PendingRow, error) {
	other := testStudent
	other.Number, other.School = "000124", "S2"
	return []PendingRow{
		{WaitReport: preview.WaitReport{Student: testStudent, Due: "2027-08-03", Reason: "left" + script}},
		{WaitReport: preview.WaitReport{Student: other, Reason: "left"}, HoldUntil: "2027-08-15"},
	}, o.readErr
}

func (o *fakeOffice) Holds(context.Context) (*HoldsData, error) {
	data := &HoldsData{Earliest: "2027-07-01", Latest: "2028-07-01"}
	if !o.ended {
		data.Holds = []HoldRow{{Student: testStudent, Until: "2027-08-15", Reason: "summer" + script, Person: "op" + script, At: testDay, Off: true}}
	}
	return data, o.readErr
}

func (o *fakeOffice) AddHold(_ context.Context, f HoldForm) error {
	return o.do("hold %s through %s by %s: %s", f.Number, f.Until, f.Person, f.Reason)
}

func (o *fakeOffice) EndHold(_ context.Context, f HoldForm) error {
	return o.do("end %s by %s: %s", f.Number, f.Person, f.Reason)
}

func (o *fakeOffice) Review(context.Context) (*ReviewData, error) {
	return &ReviewData{testDay, o.review("missing_group")}, o.readErr
}

func (o *fakeOffice) Rollover(context.Context) (*RolloverData, error) {
	p := o.plan()
	return &RolloverData{Year: 2027, Text: []string{"The window is open."}, NeedsHelp: true, Plan: &p, Exceptions: o.review("rollover_retained"),
		Now: o.now(), CanPreview: true, CanFinish: true, ResetGrades: "9,10", WantsPasswords: true, NotMoved: "the SIS has not moved" + script, SchoolYear: 2028}, o.readErr
}

func (o *fakeOffice) FinishRollover(_ context.Context, person, reason string) error {
	return o.do("finish by %s: %s", person, reason)
}

func (o *fakeOffice) now() RunsNow { return RunsNow{Newest: 3, Going: o.going} }

func (o *fakeOffice) run() RunRow {
	r := RunRow{store.ServiceRun{ID: 3, Reason: store.RunPerson, Person: "op" + script, Job: store.JobApply, StartedAt: testDay, PlanID: 7}, o.going == 3}
	if !r.Going {
		r.Outcome, r.Detail, r.FinishedAt = store.RunPartial, "Plan 7: 1 of 2"+script+"\nSecond line", testDay
	}
	return r
}

func (o *fakeOffice) Runs(context.Context) ([]RunRow, error) {
	return []RunRow{o.run(), {ServiceRun: store.ServiceRun{ID: 2, Reason: store.RunSchedule, StartedAt: testDay}}}, o.readErr
}

func (o *fakeOffice) Run(_ context.Context, id int64) (*RunData, error) {
	switch {
	case o.readErr != nil:
		return nil, o.readErr
	case id != 3:
		return nil, ErrNoRun
	}
	data := &RunData{RunRow: o.run(), Now: o.now(), Made: 1, Total: 2, NewPasswords: o.newPasswords}
	if !data.Going {
		data.PlanState = planstore.StatePartial
		data.Skips = []SkipRow{{testStudent, store.RunSkip{StudentNumber: testStudent.Number, Target: "google", Kind: "disable", Reason: "the directory reported an error" + script, Changes: 3}}}
	}
	return data, nil
}

func (o *fakeOffice) StartRun(_ context.Context, f RunForm) (StartedRun, error) {
	if err := o.do("%s %d by %s after %d, grades %v, year %d", f.Job, f.Plan, f.Person, f.Newest, f.ResetGrades, f.SchoolYear); err != nil {
		return StartedRun{}, err
	}
	started := StartedRun{ID: 3, New: o.going == 0}
	o.going = 3
	return started, nil
}

func (o *fakeOffice) StopRun(_ context.Context, person string, id int64) error {
	return o.do("stop %d by %s", id, person)
}

func (o *fakeOffice) Audit(_ context.Context, form AuditForm) (*AuditData, error) {
	o.audits = append(o.audits, form)
	return &AuditData{More: true, Events: []AuditRow{{
		AuditEvent: store.AuditEvent{ID: 42, Kind: "disable", Result: "ok", StudentNumber: "000123" + script, Target: "google", Reason: "left" + script, Person: "op" + script, PlanID: 7},
		Time:       testDay, Details: []string{"enabled: true -> false", "placement: " + script},
	}}}, o.readErr
}

func (o *fakeOffice) Targets(context.Context) (*TargetsData, error) {
	return &TargetsData{AutoApply: true, Targets: []TargetRow{
		{Target: "google", Name: "google: example.org" + script, On: o.on, By: "root" + script, At: testDay},
		{Target: "active_directory", Name: "ad: dc1", On: true, By: "root", At: testDay},
	}}, o.readErr
}

func (o *fakeOffice) SwitchTarget(_ context.Context, person string, target config.Target, name string, on bool) error {
	return o.do("%s %s on=%t by %s", target, name, on, person)
}

// newOfficeSite has a browser that is signed in with a role.
func newOfficeSite(t *testing.T, role config.Role) *site {
	t.Helper()
	b := newSite(t, config.SignInGoogle)
	b.roles = map[config.Role][]string{role: {"tech@example.org"}}
	b.signIn()
	return b
}

var officePages = []string{"/", "/plans", "/plans/7", "/plans/7/review", "/pending", "/holds", "/holds/end?student=000123", "/review", "/rollover", "/audit", "/targets", "/runs", "/runs/3", "/runs/3/now", "/sheets"}

func TestTextIsEscaped(t *testing.T) {
	b := newOfficeSite(t, config.RoleAdmin)
	pages := append([]string{"/passwords?q=" + url.QueryEscape(script), "/holds?student=" + url.QueryEscape(script), "/audit?student=" + url.QueryEscape(script), "/plans/7?school=" + url.QueryEscape(script)}, officePages...)
	for _, path := range pages {
		res := b.get(path)
		text := body(t, res)
		if res.StatusCode != http.StatusOK || strings.Contains(text, "<script>") || strings.Contains(text, "alert('x')") {
			t.Errorf("%s: status %d, or the text of a student is not escaped:\n%s", path, res.StatusCode, text)
		}
		if !strings.HasPrefix(path, "/passwords") && !strings.Contains(text, "&lt;script&gt;") {
			t.Errorf("%s does not show the text", path)
		}
	}
	// What a person typed comes back too.
	b.office.err = Refusal("no " + script)
	for path, form := range map[string]url.Values{
		"/plans/7/approve": {"reason": {script}, "accounts": {script}},
		"/holds/add":       {"student": {script}, "until": {script}, "reason": {script}},
		"/holds/end":       {"student": {"000123"}, "reason": {script}},
	} {
		if text := body(t, b.send("POST", path, form)); strings.Contains(text, "<script>") || !strings.Contains(text, "&lt;script&gt;") {
			t.Errorf("%s:\n%s", path, text)
		}
	}
}

// forms returns the addresses that a page has forms for, apart from signing out.
func forms(text string) string {
	var found []string
	for _, m := range regexp.MustCompile(`method="post" action="([^"]+)"`).FindAllStringSubmatch(text, -1) {
		if m[1] != "/sign-out" {
			found = append(found, m[1])
		}
	}
	return strings.Join(found, " ")
}

func TestPagesOfficeForEachRole(t *testing.T) {
	for role, want := range map[config.Role]map[string]string{
		config.RoleViewer:   {},
		config.RoleOperator: {"/": "/plans/new", "/rollover": "/rollover/preview /rollover/finish", "/runs/3": "/plans/7/apply", "/runs/3/now": "/plans/7/apply", "/plans/7": "/plans/7/approve /plans/7/reject", "/holds": "/holds/add", "/holds/end?student=000123": "/holds/end"},
		config.RoleAdmin: {"/": "/plans/new", "/rollover": "/rollover/preview /rollover/finish", "/runs/3": "/plans/7/apply", "/runs/3/now": "/plans/7/apply", "/plans/7": "/plans/7/approve /plans/7/reject", "/holds": "/holds/add", "/holds/end?student=000123": "/holds/end",
			"/targets": "/targets/switch /targets/switch", "/sheets": "/sheets/open /sheets/open"},
	} {
		b := newOfficeSite(t, role)
		for _, path := range officePages {
			if path == "/holds/end?student=000123" && role == config.RoleViewer || path == "/sheets" && role != config.RoleAdmin {
				b.wantStatus(b.get(path), http.StatusForbidden)
				continue
			}
			res := b.get(path)
			text := body(t, res)
			if got := forms(text); res.StatusCode != http.StatusOK || got != want[path] {
				t.Errorf("%s as %s: status %d, forms %q, want %q", path, role, res.StatusCode, got, want[path])
			}
			if strings.Contains(text, "ZgotmplZ") || strings.Contains(text, "%!") {
				t.Errorf("%s has a broken value:\n%s", path, text)
			}
			if role == config.RoleViewer && strings.Contains(text, `href="/holds/end`) {
				t.Errorf("%s offers a viewer to end a hold", path)
			}
		}
	}
	b := newOfficeSite(t, config.RoleAdmin)
	b.roles, b.helpDesk = nil, []config.HelpDesk{{Member: "tech@example.org", Schools: []string{"100"}}}
	if text := body(t, b.get("/passwords")); strings.Contains(text, `href="/plans"`) || !strings.Contains(text, `href="/passwords"`) || !strings.Contains(text, `href="/sheets"`) {
		t.Errorf("the menu for the help desk:\n%s", text)
	}
}

func TestDecide(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	send := func(status int, word string, form url.Values, texts ...string) {
		t.Helper()
		b.wantText(b.send("POST", "/plans/7/"+word, form), status, texts...)
	}
	send(http.StatusBadRequest, "approve", url.Values{"accounts": {"2"}}, "Give a reason")
	send(http.StatusBadRequest, "approve", url.Values{"reason": {strings.Repeat("a", 501)}, "accounts": {"2"}}, "too long")
	send(http.StatusBadRequest, "reject", url.Values{"reason": {strings.Repeat("a", 501)}}, "too long")
	if len(b.office.asked) > 0 {
		t.Errorf("asked for %q", b.office.asked)
	}

	b.office.err = Refusal("Plan 7 was not approved, because it has expired: a newer import replaced it.")
	send(http.StatusConflict, "approve", url.Values{"reason": {"checked"}, "accounts": {"2"}}, "because it has expired: a newer import", `value="checked"`)
	b.office.err = ErrBusy
	send(http.StatusServiceUnavailable, "approve", url.Values{"reason": {"checked"}, "accounts": {"two"}}, "A run is in progress, so nothing was changed")
	b.office.err = errors.New("disk is full")
	send(http.StatusServiceUnavailable, "reject", nil, "may not be saved")
	if !strings.Contains(b.log.String(), "disk is full") {
		t.Errorf("the log is %q", b.log.String())
	}
	b.office.err = nil
	b.wantRedirect(b.send("POST", "/plans/7/approve", url.Values{"reason": {" checked\nwith the  school "}, "accounts": {" 2 "}}), "/plans/7?done=approved")
	b.wantRedirect(b.send("POST", "/plans/7/reject", nil), "/plans/7?done=rejected")
	want := []string{
		"7 approve=true by Tech@example.org: checked (2)", "7 approve=true by Tech@example.org: checked (-1)", "7 approve=false by Tech@example.org:  (-1)",
		"7 approve=true by Tech@example.org: checked with the school (2)", "7 approve=false by Tech@example.org:  (-1)",
	}
	if got := strings.Join(b.office.asked, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("asked for\n%s", got)
	}

	text := body(t, b.get("/plans/7?done=approved"))
	if !strings.Contains(text, "The plan is approved.") || !strings.Contains(text, "Apply this plan") || strings.Contains(text, "/plans/7/approve") {
		t.Errorf("the approved plan:\n%s", text)
	}
	b.office.state = planstore.StatePartial
	if text := body(t, b.get("/plans/7")); forms(text) != "/plans/7/apply" || !strings.Contains(text, "Go on with this plan") || !strings.Contains(text, "1 of them made") || strings.Count(text, "<td>Yes</td>") != 1 {
		t.Errorf("the plan that started:\n%s", text)
	}
	b.wantText(b.get("/plans/9"), http.StatusNotFound, "There is no such plan")
	b.wantText(b.get("/plans/x"), http.StatusNotFound, "There is no such plan")
	b.wantText(b.get("/plans/5"), http.StatusConflict, "Plan 5 can't be shown")
}

// The first page of a plan has the summary and the limits, and the list has filters.
func TestPlanPage(t *testing.T) {
	b := newOfficeSite(t, config.RoleViewer)
	b.office.changes = 250
	rows := func(path string) (numbers []string, text string) {
		t.Helper()
		text = html.UnescapeString(body(t, b.get(path)))
		for _, m := range regexp.MustCompile(`<tr><td class="number">(\d+)</td>`).FindAllStringSubmatch(text, -1) {
			numbers = append(numbers, m[1])
		}
		return numbers, text
	}
	first, text := rows("/plans/7")
	limit, summary, changes := strings.Index(text, "Over a limit"), strings.Index(text, "<h2>Summary"), strings.Index(text, "<h2>Changes")
	if len(first) != 100 || limit < 0 || limit > summary || summary > changes {
		t.Errorf("%d rows; limits at %d, summary at %d, changes at %d", len(first), limit, summary, changes)
	}
	if !strings.Contains(text, "1 to 100 of 252 rows") || !strings.Contains(text, `href="/plans/7?page=2"`) {
		t.Errorf("no second page:\n%s", text)
	}
	if last, _ := rows("/plans/7?page=3"); len(last) != 52 || last[0] != "201" {
		t.Errorf("the last page has %q", last)
	}
	if last, _ := rows("/plans/7?page=99"); len(last) != 52 {
		t.Errorf("a page after the last one has %q", last)
	}
	for query, want := range map[string]string{
		"change=disable": "1 2", "target=active_directory": "2", "school=S2": "2", "school=S2&target=google": "", "change=disable&target=google": "1", "school=gone": "",
	} {
		if got, text := rows("/plans/7?" + query); strings.Join(got, " ") != want || want == "" && !strings.Contains(text, "Nothing fits") {
			t.Errorf("%s shows %q, want %q", query, got, want)
		}
	}
	if _, text := rows("/plans/7?change=create"); !strings.Contains(text, `href="/plans/7?change=create&page=2"`) || !strings.Contains(text, `<option value="create" selected>Create`) {
		t.Errorf("the filter is lost:\n%s", text)
	}
}

func TestHoldForms(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	good := url.Values{"student": {" 000123 "}, "until": {"2027-08-15"}, "reason": {"summer school"}}
	for _, missing := range []string{"student", "until", "reason"} {
		form := url.Values{}
		for k, v := range good {
			if k != missing {
				form[k] = v
			}
		}
		b.wantText(b.send("POST", "/holds/add", form), http.StatusBadRequest, "Nothing was changed.")
	}
	b.office.err = Refusal("This student already has a hold.")
	b.wantText(b.send("POST", "/holds/add", good), http.StatusConflict, "already has a hold", `value="000123"`, `value="2027-08-15"`, `value="summer school"`)
	b.office.err = nil
	b.wantRedirect(b.send("POST", "/holds/add", good), "/holds?done=held")
	b.wantText(b.send("POST", "/holds/end", url.Values{"student": {"000123"}}), http.StatusBadRequest, "Give a reason.")
	b.wantRedirect(b.send("POST", "/holds/end", url.Values{"student": {"000123"}, "reason": {"back"}}), "/holds?done=ended")
	b.wantText(b.get("/holds/end?student=9"), http.StatusNotFound, "has no hold")
	want := "hold 000123 through 2027-08-15 by Tech@example.org: summer school"
	if got := strings.Join(b.office.asked, "\n"); got != want+"\n"+want+"\nend 000123 by Tech@example.org: back" {
		t.Errorf("asked for\n%s", got)
	}
}

func TestTargetForms(t *testing.T) {
	b := newOfficeSite(t, config.RoleAdmin)
	form := url.Values{"target": {"google"}, "name": {"google: example.org"}, "to": {"on"}}
	b.wantText(b.send("POST", "/targets/switch", form), http.StatusBadRequest, "tick the box")
	b.wantText(b.send("POST", "/targets/switch", url.Values{"target": {"google"}}), http.StatusBadRequest, "Choose on or off")
	if len(b.office.asked) > 0 {
		t.Errorf("asked for %q", b.office.asked)
	}
	form.Set("looked", "yes")
	b.wantRedirect(b.send("POST", "/targets/switch", form), "/targets?done=on")
	form = url.Values{"target": {"google"}, "name": {"google: example.org"}, "to": {"off"}}
	b.wantRedirect(b.send("POST", "/targets/switch", form), "/targets?done=off")
	if got := strings.Join(b.office.asked, "\n"); got != "google google: example.org on=true by Tech@example.org\ngoogle google: example.org on=false by Tech@example.org" {
		t.Errorf("asked for\n%s", got)
	}
}

func TestAuditPage(t *testing.T) {
	b := newOfficeSite(t, config.RoleViewer)
	b.wantText(b.get("/audit?student=+000123&from=2027-07-01&to=2027-07-02&before=90"), http.StatusOK,
		`href="/audit?before=42&from=2027-07-01&student=+000123&to=2027-07-02"`)
	if got := fmt.Sprint(b.office.audits); got != "[{000123 2027-07-01 2027-07-02 90}]" {
		t.Errorf("searched for %s", got)
	}
	b.wantText(b.get("/audit?from=yesterday"), http.StatusBadRequest, "A day must be a date")
	if len(b.office.audits) != 1 {
		t.Error("a wrong day was searched for")
	}
}

func TestOfficeCantRead(t *testing.T) {
	b := newOfficeSite(t, config.RoleAdmin)
	b.office.readErr = errors.New("the settings are broken")
	for _, path := range officePages {
		if path == "/sheets" { // not for the home page, which only adds a note
			b.sheets.readErr = b.office.readErr
		}
		res := b.get(path)
		if res.Header.Get("HX-Refresh") != "true" {
			t.Errorf("%s: htmx would show nothing", path)
		}
		b.wantText(res, http.StatusServiceUnavailable, "This can't be read now")
	}
	if got := strings.Count(b.log.String(), "the settings are broken"); got != len(officePages) {
		t.Errorf("%d lines in the log:\n%s", got, b.log.String())
	}
}

// A script can't follow a redirect to the sign-in provider.
func TestSignInDuringABackgroundRequest(t *testing.T) {
	b := newOfficeSite(t, config.RoleViewer)
	fromScript := func(r *http.Request) { r.Header.Set("HX-Request", "true") }
	b.time = b.time.Add(11 * time.Minute)
	res := b.send("GET", "/plans/7?school=S2", nil, fromScript)
	b.wantStatus(res, http.StatusNoContent)
	if got := res.Header.Get("HX-Redirect"); got != "/auth/start?silent=1&next=%2Fplans%2F7%3Fschool%3DS2" {
		t.Errorf("sent to %q", got)
	}
	clear(b.cookies)
	res = b.send("GET", "/plans/7", nil, fromScript)
	if got := res.Header.Get("HX-Redirect"); got != "/sign-in?next=%2Fplans%2F7" {
		t.Errorf("signed out, sent to %q", got)
	}
}
