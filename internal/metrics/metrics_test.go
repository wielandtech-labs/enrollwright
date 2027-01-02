// SPDX-License-Identifier: AGPL-3.0-or-later

package metrics

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func full() Snapshot {
	requests := &Requests{}
	requests.Counter(Google)(connector.AnswerOK)
	requests.Counter(Google)(connector.AnswerOK)
	requests.Counter(Entra)(connector.AnswerThrottled)
	end := time.Date(2027, 3, 2, 10, 31, 0, 500e6, time.UTC)
	return Snapshot{
		Version: "v1 \"quoted\" \\ and\nbroken", Healthy: true, RunActive: true, Requests: requests,
		Runs: store.RunTotals{
			Ended: map[store.RunOutcome]int64{store.RunApplied: 12, store.RunFailed: 1},
			Last:  store.ServiceRun{StartedAt: end.Add(-90500 * time.Millisecond), FinishedAt: end}, LastNotMade: 3, LastGood: end,
		},
	}
}

func TestWrite(t *testing.T) {
	want := `# HELP enrollwright_build_info Always 1. The label has the version of Enrollwright.
# TYPE enrollwright_build_info gauge
enrollwright_build_info{version="v1 \"quoted\" \\ and\nbroken"} 1
# HELP enrollwright_healthy 1 if the service can work, as /healthz says, and otherwise 0.
# TYPE enrollwright_healthy gauge
enrollwright_healthy 1
# HELP enrollwright_run_active 1 while a run is going on, and otherwise 0.
# TYPE enrollwright_run_active gauge
enrollwright_run_active 1
# HELP enrollwright_runs_total Runs of the service that ended, by outcome. Kept in the database, so a restart doesn't reset it.
# TYPE enrollwright_runs_total counter
enrollwright_runs_total{outcome="previewed"} 0
enrollwright_runs_total{outcome="nothing_to_change"} 0
enrollwright_runs_total{outcome="plan_ready"} 0
enrollwright_runs_total{outcome="needs_approval"} 0
enrollwright_runs_total{outcome="applied"} 12
enrollwright_runs_total{outcome="partial"} 0
enrollwright_runs_total{outcome="rejected"} 0
enrollwright_runs_total{outcome="failed"} 1
enrollwright_runs_total{outcome="interrupted"} 0
enrollwright_runs_total{outcome="stopped"} 0
enrollwright_runs_total{outcome="needs_school_year"} 0
# HELP enrollwright_last_run_end_timestamp_seconds When the last run ended.
# TYPE enrollwright_last_run_end_timestamp_seconds gauge
enrollwright_last_run_end_timestamp_seconds 1803983460.5
# HELP enrollwright_last_run_duration_seconds How long the last run took.
# TYPE enrollwright_last_run_duration_seconds gauge
enrollwright_last_run_duration_seconds 90.5
# HELP enrollwright_last_run_changes_not_made Changes that the last run could not make or had to leave out.
# TYPE enrollwright_last_run_changes_not_made gauge
enrollwright_last_run_changes_not_made 3
# HELP enrollwright_last_good_run_timestamp_seconds When a run last ended without a problem.
# TYPE enrollwright_last_good_run_timestamp_seconds gauge
enrollwright_last_good_run_timestamp_seconds 1803983460.5
# HELP enrollwright_directory_requests_total Answers from directories since the service started, by result.
# TYPE enrollwright_directory_requests_total counter
enrollwright_directory_requests_total{target="google",result="ok"} 2
enrollwright_directory_requests_total{target="google",result="throttled"} 0
enrollwright_directory_requests_total{target="google",result="failed"} 0
enrollwright_directory_requests_total{target="entra",result="ok"} 0
enrollwright_directory_requests_total{target="entra",result="throttled"} 1
enrollwright_directory_requests_total{target="entra",result="failed"} 0
`
	got := string(Write(full()))
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// For promtool, which isn't part of the tests.
	if path := os.Getenv("ENROLLWRIGHT_TEST_METRICS"); path != "" {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Without a run there is no time to show. Zero would look like a run in 1970.
func TestNoRunYet(t *testing.T) {
	got := string(Write(Snapshot{Requests: &Requests{}}))
	if strings.Contains(got, "last_") || !strings.Contains(got, "enrollwright_healthy 0\n") || !strings.Contains(got, `{outcome="applied"} 0`) {
		t.Errorf("got\n%s", got)
	}
}

// A metric that nobody can look up is of no use, and neither is a documented one that
// doesn't exist.
func TestSpecListsEveryMetric(t *testing.T) {
	text, err := os.ReadFile("../../docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n### Metrics\n")
	section, _, _ := strings.Cut(rest, "\n## ")
	documented := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(enrollwright_\\w+)` \\| (\\w+) \\|").FindAllStringSubmatch(section, -1) {
		documented[row[1]] = strings.ToLower(row[2])
	}
	written := regexp.MustCompile(`(?m)^# TYPE (\S+) (\S+)$`).FindAllStringSubmatch(string(Write(full())), -1)
	for _, m := range written {
		if documented[m[1]] != m[2] {
			t.Errorf("%s is a %s, and the spec says %q", m[1], m[2], documented[m[1]])
		}
	}
	if len(documented) != len(written) {
		t.Errorf("the spec has %d metrics, and the page %d", len(documented), len(written))
	}
	for _, outcome := range store.RunOutcomes {
		if !strings.Contains(section, "`"+string(outcome)+"`") {
			t.Errorf("the spec doesn't name the outcome %s", outcome)
		}
	}
}
