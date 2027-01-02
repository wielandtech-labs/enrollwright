// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const testMetricsToken = "made-up-token-of-32-characters-or-more" // #nosec G101 -- made up

// metrics asks for the page as a monitoring tool does.
func (d *dashboardRuns) metrics() (status int, page string) {
	d.t.Helper()
	settings, err := config.Load(d.settings)
	if err != nil {
		d.t.Fatal(err)
	}
	settings.Dashboard.Metrics = true
	options := dashboardOptions(d.files, settings.Dashboard, d.runs, log.New(d.t.Output(), "", 0))
	options.SourceURL, options.MetricsToken = "https://example.org/source", core.NewSecret(testMetricsToken)
	dashboard, err := web.New(options)
	if err != nil {
		d.t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(d.t.Context(), "GET", "/metrics", nil)
	r.Host = "enrollwright.example.org"
	r.Header.Set("Authorization", "Bearer "+testMetricsToken)
	w := httptest.NewRecorder()
	dashboard.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// wantMetrics compares the page with the saved runs, and looks for these lines.
func (d *dashboardRuns) wantMetrics(lines ...string) string {
	d.t.Helper()
	status, page := d.metrics()
	if status != http.StatusOK {
		d.t.Fatalf("status %d: %s", status, page)
	}
	runs := d.saved()
	for _, outcome := range store.RunOutcomes {
		n := 0
		for _, r := range runs {
			if r.Outcome == outcome {
				n++
			}
		}
		lines = append(lines, fmt.Sprintf("enrollwright_runs_total{outcome=%q} %d", outcome, n))
	}
	if i := slices.IndexFunc(runs, func(r store.ServiceRun) bool { return !r.FinishedAt.IsZero() }); i >= 0 {
		lines = append(lines, fmt.Sprintf("enrollwright_last_run_duration_seconds %v", runs[i].FinishedAt.Sub(runs[i].StartedAt).Seconds()))
	}
	for _, line := range lines {
		if !strings.Contains(page, "\n"+line+"\n") {
			d.t.Errorf("no line %q in\n%s", line, page)
		}
	}
	return page
}

// Runs that go well, fail and are rejected, with restarts between them.
func TestMetricsMatchTheRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{on_new_export: true, auto_apply: true}"))
		d.monitored = true
		d.target(0, "enable", "google")
		real, err := file.Open("google", d.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = real.Close() }()
		d.start()
		if page := d.wantMetrics("enrollwright_healthy 1", "enrollwright_run_active 0"); strings.Contains(page, "last_") {
			t.Errorf("there was no run yet:\n%s", page)
		}

		memoryFiles.Store(d.directory, &brokenDirectory{Connector: real}) // nothing can be changed
		defer memoryFiles.Delete(d.directory)
		d.receive("01-spring.csv")
		d.wait(10 * time.Minute)
		view, err := store.OpenReadOnly(t.Context(), d.db)
		if err != nil {
			t.Fatal(err)
		}
		skips, err := view.RunSkips(t.Context(), 1)
		_ = view.Close()
		notMade := 0
		for _, s := range skips {
			notMade += s.Changes
		}
		if err != nil || notMade == 0 {
			t.Fatalf("%d changes were not made, %v", notMade, err)
		}
		pages := d.wantMetrics(`enrollwright_runs_total{outcome="partial"} 1`, fmt.Sprintf("enrollwright_last_run_changes_not_made %d", notMade))
		if strings.Contains(pages, "last_good") {
			t.Errorf("no run was good yet:\n%s", pages)
		}

		memoryFiles.Store(d.directory, &brokenDirectory{Connector: real, list: true})
		d.receive("02-transfers.csv")
		d.wait(10 * time.Minute)
		pages += d.wantMetrics(`enrollwright_runs_total{outcome="failed"} 1`)
		write(t, d.export, "Student_Number\n001001,Alex,Secretname\n")
		d.wait(10 * time.Minute)
		pages += d.wantMetrics(`enrollwright_runs_total{outcome="rejected"} 1`)
		memoryFiles.Store(d.directory, struct{ core.Connector }{real}) // a run may not close it
		d.receive("02-transfers.csv")
		d.wait(10 * time.Minute)
		last := d.wantMetrics("enrollwright_last_run_changes_not_made 0")
		if d.saved()[0].Outcome != store.RunApplied || !strings.Contains(last, "last_good") {
			t.Errorf("the last run didn't go well: %+v\n%s", d.saved()[0], d.log)
		}

		d.stop()
		d.start()
		again := d.wantMetrics()
		runsOnly := regexp.MustCompile(`(?m)^enrollwright_(runs|last)_.*$`)
		if a, b := runsOnly.FindAllString(last, -1), runsOnly.FindAllString(again, -1); !slices.Equal(a, b) {
			t.Errorf("before a restart\n%s\nand after\n%s", a, b)
		}
		d.stop()
		wantOnlyKnownLabels(t, pages+last+again)
		for _, private := range append(privateTexts(t, d.district), "Secretname", filepath.Base(d.export), "op@example.org") {
			if regexp.MustCompile(`"[^"\n]*` + regexp.QuoteMeta(private) + `[^"\n]*"`).MatchString(pages + last + again) {
				t.Errorf("the page has %q:\n%s", private, pages+last+again)
			}
		}
	})
}

