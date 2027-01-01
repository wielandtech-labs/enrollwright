// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
)

const sheetSecret = "Maple-Secret-47"

// fakeSheets has passwords in schools 100 and 200, and only an unclear result in 300.
type fakeSheets struct {
	err     error
	readErr error
	opened  []string // the schools
	who     helpdesk.Person
	list    []passwords.OpenedBy
	since   time.Time
}

func (f *fakeSheets) SheetSchools(_ context.Context, scope helpdesk.Scope) (list []passwords.SchoolCount, err error) {
	for _, c := range []passwords.SchoolCount{
		{School: "100", Students: 2, Expires: testDay}, {School: "200" + script, Students: 1, Expires: testDay}, {School: "300", Unclear: []string{"0008", "0009"}},
	} {
		if scope.Covers(c.School) {
			list = append(list, c)
		}
	}
	return list, f.readErr
}

func (f *fakeSheets) OpenSheet(_ context.Context, who helpdesk.Person, school string) (*passwords.OpenedSheet, error) {
	sheet := &passwords.Sheet{School: school, InBrowser: true, Unreadable: []string{"0007"}}
	switch {
	case f.err != nil:
		return &passwords.OpenedSheet{Sheet: sheet}, f.err
	case school == "999":
		return nil, passwords.ErrUnknownSchool
	case !who.Scope.Covers(school):
		return nil, helpdesk.ErrOtherSchool
	}
	f.opened, f.who = append(f.opened, school), who
	sheet.Groups = []passwords.Group{{Title: "Grade 9", Slips: []passwords.Slip{{Name: "Mei Li" + script, Grade: "9", Password: core.NewSecret(sheetSecret),
		Accounts: []passwords.SlipAccount{{Username: "mli", Email: "mli@example.org", Works: []string{"Google"}}}}}}}
	page, err := sheet.HTML()
	return &passwords.OpenedSheet{Sheet: sheet, Page: page}, err
}

func (f *fakeSheets) SheetsOpened(_ context.Context, since time.Time) ([]passwords.OpenedBy, error) {
	f.since = since
	return f.list, f.readErr
}

func TestOpenASheet(t *testing.T) {
	b := newDeskSite(t)
	text := b.wantText(b.get("/sheets"), http.StatusOK, "Password sheets", `name="school" value="100"`, `target="_blank"`)
	if strings.Contains(text, "200") || strings.Contains(text, "0008") {
		t.Errorf("the page shows another school:\n%s", text)
	}
	before := len(b.events)
	res := b.send("POST", "/sheets/open", url.Values{"school": {"100"}})
	text = b.wantText(res, http.StatusOK, sheetSecret, "Don’t save the page", "Left out: student 0007")
	if strings.Contains(text, "delete the file") || strings.Contains(text, `href="/`) {
		t.Errorf("the page is not only the sheet:\n%s", text)
	}
	policy := res.Header.Get("Content-Security-Policy")
	if !strings.HasPrefix(policy, "default-src 'none'; style-src 'sha256-") || strings.Contains(policy, "script-src") || strings.Contains(policy, "unsafe") || !strings.Contains(policy, "frame-ancestors 'none'") {
		t.Errorf("policy %q", policy)
	}
	if want := (helpdesk.Person{Name: "Tech@example.org", ID: "Google sub-1", Scope: helpdesk.Scope{Schools: []string{"100"}}}); fmt.Sprint(b.sheets.who) != fmt.Sprint(want) {
		t.Errorf("opened by %+v", b.sheets.who)
	}
	if len(b.events) != before+1 || b.events[before].Result != audit.ResultOK {
		t.Errorf("the result was not recorded: %+v", b.events[before:])
	}
	// Loading the address again is a GET, which opens nothing.
	if text := b.wantText(b.get("/sheets/open?school=100"), http.StatusOK, "Password sheets"); strings.Contains(text, sheetSecret) || len(b.sheets.opened) != 1 {
		t.Error("a link opens the sheet")
	}

	// The browser left while the sheet was sent.
	ctx, leave := context.WithCancel(t.Context())
	leave()
	b.send("POST", "/sheets/open", url.Values{"school": {"100"}}, func(r *http.Request) { *r = *r.WithContext(ctx) })
	if got := b.events[len(b.events)-1].Result; got != audit.ResultFailed {
		t.Errorf("result %q", got)
	}
	if strings.Contains(b.log.String()+fmt.Sprint(b.events), sheetSecret) {
		t.Error("a password was logged")
	}
}

