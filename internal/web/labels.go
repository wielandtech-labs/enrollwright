// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// helpers are the functions that the templates can use.
var helpers = template.FuncMap{
	"when":    when,
	"day":     func(t time.Time) string { return t.Format("January 2, 2006") },
	"plain":   func(v any) string { return plain(fmt.Sprint(v)) }, // for every type of word
	"state":   func(s planstore.State) string { return states[s] },
	"outcome": func(o store.RunOutcome) string { return outcomes[o] },
	"reason":  func(r store.RunReason) string { return reasons[r] },
	"job":     func(j store.RunJob) string { return jobs[j] },
}

func when(t time.Time) string { return t.Format("January 2, 2006 at 15:04") }

// plain turns a fixed word such as name_changed into text.
func plain(word string) string {
	word = strings.ReplaceAll(word, "_", " ")
	switch word {
	case "":
		return ""
	case "ok":
		return "OK"
	}
	return strings.ToUpper(word[:1]) + strings.ReplaceAll(word[1:], " ou", " OU")
}

var states = map[planstore.State]string{
	planstore.StateReady:         "Ready to apply",
	planstore.StateNeedsApproval: "Needs approval",
	planstore.StateApproved:      "Approved",
	planstore.StateApplying:      "Started, not finished",
	planstore.StatePartial:       "Partly applied",
	planstore.StateApplied:       "Applied",
	planstore.StateRejected:      "Rejected",
	planstore.StateExpired:       "Expired",
}

var outcomes = map[store.RunOutcome]string{
	store.RunPreviewed:     "Only previewed",
	store.RunNothing:       "Nothing to change",
	store.RunPlanReady:     "Made a plan to apply",
	store.RunNeedsApproval: "Made a plan that needs approval",
	store.RunApplied:       "Applied",
	store.RunPartial:       "Partly applied",
	store.RunRejected:      "The export was rejected",
	store.RunFailed:        "Failed",
	store.RunInterrupted:   "Cut off, because the service stopped",
	store.RunStopped:       "Stopped by a person",
	store.RunNeedsYear:     "Needs the school year",
}

var reasons = map[store.RunReason]string{
	store.RunSchedule:  "scheduled",
	store.RunNewExport: "a new export arrived",
	store.RunResume:    "went on after a stop",
	store.RunPerson:    "started on the dashboard",
}

var jobs = map[store.RunJob]string{
	store.JobPlan:         "Import the export and make a plan",
	store.JobRolloverPlan: "Preview the rollover",
	store.JobApply:        "Apply a plan",
	"":                    "Import the export, make a plan, and apply it if the settings allow that",
}

// menuItem is a link at the top of every page.
type menuItem struct{ Path, Label string }

// Menu returns the pages that the person may use.
func (v visitor) Menu() []menuItem {
	var menu []menuItem
	if v.may(accessViewer) {
		menu = []menuItem{{"/", "Home"}, {"/plans", "Plans"}, {"/runs", "Runs"}, {"/pending", "Pending disables"}, {"/holds", "Holds"},
			{"/review", "Review items"}, {"/rollover", "Rollover"}, {"/audit", "Audit log"}, {"/targets", "Targets"}}
	}
	if v.may(accessReset) {
		menu = append(menu, menuItem{"/passwords", "Reset a password"}, menuItem{"/sheets", "Password sheets"})
	}
	return menu
}

// May is for the templates.
func (v visitor) May(role string) bool { return v.may(access(role)) }