func wantOnlyKnownLabels(t *testing.T, page string) {
	t.Helper()
	allowed := map[string][]string{"target": {"google", "entra"}, "result": {"ok", "throttled", "failed"}, "version": {currentBuild().version}}
	for _, outcome := range store.RunOutcomes {
		allowed["outcome"] = append(allowed["outcome"], string(outcome))
	}
	for line := range strings.Lines(page) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		for _, label := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(line, -1) {
			if !slices.Contains(allowed[label[1]], label[2]) {
				t.Errorf("%s is not in the list for its label: %s", label[2], line)
			}
		}
	}
}

// Whoever reads the page, and whether it works or not, the runs are the same.
func TestMetricsNeverStopARun(t *testing.T) {
	var want string
	for _, how := range []string{"nobody reads", "read all the time", "without the database"} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDashboardRuns(t, newScheduled(t, "{on_new_export: true, auto_apply: true}"))
				d.target(0, "enable", "google")
				d.start()
				files := d.files
				if how == "without the database" {
					d.files.database += ".away"
				}
				ctx, stop := context.WithCancel(t.Context())
				read := make(chan int)
				go func() {
					n, ok := 0, http.StatusOK
					if d.files != files {
						ok = http.StatusServiceUnavailable
					}
					for how != "nobody reads" && ctx.Err() == nil {
						if status, page := d.metrics(); status != ok {
							t.Errorf("status %d: %s", status, page)
						}
						n++
						time.Sleep(time.Second)
					}
					read <- n
				}()
				d.receive("01-spring.csv")
				d.wait(10 * time.Minute)
				stop()
				if n := <-read; how != "nobody reads" && n < 500 {
					t.Errorf("read only %d times", n)
				}
				d.stop()
				got := regexp.MustCompile(`pbkdf2[^,]*`).ReplaceAllString(readFile(t, d.directory), "")
				for _, r := range d.saved() {
					got += fmt.Sprintln(r.Reason, r.Outcome)
				}
				if want == "" {
					want = got
				}
				if got != want || !strings.Contains(got, "applied") {
					t.Errorf("the runs are\n%s\nwant\n%s\nlog:\n%s", got, want, d.log)
				}
			})
		})
	}
}

// The whole service, over HTTPS.
func TestServeMetrics(t *testing.T) {
	old := source
	t.Cleanup(func() { source = old })
	source = "https://example.org/my-source"
	files, args, client := dashboardFixture(t)
	settings := readFile(t, files.settings) + "  metrics: true\n"
	write(t, files.settings, settings)
	var out bytes.Buffer
	if code := serveCommand(t.Context(), args, io.Discard, &out, newLoggers(io.Discard, io.Discard), func() { t.Error("it started") }); code != 1 ||
		!strings.Contains(out.String(), "secrets set metrics-token") {
		t.Fatalf("without a token: code %d: %s", code, &out)
	}
	d := &district{t: t, folder: filepath.Dir(files.secrets)}
	d.secret(web.MetricsTokenName, testMetricsToken)

	ctx, stop := context.WithCancel(t.Context())
	done, ready := make(chan int, 1), make(chan struct{})
	go func() {
		done <- serveCommand(ctx, args, io.Discard, io.Discard, newLoggers(io.Discard, io.Discard), func() { close(ready) })
	}()
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("it ended with %d", code)
	}
	base := regexp.MustCompile(`url: (\S+)`).FindStringSubmatch(settings)[1]
	for token, want := range map[string]int{testMetricsToken: http.StatusOK, "wrong": http.StatusUnauthorized} {
		r, err := http.NewRequestWithContext(t.Context(), "GET", base+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != want || strings.Contains(string(text), "enrollwright_healthy 1") != (want == http.StatusOK) {
			t.Errorf("status %d, want %d: %s, %v", res.StatusCode, want, text, err)
		}
	}
	stop()
	if code := <-done; code != 0 {
		t.Errorf("it ended with %d", code)
	}
}

func TestDoctorChecksTheMetricsToken(t *testing.T) {
	d := newPatient(t, "dashboard: {url: 'http://localhost:8443', listen: '127.0.0.1:8443', sign_in: google, domain: example.org, client_id: app-1, metrics: true, roles: {admin: [a@example.org]}}\n")
	d.secret(clientSecretName, madeUpSecret)
	d.wantProblem("metrics-token", "secrets set metrics-token")
	d.secret(web.MetricsTokenName, "short")
	d.wantProblem("metrics-token needs at least 32 characters", "openssl rand -base64 32")
	d.secret(web.MetricsTokenName, testMetricsToken)
	d.examine(0)
	d.wantOutput("metrics-token is stored")
}
