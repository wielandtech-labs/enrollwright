// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
)

// fakeDesk has three students. Each reset gives another password, starting with
// secret-1.
type fakeDesk struct {
	mu      sync.Mutex
	resets  []string // the students
	who     helpdesk.Person
	change  func(*reset.Result) (*reset.Result, error)
	started chan struct{} // if set, gets a value when a reset starts
	finish  chan struct{} // if set, a reset waits for it
	limits  []helpdesk.Limit
	since   time.Time
}

var deskStudents = []core.Student{
	{StudentNumber: "0001", Status: core.StatusActive, First: "Mei", Last: "Li<script>", School: "100"},
	{StudentNumber: "0002", Status: core.StatusActive, First: "Mei", Last: "Okafor", School: "200"},
	{StudentNumber: "0003", Status: core.StatusInactive, First: "Mei", Last: "Stone", School: "100"},
}

func (d *fakeDesk) Search(_ context.Context, scope helpdesk.Scope, text string) (found []core.Student, more bool, err error) {
	for _, s := range deskStudents {
		if scope.Covers(s.School) && strings.Contains(s.First, text) {
			found = append(found, s)
		}
	}
	return found, false, nil
}

func (d *fakeDesk) Find(_ context.Context, scope helpdesk.Scope, number string) (core.Student, error) {
	for _, s := range deskStudents {
		if s.StudentNumber == number {
			if !scope.Covers(s.School) {
				return core.Student{}, helpdesk.ErrOtherSchool
			}
			return s, nil
		}
	}
	return core.Student{}, helpdesk.ErrNotFound
}

