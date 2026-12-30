// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const deskSettings = `dashboard:
  url: https://enrollwright.example.org
  listen: 127.0.0.1:8080
  sign_in: google
  domain: example.org
  client_id: app-1
  resets_per_hour: 3
  roles:
    helpdesk:
      - {member: desk@example.org, schools: ['300']}
`

// newDesk is a school with two directories and a dashboard.
func newDesk(t *testing.T) (s *school, ad string, work deskWork, output *bytes.Buffer) {
	t.Helper()
	s = newSchool(t, "")
	ad = s.addAD()
	write(t, s.settings, readFile(t, s.settings)+deskSettings)
	sleepUntil(2027, time.March, 1)
	s.export()
	s.plan(10, "create", "--create-db")
	s.target(0, "enable", "active_directory")
	s.target(0, "enable", "google")
	s.applyPlan(0, "1")
	output = new(bytes.Buffer)
	return s, ad, deskWork{dashboardFiles{s.settings, s.db, filepath.Join(s.folder, "secrets")}, log.New(output, "", 0)}, output
}

func (d *district) auditLog() string {
	d.t.Helper()
	var stdout, stderr bytes.Buffer
	if code := auditCommand(d.t.Context(), []string{"search", "--db", d.db, "--format", "csv"}, &stdout, &stderr); code != 0 {
		d.t.Fatal(stderr.String())
	}
	return stdout.String()
}

// An admin goes through every page, with a real database and directory files.
func TestResetOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, ad, work, output := newDesk(t)
		settings, err := config.Load(s.settings)
		if err != nil {
			t.Fatal(err)
		}
		options := dashboardOptions(work.files, settings.Dashboard, work.log)
		options.SourceURL = "https://example.org/source"
		dashboard, err := web.New(options)
		if err != nil {
			t.Fatal(err)
		}
		var cookie *http.Cookie
		post := func(path string, form url.Values) string {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(form.Encode()))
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
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s: Cache-Control is %q", path, got)
			}
			return html.UnescapeString(w.Body.String())
		}
		var link bytes.Buffer
		if err := localLogin(t.Context(), work.files, settings.Dashboard, &link, io.Discard); err != nil {
			t.Fatal(err)
		}
		token := regexp.MustCompile(`token=(\S+)`).FindStringSubmatch(link.String())[1]
		post("/local-login", url.Values{"token": {token}})

		username := strings.Split(s.row(pupil), ",")[2]
		if text := post("/passwords", url.Values{"q": {username}}); !strings.Contains(text, "Li, Mei") || !strings.Contains(text, pupil) {
			t.Fatalf("the student was not found:\n%s", text)
		}
		text := post("/passwords/confirm", url.Values{"student": {pupil}})
		form := url.Values{"ticket": {regexp.MustCompile(`name="ticket" value="([^"]+)"`).FindStringSubmatch(text)[1]}}
		text = post("/passwords/reset", form)
		found := regexp.MustCompile(`class="password">([^<]+)<`).FindStringSubmatch(text)
		if found == nil {
			t.Fatalf("no password:\n%s\n%s", text, output)
		}
		password := found[1]
		for _, path := range []string{ad, s.directory} {
			if !signsIn(t, path, username, password) {
				t.Errorf("%s has another password", filepath.Base(path))
			}
		}
		if again := post("/passwords/reset", form); strings.Contains(again, password) || !strings.Contains(again, "never shown twice") {
			t.Errorf("sent again:\n%s", again)
		}
		if !signsIn(t, ad, username, password) {
			t.Error("sending the form again changed the password")
		}

		events := s.auditLog()
		var mine []string
		for line := range strings.Lines(events) {
			if strings.Contains(line, "emergency link from") && strings.Contains(line, pupil) {
				mine = append(mine, line)
			}
		}
		if len(mine) != 5 || !strings.Contains(mine[0], "password_reset") || strings.Count(strings.Join(mine, ""), "set_password") != 4 {
			t.Errorf("want one event for the request and two for each directory:\n%s", strings.Join(mine, ""))
		}
		files, err := filepath.Glob(s.db + "*")
		if err != nil || len(files) == 0 {
			t.Fatal(files, err)
		}
		for _, path := range files {
			if text, err := os.ReadFile(path); err != nil || bytes.Contains(text, []byte(password)) {
				t.Errorf("%s has the password, or can't be read: %v", filepath.Base(path), err)
			}
		}
		if strings.Contains(events+output.String(), password) || output.Len() > 0 {
			t.Errorf("the output is %q", output)
		}
	})
}

func TestDeskWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, ad, work, output := newDesk(t)
		who := helpdesk.Person{Name: "desk@example.org", ID: "Google 1", Scope: helpdesk.Scope{Schools: []string{"300"}}}
		other := who
		other.Scope.Schools = []string{"100"}
		if found, _, err := work.Search(t.Context(), other.Scope, "Mei"); err != nil || len(found) != 0 {
			t.Errorf("another school's search: %v, %v", found, err)
		}
		if _, err := work.Find(t.Context(), other.Scope, pupil); !errors.Is(err, helpdesk.ErrOtherSchool) {
			t.Error(err)
		}
		before := readFile(t, ad) + readFile(t, s.directory)
		if r, err := work.Reset(t.Context(), other, pupil); r != nil || !errors.Is(err, helpdesk.ErrOtherSchool) {
			t.Errorf("another school's reset: %+v, %v", r, err)
		}

		// A run has the database.
		run, err := store.Open(t.Context(), s.db)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if r, err := work.Reset(t.Context(), who, pupil); r != nil || !errors.Is(err, web.ErrBusy) {
			t.Errorf("during a run: %+v, %v", r, err)
		}
		if waited := time.Since(began); waited < lockWait || waited > lockWait+time.Second {
			t.Errorf("waited %v", waited)
		}
		if readFile(t, ad)+readFile(t, s.directory) != before {
			t.Error("a refused reset changed something")
		}
		time.AfterFunc(10*time.Second, func() {
			if err := run.Close(); err != nil {
				t.Error(err)
			}
		})
		if r, err := work.Reset(t.Context(), who, pupil); err != nil || !r.Done() {
			t.Errorf("after a short run: %+v, %v", r, err)
		}

		s.target(0, "disable", "google")
		if _, err := work.Reset(t.Context(), who, pupil); err == nil {
			t.Error("a target is off")
		} else if _, refused := err.(reset.Refusal); !refused { //nolint:errorlint // the dashboard logs it if it is joined
			t.Errorf("%T: %v", err, err)
		}
		s.target(0, "enable", "google")
		if _, err := work.Reset(t.Context(), who, pupil); err != nil {
			t.Error(err)
		}
		if _, err := work.Reset(t.Context(), who, pupil); err != helpdesk.ErrLimit { //nolint:errorlint // as above; resets_per_hour: 3
			t.Error(err)
		}
		limits, err := work.LimitsReached(t.Context(), time.Now().Add(-time.Hour))
		if err != nil || len(limits) != 1 || limits[0].Person != who.Name || limits[0].At.Location().String() == "UTC" {
			t.Errorf("limits %+v, %v", limits, err)
		}
		if strings.Contains(s.auditLog(), "Mei") || output.Len() > 0 {
			t.Errorf("a name is in the log, or there was output: %q", output)
		}
	})
}

// A directory's own message can hold a name, so the log gets a fixed text.
func TestDeskProblems(t *testing.T) {
	refused := core.ErrRefused
	for _, tt := range []struct {
		err  error
		want string
	}{
		{errors.New("no such object: CN=Mei Li"), "something went wrong with a directory"},
		{errors.Join(refused, errors.New("Mei Li")), "something went wrong with a directory"},
		{errNoDashboard, "no dashboard section"},
		{context.DeadlineExceeded, "something went wrong with a directory"},
	} {
		if got := deskProblem(tt.err); !strings.Contains(got, tt.want) || strings.Contains(got, "Mei") {
			t.Errorf("%v: %q", tt.err, got)
		}
	}
	work := deskWork{dashboardFiles{settings: filepath.Join(t.TempDir(), "none.yaml")}, log.New(io.Discard, "", 0)}
	if _, err := work.Reset(t.Context(), helpdesk.Person{}, pupil); err == nil || !strings.Contains(err.Error(), "none.yaml") {
		t.Error(err)
	}
}
