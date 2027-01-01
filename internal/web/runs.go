// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ErrNoRun means that there is no run with this ID.
var ErrNoRun = errors.New("there is no such run")

// RunsNow is what a page with a button that starts a run has to know.
type RunsNow struct {
	Newest int64 // the newest run, or zero. The form sends it back
	Going  int64 // the run that is being carried out, or zero
}

// RunForm is a run that a person asks for.
type RunForm struct {
	Job    store.RunJob
	Person string
	Newest int64 // from RunsNow. If another run has started since, this one doesn't
	Plan   int64 // to apply

	// For a plan for the rollover.
	ResetGrades []core.Grade
	SchoolYear  int // the year in which it ends, as the person confirmed it, or zero
}

// StartedRun is the run to show after the form.
type StartedRun struct {
	ID  int64
	New bool // false if it isn't the one that the person asked for
}

// RunRow is one run.
type RunRow struct {
	store.ServiceRun
	Going bool // it is being carried out
}

// RunData is a run with what it did.
type RunData struct {
	RunRow
	Now         RunsNow
	Made, Total int             // changes of its plan
	PlanState   planstore.State // empty while it is going, or without a plan
	Skips       []SkipRow
	// NewPasswords means that the run changed accounts and its plan gave students new
	// passwords.
	NewPasswords bool
}

// SkipRow is an account or OU that the run did not do everything for.
type SkipRow struct {
	preview.Student
	store.RunSkip
}

// GoOn reports whether the run's plan has started, or should have, and can go on.
func (d *RunData) GoOn() bool { return (d.IsApply() || d.Made > 0) && canApply(d.PlanState) }

// IsApply reports whether the run was to change accounts.
func (d *RunData) IsApply() bool { return d.Job == store.JobApply }

// Lines is the detail, which can have several lines.
func (d *RunData) Lines() []string { return strings.Split(d.Detail, "\n") }

// canApply reports whether a plan can be applied, or go on.
func canApply(state planstore.State) bool {
	switch state {
	case planstore.StateReady, planstore.StateApproved, planstore.StateApplying, planstore.StatePartial:
		return true
	}
	return false
}

// runNowPath is the page of a run that loads itself again and again. That doesn't
// count as use of the sign-in, or an open page would keep someone signed in.
const runNowPath = "/runs/{id}/now"

// byItself reports whether the page sent the request, and not the person.
func byItself(r *http.Request) bool { return r.Pattern == "GET "+runNowPath }

type runsPage struct {
	Runs  []RunRow
	Pager pager
}

func (s *Server) runsPage(w http.ResponseWriter, r *http.Request, v visitor) {
	runs, err := s.Office.Runs(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Runs", err)
		return
	}
	var data runsPage
	data.Runs, data.Pager = paginate(runs, r.URL)
	s.render(w, http.StatusOK, "runs.html", page{Title: "Runs", Visitor: v, At: "/runs", Data: data})
}

type runPage struct {
	*RunData
	Rows  []SkipRow
	Pager pager
}

func (s *Server) runPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showRun(w, r, v, http.StatusOK, doneNote(r))
}

func (s *Server) showRun(w http.ResponseWriter, r *http.Request, v visitor, status int, note string) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var data *RunData
	if err == nil {
		data, err = s.Office.Run(r.Context(), id)
	} else {
		err = ErrNoRun
	}
	switch {
	case errors.Is(err, ErrNoRun):
		s.render(w, http.StatusNotFound, "message.html", page{Title: "There is no such run", Visitor: v, At: "/runs", Note: "The list of runs has every run of the service."})
		return
	case err != nil:
		s.cantRead(w, r, v, fmt.Sprintf("Run %d", id), err)
		return
	}
	if byItself(r) && !data.Going {
		w.Header().Set("HX-Refresh", "true") // the whole page changes once the run has ended
	}
	if !data.Going && (note == done["started"] || note == done["stopping"]) {
		note = "" // it is over by now
	}
	p := runPage{RunData: data}
	p.Rows, p.Pager = paginate(data.Skips, &url.URL{Path: fmt.Sprintf("/runs/%d", id), RawQuery: r.URL.RawQuery})
	s.render(w, status, "run.html", page{Title: fmt.Sprintf("Run %d", id), Visitor: v, At: "/runs", Note: note, Data: p})
}