func TestSheetsOfOtherSchools(t *testing.T) {
	b := newDeskSite(t)
	before := len(b.events)
	missing := body(t, b.send("POST", "/sheets/open", url.Values{"school": {"999"}}))
	if len(b.events) != before {
		t.Error("a school that does not exist was recorded")
	}
	res := b.send("POST", "/sheets/open", url.Values{"school": {"200"}})
	b.wantStatus(res, http.StatusNotFound)
	if text := body(t, res); text != missing || !strings.Contains(text, "no such school among yours") {
		t.Errorf("the answer tells that the school exists:\n%s", text)
	}
	want := audit.Event{Kind: passwords.KindPrint, Person: "Tech@example.org", Result: audit.ResultRefused,
		Reason: "asked for the first passwords of school 200, which is not theirs, Google sub-1"}
	if got := b.events[len(b.events)-1]; got != want {
		t.Errorf("event %+v, want %+v", got, want)
	}
	// The schools are those of the settings now, not of the sign-in.
	b.helpDesk[0].Schools = []string{"200"}
	b.wantStatus(b.send("POST", "/sheets/open", url.Values{"school": {"100"}}), http.StatusNotFound)
	b.wantText(b.send("POST", "/sheets/open", url.Values{"school": {"200"}}), http.StatusOK, sheetSecret)
}

func TestSheetProblems(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
		text   string
		logged string
	}{
		{ErrBusy, http.StatusServiceUnavailable, "A run is in progress", ""},
		{passwords.ErrNothing, http.StatusNotFound, "nothing to print for this school", ""},
		{passwords.ErrNothing, http.StatusNotFound, "Left out: student 0007, because the data key was lost", ""},
		{passwords.ErrNotRecorded, http.StatusServiceUnavailable, "can't be opened now", "audit log could not be written"},
		{errors.New("disk full"), http.StatusServiceUnavailable, "can't be opened now", "disk full"},
	} {
		b := newDeskSite(t)
		b.sheets.err = tt.err
		before := len(b.events)
		text := b.wantText(b.send("POST", "/sheets/open", url.Values{"school": {"100"}}), tt.status, tt.text)
		if strings.Contains(text, sheetSecret) || len(b.events) != before {
			t.Errorf("%v: a password was shown, or a result recorded", tt.err)
		}
		if got := b.log.String(); (got == "") != (tt.logged == "") || !strings.Contains(got, tt.logged) {
			t.Errorf("%v: logged %q", tt.err, got)
		}
	}
}

func TestAdminsSeeWhoOpenedSheets(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	for i := range maxSheetNotices + 3 {
		b.sheets.list = append(b.sheets.list, passwords.OpenedBy{Person: fmt.Sprint("desk", i, script), What: "First passwords of school 100" + script, At: b.time})
	}
	if text := b.wantText(b.get("/"), http.StatusOK); strings.Contains(text, "desk0") || strings.Contains(text, "Password sheets") {
		t.Errorf("an operator sees it:\n%s", text)
	}
	b.office.newPasswords = true
	if text := b.wantText(b.get("/runs/3"), http.StatusOK); strings.Contains(text, `href="/sheets"`) {
		t.Error("the page of a run has a link for an operator")
	}
	b.roles = map[config.Role][]string{config.RoleAdmin: {"tech@example.org"}}
	text := b.wantText(b.get("/"), http.StatusOK, "Opened password sheets", "desk19", "July 1 at 12:00 UTC: First passwords of school 100", "There were 3 more")
	if strings.Contains(text, "desk20") {
		t.Error("the list is too long")
	}
	if want := b.time.Add(-sheetNotice); !b.sheets.since.Equal(want) {
		t.Errorf("since %v, want %v", b.sheets.since, want)
	}
	b.wantText(b.get("/runs/3"), http.StatusOK, `<a href="/sheets">Password sheets</a></p>`)
}