func (d *fakeDesk) Reset(ctx context.Context, who helpdesk.Person, number string) (*reset.Result, error) {
	if d.started != nil {
		d.started <- struct{}{}
	}
	if d.finish != nil {
		<-d.finish
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resets, d.who = append(d.resets, number), who
	student, _ := d.Find(ctx, helpdesk.Scope{All: true}, number)
	r := &reset.Result{Student: student, Password: core.NewSecret(fmt.Sprintf("secret-%d", len(d.resets))),
		Accounts: []reset.Account{{Target: config.TargetEntra, Username: "mli", Done: true}, {Target: config.TargetGoogle, Username: "mli", Done: true}}}
	if d.change != nil {
		return d.change(r)
	}
	return r, nil
}

func (d *fakeDesk) LimitsReached(_ context.Context, since time.Time) ([]helpdesk.Limit, error) {
	d.since = since
	return d.limits, nil
}

// newDeskSite is signed in as someone who may only reset passwords in school 100.
func newDeskSite(t *testing.T) *site {
	t.Helper()
	b := newSite(t, config.SignInGoogle)
	b.roles, b.helpDesk = nil, []config.HelpDesk{{Member: "tech@example.org", Schools: []string{"100"}}}
	b.wantRedirect(b.signIn(), "/")
	b.wantEvent(audit.ResultOK, "Tech@example.org", "signed in as helpdesk")
	return b
}

var ticketField = regexp.MustCompile(`name="ticket" value="([^"]+)"`)

// ticket opens the confirm page of a student.
func (b *site) ticket(number string) url.Values {
	b.t.Helper()
	text := body(b.t, b.send("POST", "/passwords/confirm", url.Values{"student": {number}}))
	m := ticketField.FindStringSubmatch(text)
	if m == nil {
		b.t.Fatalf("no form for %s:\n%s", number, text)
	}
	return url.Values{"ticket": {html.UnescapeString(m[1])}}
}

func (b *site) wantText(res *http.Response, status int, texts ...string) string {
	b.t.Helper()
	b.wantStatus(res, status)
	text := html.UnescapeString(body(b.t, res))
	for _, want := range texts {
		if !strings.Contains(text, want) {
			b.t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		b.t.Errorf("Cache-Control is %q", got)
	}
	return text
}

func TestHelpDeskResetsAPassword(t *testing.T) {
	b := newDeskSite(t)
	b.wantRedirect(b.get("/"), "/passwords")
	b.wantText(b.get("/passwords"), http.StatusOK, "these schools: 100.")

	res := b.send("POST", "/passwords", url.Values{"q": {" Mei "}})
	raw := body(t, res)
	if !strings.Contains(raw, "Li&lt;script&gt;, Mei") || strings.Contains(raw, "<script>") {
		t.Errorf("the name is missing or not escaped:\n%s", raw)
	}
	if strings.Contains(raw, "Okafor") || strings.Contains(raw, "0002") {
		t.Error("the search shows a student of another school")
	}
	if strings.Count(raw, `action="/passwords/confirm"`) != 1 || !strings.Contains(raw, "Not active") {
		t.Errorf("only the active student needs a button:\n%s", raw)
	}
	b.wantText(b.send("POST", "/passwords", url.Values{"q": {"Zed<b>"}}), http.StatusOK, "No student in your schools fits “Zed<b>”")
	b.wantText(b.send("POST", "/passwords", url.Values{"q": {" "}}), http.StatusOK, "Type a student number")
	if text := b.wantText(b.send("POST", "/passwords/confirm", url.Values{"student": {"0003"}}), http.StatusOK, "not active in the latest import"); ticketField.MatchString(text) {
		t.Error("an inactive student has a form")
	}

	form := b.ticket("0001")
	text := b.wantText(b.send("POST", "/passwords/reset", form), http.StatusOK, "New password", "secret-1", "0001",
		"Microsoft Entra, mli: has the new password", "Google, mli: has the new password")
	if strings.Contains(text, "differ") || strings.Contains(text, "choose another") {
		t.Errorf("unexpected warning:\n%s", text)
	}
	if want := (helpdesk.Person{Name: "Tech@example.org", ID: "Google sub-1", Scope: helpdesk.Scope{Schools: []string{"100"}}}); fmt.Sprint(b.desk.who) != fmt.Sprint(want) {
		t.Errorf("the reset was by %+v, want %+v", b.desk.who, want)
	}

	// Refreshing sends the form again. Loading the address again is a GET.
	for range 2 {
		if text := b.wantText(b.send("POST", "/passwords/reset", form), http.StatusConflict, "never shown twice"); strings.Contains(text, "secret-") {
			t.Error("the password was shown twice")
		}
	}
	for _, path := range []string{"/passwords/reset", "/passwords/confirm", "/passwords"} {
		if text := b.wantText(b.get(path), http.StatusOK); strings.Contains(text, "secret-") {
			t.Errorf("%s shows the password", path)
		}
	}
	if len(b.desk.resets) != 1 || len(b.tickets.all) != 0 {
		t.Errorf("%d resets, and %d tickets are left", len(b.desk.resets), len(b.tickets.all))
	}
	if strings.Contains(b.log.String()+fmt.Sprint(b.events), "secret-") {
		t.Error("the password was logged")
	}
}

func TestHelpDeskStaysInItsSchools(t *testing.T) {
	b := newDeskSite(t)
	before := len(b.events)
	missing := body(t, b.send("POST", "/passwords/confirm", url.Values{"student": {"9999"}}))
	if len(b.events) != before {
		t.Error("a number that no student has was recorded")
	}
	res := b.send("POST", "/passwords/confirm", url.Values{"student": {"0002"}})
	b.wantStatus(res, http.StatusNotFound)
	if other := body(t, res); other != missing {
		t.Errorf("the answer tells that the student exists:\n%s", other)
	}
	want := audit.Event{Kind: helpdesk.KindReset, StudentNumber: "0002", Person: "Tech@example.org", Result: audit.ResultRefused,
		Reason: "the student is in another school, Google sub-1"}
	if got := b.events[len(b.events)-1]; got != want {
		t.Errorf("event %+v, want %+v", got, want)
	}

	// The reset takes the student from the ticket, and nothing else in the form.
	for _, form := range []url.Values{{}, {"ticket": {"x"}}, {"ticket": {"0002"}, "student": {"0002"}}} {
		b.wantStatus(b.send("POST", "/passwords/reset", form), http.StatusConflict)
	}
	form := b.ticket("0001")
	form.Set("student", "0002")
	b.wantStatus(b.send("POST", "/passwords/reset", form), http.StatusOK)
	if !slices.Equal(b.desk.resets, []string{"0001"}) {
		t.Errorf("resets %q", b.desk.resets)
	}

	// The schools are those of the settings now, not of the sign-in.
	form = b.ticket("0001")
	b.helpDesk[0].Schools = []string{"200"}
	b.send("POST", "/passwords/reset", form)
	if fmt.Sprint(b.desk.who.Scope.Schools) != "[200]" {
		t.Errorf("the reset had the scope %+v", b.desk.who.Scope)
	}
	b.ticket("0002")

	b.desk.change = func(*reset.Result) (*reset.Result, error) { return nil, helpdesk.ErrOtherSchool }
	b.wantText(b.send("POST", "/passwords/reset", b.ticket("0002")), http.StatusNotFound, "no such student in your schools")
}

func TestOneFormOneReset(t *testing.T) {
	b := newDeskSite(t)
	form := b.ticket("0001")

	other := newDeskSite(t)
	other.Server = b.Server
	other.cookies = map[string]string{}
	other.idp = b.idp
	other.signIn()
	other.wantStatus(other.send("POST", "/passwords/reset", form), http.StatusConflict)

	b.time = b.time.Add(ticketLife)
	b.signIn()
	old := b.ticket("0001")
	b.time = b.time.Add(ticketLife)
	b.signIn()
	b.wantStatus(b.send("POST", "/passwords/reset", old), http.StatusConflict)
	if len(b.desk.resets) != 0 {
		t.Fatalf("resets %q", b.desk.resets)
	}

	// The first browser request leaves before the end. The form still gets the
	// answer once.
	b.desk.started, b.desk.finish = make(chan struct{}, 1), make(chan struct{})
	form = b.ticket("0001")
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan string)
	go func() {
		left <- body(t, b.send("POST", "/passwords/reset", form, func(r *http.Request) { *r = *r.WithContext(ctx) }))
	}()
	<-b.desk.started
	leave()
	if text := <-left; text != "" {
		t.Errorf("a browser that left got %q", text)
	}
	answers := make(chan string)
	for range 2 {
		go func() { answers <- body(t, b.send("POST", "/passwords/reset", form)) }()
	}
	close(b.desk.finish)
	if got := strings.Count(<-answers+<-answers, "secret-1"); got != 1 {
		t.Errorf("the password was shown %d times", got)
	}
	if len(b.desk.resets) != 1 {
		t.Errorf("resets %q", b.desk.resets)
	}
}

// The browser drops the first answer if the form is sent again at once. A fast
// reset must not have given it the password by then.
func TestDoubleClick(t *testing.T) {
	b := newDeskSite(t)
	b.tickets.pause = 300 * time.Millisecond
	b.desk.started = make(chan struct{}, 1)
	form := b.ticket("0001")
	ctx, drop := context.WithCancel(t.Context())
	first := make(chan string)
	go func() {
		first <- body(t, b.send("POST", "/passwords/reset", form, func(r *http.Request) { *r = *r.WithContext(ctx) }))
	}()
	<-b.desk.started
	time.AfterFunc(50*time.Millisecond, drop)
	if text := body(t, b.send("POST", "/passwords/reset", form)); !strings.Contains(text, "secret-1") {
		t.Errorf("the second click got:\n%s", text)
	}
	if text := <-first; text != "" || len(b.desk.resets) != 1 {
		t.Errorf("the first click got %q, and there were %d resets", text, len(b.desk.resets))
	}
}

func TestResetProblems(t *testing.T) {
	entra := reset.Account{Target: config.TargetEntra, Username: "mli", Done: true}
	google := reset.Account{Target: config.TargetGoogle, Username: "mli", Why: "the directory was not available", Detail: "about Mei Li"}
	for name, tt := range map[string]struct {
		change func(*reset.Result) (*reset.Result, error)
		status int
		want   []string
		logged string
		shown  bool
	}{
		"busy": {func(*reset.Result) (*reset.Result, error) { return nil, ErrBusy }, 503,
			[]string{"busy with a run", "Nothing was changed", "Is this the right student?"}, "", false},
		"limit": {func(*reset.Result) (*reset.Result, error) { return nil, helpdesk.ErrLimit }, 429,
			[]string{"reached the limit", "Nothing was changed"}, "", false},
		"limit not saved": {func(*reset.Result) (*reset.Result, error) {
			return nil, errors.Join(helpdesk.ErrLimit, errors.New("disk full"))
		}, 429, []string{"reached the limit"}, "disk full", false},
		"refused": {func(*reset.Result) (*reset.Result, error) { return nil, reset.Refusal("the account is off") }, 409,
			[]string{"was not reset, because the account is off. Nothing was changed"}, "", false},
		"broken": {func(*reset.Result) (*reset.Result, error) { return nil, errors.New("disk full") }, 503,
			[]string{"nothing was changed", "output on the server"}, "disk full", false},
		"half": {func(r *reset.Result) (*reset.Result, error) {
			r.Accounts, r.MustChange, r.Missing = []reset.Account{entra, google}, true, []string{"active_directory"}
			return r, nil
		}, 200, []string{"choose another one", "Google, mli: doesn't have the new password for certain, because the directory was not available.",
			"passwords differ now", "active_directory: no account"}, "", true},
		"not saved": {func(r *reset.Result) (*reset.Result, error) { return r, errors.New("disk full") }, 200,
			[]string{"New password", "Something went wrong while the reset was saved"}, "disk full", true},
		"first one failed": {func(r *reset.Result) (*reset.Result, error) {
			r.Password, r.Accounts = core.Secret{}, []reset.Account{google}
			return r, nil
		}, 200, []string{"The password was not reset", "The old password still works"}, "", false},
		"unclear": {func(r *reset.Result) (*reset.Result, error) {
			r.Password, r.Accounts, r.Unclear = core.Secret{}, []reset.Account{google}, true
			return r, nil
		}, 200, []string{"The password may have changed", "Reset it again"}, "", false},
		"crash": {func(*reset.Result) (*reset.Result, error) { panic("secret-1") }, 200,
			[]string{"The password may have changed", "Reset it again"}, "crashed", false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newDeskSite(t)
			b.desk.change = tt.change
			text := b.wantText(b.send("POST", "/passwords/reset", b.ticket("0001")), tt.status, tt.want...)
			if strings.Contains(text, "secret-1") != tt.shown || strings.Contains(text, "about Mei") {
				t.Errorf("wrong password or a directory's message:\n%s", text)
			}
			if got := b.log.String(); (got == "") != (tt.logged == "") || !strings.Contains(got, tt.logged) || strings.Contains(got, "secret-1") {
				t.Errorf("logged %q, want %q", got, tt.logged)
			}
		})
	}
}

