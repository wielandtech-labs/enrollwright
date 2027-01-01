// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
)

func TestRunForms(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	newest := url.Values{"newest": {"3"}}
	// Without the run that the page knew, nothing starts.
	for _, path := range []string{"/plans/new", "/plans/7/apply", "/rollover/preview"} {
		b.wantText(b.send("POST", path, nil), http.StatusBadRequest, "The form is not complete. Nothing was started.")
	}
	b.wantText(b.send("POST", "/rollover/preview", url.Values{"newest": {"3"}, "grade": {"13"}}), http.StatusBadRequest, "Choose grades from the list")
	b.wantText(b.send("POST", "/rollover/preview", url.Values{"newest": {"3"}, "school-year": {"soon"}}), http.StatusBadRequest, "not a number")
	b.wantText(b.send("POST", "/rollover/finish", nil), http.StatusBadRequest, "Give a reason")
	b.wantText(b.send("POST", "/plans/x/apply", newest), http.StatusNotFound, "There is no such plan")
	b.wantText(b.send("POST", "/runs/x/stop", nil), http.StatusNotFound, "There is no such run")
	if len(b.office.asked) > 0 {
		t.Fatalf("asked for %q", b.office.asked)
	}

	b.office.err = Refusal("Plan 7 needs approval first.")
	b.wantText(b.send("POST", "/plans/7/apply", newest), http.StatusConflict, "Plan 7 needs approval first.")
	b.wantText(b.send("POST", "/plans/new", newest), http.StatusConflict, "Plan 7 needs approval first.", "<h2>Last import")
	b.office.err = ErrBusy
	b.wantText(b.send("POST", "/rollover/preview", newest), http.StatusServiceUnavailable, "A run is in progress", "Preview the rollover")
	b.office.err, b.office.asked = nil, nil

	b.wantRedirect(b.send("POST", "/plans/new", newest), "/runs/3?done=started")
	b.wantRedirect(b.send("POST", "/plans/7/apply", newest), "/runs/3?done=other")
	b.wantRedirect(b.send("POST", "/rollover/preview", url.Values{"newest": {"3"}, "grade": {"6", "9", "K"}, "school-year": {"2028"}}), "/runs/3?done=other")
	b.wantRedirect(b.send("POST", "/rollover/finish", url.Values{"reason": {" one  account fails "}}), "/rollover?done=finished")
	b.wantRedirect(b.send("POST", "/runs/3/stop", nil), "/runs/3?done=stopping")
	want := []string{
		"plan 0 by Tech@example.org after 3, grades [], year 0", "apply 7 by Tech@example.org after 3, grades [], year 0",
		"rollover_plan 0 by Tech@example.org after 3, grades [K 6 9], year 2028", "finish by Tech@example.org: one account fails", "stop 3 by Tech@example.org",
	}
	if !slices.Equal(b.office.asked, want) {
		t.Errorf("asked for %q\nwant %q", b.office.asked, want)
	}
}

// While a run is going, no page offers to start another one.
func TestPagesDuringARun(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	b.office.state, b.office.going = planstore.StateApproved, 3
	for path, want := range map[string]string{"/": "", "/plans/7": "/plans/7/reject", "/rollover": "/rollover/finish", "/runs/3": "/runs/3/stop"} {
		text := body(t, b.get(path))
		if got := forms(text); got != want || !strings.Contains(text, `href="/runs/3"`) {
			t.Errorf("%s has the forms %q, want %q", path, got, want)
		}
	}
	text := b.wantText(b.get("/runs/3?done=started"), http.StatusOK, "It goes on if you close this page.", "1 of 2 changes of the plan are made", "Still going", `hx-get="/runs/3/now"`)
	if strings.Contains(text, "Not made") {
		t.Errorf("the run has not ended:\n%s", text)
	}
	if got := b.get("/runs/3/now").Header.Get("HX-Refresh"); got != "" {
		t.Errorf("HX-Refresh: %q while the run is going", got)
	}

	b.office.going = 0
	res := b.get("/runs/3/now")
	if res.Header.Get("HX-Refresh") != "true" {
		t.Error("the page is not loaded again after the run")
	}
	text = b.wantText(res, http.StatusOK, "Partly applied", "<p>Second line</p>", "<h2>Not made", "the directory reported an error", "000123")
	if strings.Contains(text, "hx-get") {
		t.Errorf("the page goes on loading itself:\n%s", text)
	}
	b.wantText(b.get("/runs/9"), http.StatusNotFound, "There is no such run")
	b.wantText(b.get("/runs"), http.StatusOK, "Apply a plan", "The service", "Cut off")
}

// A page that loads itself again must not keep someone signed in.
func TestOpenRunPageIsNotUse(t *testing.T) {
	b := newOfficeSite(t, config.RoleOperator)
	b.office.going = 3
	fromScript := func(r *http.Request) { r.Header.Set("HX-Request", "true") }
	b.wantStatus(b.get("/runs/3"), http.StatusOK)
	confirmed := 0
	for start := b.time; b.time.Before(start.Add(sessionIdle)); b.time = b.time.Add(time.Minute) {
		res := b.send("GET", "/runs/3/now", nil, fromScript)
		if to := res.Header.Get("HX-Redirect"); to != "" {
			// The browser goes to the provider and comes back without the person.
			confirmed++
			b.wantRedirect(b.get(b.atProvider(b.get(to))), "/runs/3/now")
			res = b.get("/runs/3/now")
		}
		b.wantStatus(res, http.StatusOK)
	}
	if confirmed != 2 {
		t.Errorf("the sign-in was confirmed %d times in 30 minutes, want 2", confirmed)
	}
	if to := b.send("GET", "/runs/3/now", nil, fromScript).Header.Get("HX-Redirect"); !strings.HasPrefix(to, "/sign-in?") {
		t.Errorf("after 30 minutes without the person: sent to %q", to)
	}
}