// startRun asks for a run and opens its page. If nothing was started, show shows the
// page with the form again.
func (s *Server) startRun(w http.ResponseWriter, r *http.Request, v visitor, form RunForm, show func(status int, note string)) {
	form.Person = v.Name
	newest, err := strconv.ParseInt(r.PostFormValue("newest"), 10, 64)
	if err != nil {
		show(http.StatusBadRequest, "The form is not complete. Nothing was started.")
		return
	}
	form.Newest = newest
	var run StartedRun
	status, note := s.change(w, r, func(ctx context.Context) (err error) {
		run, err = s.Office.StartRun(ctx, form)
		return err
	})
	if note != "" {
		show(status, note)
		return
	}
	word := "started"
	if !run.New {
		word = "other"
	}
	http.Redirect(w, r, fmt.Sprintf("/runs/%d?done=%s", run.ID, word), http.StatusSeeOther)
}

func (s *Server) makePlan(w http.ResponseWriter, r *http.Request, v visitor) {
	s.startRun(w, r, v, RunForm{Job: store.JobPlan}, func(status int, note string) { s.showHome(w, r, v, status, note) })
}

func (s *Server) applyPlan(w http.ResponseWriter, r *http.Request, v visitor) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.showPlan(w, r, v, http.StatusNotFound, "", "", "") // says that there is none
		return
	}
	s.startRun(w, r, v, RunForm{Job: store.JobApply, Plan: id}, func(status int, note string) { s.showPlan(w, r, v, status, note, "", "") })
}

func (s *Server) previewRollover(w http.ResponseWriter, r *http.Request, v visitor) {
	form, note := RunForm{Job: store.JobRolloverPlan}, ""
	show := func(status int, note string) { s.showRollover(w, r, v, status, note) }
	_ = r.ParseForm() // what is missing then is noticed below
	if grades := r.PostForm["grade"]; len(grades) > 0 {
		var err error
		if form.ResetGrades, err = rollover.ParseGrades(strings.Join(grades, ",")); err != nil {
			note = "Choose grades from the list. Nothing was started."
		}
	}
	if year := r.PostFormValue("school-year"); year != "" {
		var err error
		if form.SchoolYear, err = strconv.Atoi(year); err != nil {
			note = "The school year is not a number. Nothing was started."
		}
	}
	if note != "" {
		show(http.StatusBadRequest, note)
		return
	}
	s.startRun(w, r, v, form, show)
}

func (s *Server) finishRollover(w http.ResponseWriter, r *http.Request, v visitor) {
	reason := oneLine(r.PostFormValue("reason"))
	if reason == "" {
		s.showRollover(w, r, v, http.StatusBadRequest, "Give a reason of at most 500 characters. Nothing was changed.")
		return
	}
	status, note := s.change(w, r, func(ctx context.Context) error { return s.Office.FinishRollover(ctx, v.Name, reason) })
	if note != "" {
		s.showRollover(w, r, v, status, note)
		return
	}
	http.Redirect(w, r, "/rollover?done=finished", http.StatusSeeOther)
}

func (s *Server) stopRun(w http.ResponseWriter, r *http.Request, v visitor) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.showRun(w, r, v, http.StatusNotFound, "") // says that there is none
		return
	}
	status, note := s.change(w, r, func(ctx context.Context) error { return s.Office.StopRun(ctx, v.Name, id) })
	if note != "" {
		s.showRun(w, r, v, status, note)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/runs/%d?done=stopping", id), http.StatusSeeOther)
}

// gradeChoice is a box on the rollover page.
type gradeChoice struct {
	Grade   string
	Already bool // an earlier plan for this rollover has it
}

func gradeChoices(already string) []gradeChoice {
	all, _ := rollover.ParseGrades("all") // never fails
	var choices []gradeChoice
	for _, g := range all {
		choices = append(choices, gradeChoice{g.String(), slices.Contains(strings.Split(already, ","), g.String())})
	}
	return choices
}