// A reset can take longer than the server's usual limits for a request.
func TestSlowResets(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		b := newDeskSite(t)
		b.desk.finish = make(chan struct{})
		server := httptest.NewUnstartedServer(b)
		server.Config.ReadTimeout, server.Config.WriteTimeout = 200*time.Millisecond, 200*time.Millisecond
		server.EnableHTTP2 = http2
		server.StartTLS()
		t.Cleanup(server.Close)
		req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/passwords/reset", strings.NewReader(b.ticket("0001").Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = strings.TrimPrefix(base, "https://")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: b.cookies[sessionCookie]})
		time.AfterFunc(time.Second, func() { close(b.desk.finish) })
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatalf("HTTP/2 %t: %v", http2, err)
		}
		if text := body(t, res); (res.ProtoMajor == 2) != http2 || !strings.Contains(text, "secret-1") {
			t.Errorf("HTTP/2 %t: %s, %s", http2, res.Proto, text)
		}
		_ = res.Body.Close()
	}
}

func TestWhoMayReset(t *testing.T) {
	desk := func(member string, schools ...string) config.HelpDesk {
		return config.HelpDesk{Member: member, Schools: schools}
	}
	who := identity{id: "Microsoft 1", name: "tech", groups: []string{"a", "b"}}
	for name, tt := range map[string]struct {
		access config.Access
		role   config.Role
		scope  string
	}{
		"nobody":          {config.Access{Roles: map[config.Role][]string{config.RoleAdmin: {"c"}}, HelpDesk: []config.HelpDesk{desk("c", "1")}}, "", "{false []}"},
		"two groups":      {config.Access{HelpDesk: []config.HelpDesk{desk("b", "3", "1"), desk("c", "9"), desk("a", "2", "1")}}, config.RoleHelpdesk, "{false [1 2 3]}"},
		"admin":           {config.Access{Roles: map[config.Role][]string{config.RoleAdmin: {"a"}}}, config.RoleAdmin, "{true []}"},
		"operator":        {config.Access{Roles: map[config.Role][]string{config.RoleOperator: {"a"}}}, config.RoleOperator, "{false []}"},
		"viewer and desk": {config.Access{Roles: map[config.Role][]string{config.RoleViewer: {"a"}}, HelpDesk: []config.HelpDesk{desk("a", "1")}}, config.RoleViewer, "{false [1]}"},
	} {
		v, ok := visitorFor(who, tt.access)
		if v.Role != tt.role || ok != (tt.role != "") || fmt.Sprint(v.Desk) != tt.scope {
			t.Errorf("%s: %+v, %v", name, v, ok)
		}
		if v.may(accessReset) != (tt.scope != "{false []}") || v.may(accessViewer) != (ranks[access(tt.role)] > 0) {
			t.Errorf("%s has the wrong access", name)
		}
	}
}

func TestAdminsSeeWhoReachedTheLimit(t *testing.T) {
	b := newSite(t, config.SignInGoogle)
	b.desk.limits = []helpdesk.Limit{{Person: "desk<b>@example.org", At: b.time}}
	b.signIn()
	if text := b.wantText(b.get("/"), http.StatusOK); strings.Contains(text, "desk<b>") || strings.Contains(text, "Reset a password") {
		t.Errorf("a viewer sees it:\n%s", text)
	}
	b.roles = map[config.Role][]string{config.RoleAdmin: {"tech@example.org"}}
	b.wantText(b.get("/"), http.StatusOK, "Many password resets", "desk<b>@example.org, July 1 at 12:00 UTC", "Reset a password")
	if want := b.time.Add(-24 * time.Hour); !b.desk.since.Equal(want) {
		t.Errorf("since %v, want %v", b.desk.since, want)
	}
	b.wantText(b.get("/passwords"), http.StatusOK, "in every school")
}
