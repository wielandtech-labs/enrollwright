// SPDX-License-Identifier: AGPL-3.0-or-later

// Package metrics has the numbers that a district's monitoring tool can read, and
// writes them in the text format of Prometheus. None of them says anything about a
// student: every label has a fixed list of values, apart from the version.
package metrics

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ContentType is for the text that Write returns. Prometheus refuses a page without it.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

// Directory is a target whose requests are counted.
type Directory string

// The known directories. Active Directory isn't one of them, because it has no limit
// on requests.
const (
	Google Directory = "google"
	Entra  Directory = "entra"
)

var directories = []Directory{Google, Entra}

// Requests counts the answers from directories since the program started. Its zero
// value is ready to use, also by several goroutines.
type Requests struct {
	mu     sync.Mutex
	counts map[Directory]map[connector.Answer]int64
}

// Counter returns a function that counts one answer from a directory.
func (r *Requests) Counter(d Directory) func(connector.Answer) {
	return func(a connector.Answer) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.counts == nil {
			r.counts = map[Directory]map[connector.Answer]int64{}
		}
		if r.counts[d] == nil {
			r.counts[d] = map[connector.Answer]int64{}
		}
		r.counts[d][a]++
	}
}

func (r *Requests) count(d Directory, a connector.Answer) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[d][a]
}

// Snapshot is what Write shows.
type Snapshot struct {
	Version   string
	Healthy   bool // what /healthz says
	RunActive bool
	Runs      store.RunTotals
	Requests  *Requests
}

// Write returns the page. Numbers about a last run are left out if there was none.
func Write(s Snapshot) []byte {
	var p page
	p.metric("enrollwright_build_info", "gauge", "Always 1. The label has the version of Enrollwright.")
	p.sample(1, "version", s.Version)
	p.metric("enrollwright_healthy", "gauge", "1 if the service can work, as /healthz says, and otherwise 0.")
	p.sample(number(s.Healthy))
	p.metric("enrollwright_run_active", "gauge", "1 while a run is going on, and otherwise 0.")
	p.sample(number(s.RunActive))

	p.metric("enrollwright_runs_total", "counter", "Runs of the service that ended, by outcome. Kept in the database, so a restart doesn't reset it.")
	for _, outcome := range store.RunOutcomes {
		p.sample(float64(s.Runs.Ended[outcome]), "outcome", string(outcome))
	}
	if last := s.Runs.Last; !last.FinishedAt.IsZero() {
		p.metric("enrollwright_last_run_end_timestamp_seconds", "gauge", "When the last run ended.")
		p.sample(seconds(last.FinishedAt))
		p.metric("enrollwright_last_run_duration_seconds", "gauge", "How long the last run took.")
		p.sample(last.FinishedAt.Sub(last.StartedAt).Seconds())
		p.metric("enrollwright_last_run_changes_not_made", "gauge", "Changes that the last run could not make or had to leave out.")
		p.sample(float64(s.Runs.LastNotMade))
	}
	if good := s.Runs.LastGood; !good.IsZero() {
		p.metric("enrollwright_last_good_run_timestamp_seconds", "gauge", "When a run last ended without a problem.")
		p.sample(seconds(good))
	}

	p.metric("enrollwright_directory_requests_total", "counter", "Answers from directories since the service started, by result.")
	for _, d := range directories {
		for _, a := range connector.Answers {
			p.sample(float64(s.Requests.count(d, a)), "target", string(d), "result", string(a))
		}
	}
	return []byte(p.text.String())
}

func number(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}

func seconds(at time.Time) float64 { return float64(at.UnixMilli()) / 1000 }

type page struct {
	text strings.Builder
	name string
}

// metric starts a metric. Its samples follow.
func (p *page) metric(name, kind, help string) {
	p.name = name
	_, _ = fmt.Fprintf(&p.text, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
}

var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// sample adds a value. The labels are names and values in turn.
func (p *page) sample(value float64, labels ...string) {
	p.text.WriteString(p.name)
	for i := 0; i < len(labels); i += 2 {
		before := ","
		if i == 0 {
			before = "{"
		}
		p.text.WriteString(before + labels[i] + `="` + escape.Replace(labels[i+1]) + `"`)
	}
	if len(labels) > 0 {
		p.text.WriteString("}")
	}
	p.text.WriteString(" " + strconv.FormatFloat(value, 'f', -1, 64) + "\n")
}
