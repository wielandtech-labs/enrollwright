// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// planPage is what the page of one plan shows.
type planPage struct {
	*PlanData
	Header  []string // of the summary
	Summary [][]string

	Filters filters
	Rows    []planRow
	Pager   pager
	Reviews int

	// What the person typed, if the form has to be shown again.
	Reason, Accounts string
	// Command goes on with the plan on the command line.
	Command string
}

type planRow struct {
	preview.ChangeReport
	Position int
	Made     bool
}

// CanApprove reports whether the plan waits for approval.
func (p planPage) CanApprove() bool { return p.State == planstore.StateNeedsApproval }

// CanReject reports whether the plan has not started.
func (p planPage) CanReject() bool {
	return p.CanApprove() || p.State == planstore.StateReady || p.State == planstore.StateApproved
}

// MadeCount is how many changes were made.
func (p planPage) MadeCount() int {
	n := 0
	for _, made := range p.Made {
		if made {
			n++
		}
	}
	return n
}

type plansPage struct {
	Plans []planstore.Listed
	Pager pager
}

func (s *Server) plansPage(w http.ResponseWriter, r *http.Request, v visitor) {
	plans, err := s.Office.Plans(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Plans", err)
		return
	}
	var data plansPage
	data.Plans, data.Pager = paginate(plans, r.URL)
	s.render(w, http.StatusOK, "plans.html", page{Title: "Plans", Visitor: v, At: "/plans", Data: data})
}

func (s *Server) planPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showPlan(w, r, v, http.StatusOK, doneNote(r), "", "")
}

// loadPlan returns the plan in the address. If there is none, it answers the request
// itself.
func (s *Server) loadPlan(w http.ResponseWriter, r *http.Request, v visitor) *PlanData {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var data *PlanData
	if err == nil {
		data, err = s.Office.Plan(r.Context(), id)
	} else {
		err = store.ErrNoPlan
	}
	refusal, refused := errors.AsType[Refusal](err)
	switch {
	case errors.Is(err, store.ErrNoPlan):
		s.render(w, http.StatusNotFound, "message.html", page{Title: "There is no such plan", Visitor: v, At: "/plans", Note: "The list of plans has every plan that was saved."})
	case refused:
		s.render(w, http.StatusConflict, "message.html", page{Title: fmt.Sprintf("Plan %d", id), Visitor: v, At: "/plans", Note: string(refusal)})
	case err != nil:
		s.cantRead(w, r, v, fmt.Sprintf("Plan %d", id), err)
	default:
		return data
	}
	return nil
}

func (s *Server) showPlan(w http.ResponseWriter, r *http.Request, v visitor, status int, note, reason, accounts string) {
	data := s.loadPlan(w, r, v)
	if data == nil {
		return
	}
	p := planPage{PlanData: data, Reviews: len(data.Report.Review), Reason: reason, Accounts: accounts}
	p.Header, p.Summary = preview.CountTable(data.Report.Summary)

	rows := make([]planRow, len(data.Report.Changes))
	for i, c := range data.Report.Changes {
		rows[i] = planRow{c, i + 1, data.Made != nil && data.Made[i]}
	}
	// The filters offer what the whole plan has, whatever the others are set to.
	all, address := rows, *r.URL
	address.Path = fmt.Sprintf("/plans/%d", data.ID) // not that of a form
	p.Filters.Path = address.Path
	filter := func(name, label string, value func(planRow) string, show func(string) string) {
		_, c := newChoice(all, &address, name, label, value, show)
		rows, _ = newChoice(rows, &address, name, label, value, show)
		p.Filters.List = append(p.Filters.List, c)
	}
	filter("school", "School", func(c planRow) string { return c.School }, same)
	filter("change", "Change", func(c planRow) string { return string(c.Kind) }, plain)
	filter("target", "Target", func(c planRow) string { return c.Target }, same)
	p.Rows, p.Pager = paginate(rows, &address)

	command := "apply"
	if data.RolloverYear != 0 {
		command = "rollover apply"
	}
	switch data.State {
	case planstore.StateReady, planstore.StateApproved, planstore.StateApplying, planstore.StatePartial:
		p.Command = fmt.Sprintf("enrollwright %s %d", command, data.ID)
	}
	s.render(w, status, "plan.html", page{Title: fmt.Sprintf("Plan %d", data.ID), Visitor: v, At: "/plans", Note: note, Data: p})
}

func (s *Server) approvePlan(w http.ResponseWriter, r *http.Request, v visitor) {
	s.decide(w, r, v, true)
}

func (s *Server) rejectPlan(w http.ResponseWriter, r *http.Request, v visitor) {
	s.decide(w, r, v, false)
}

func (s *Server) decide(w http.ResponseWriter, r *http.Request, v visitor, approve bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.showPlan(w, r, v, http.StatusNotFound, "", "", "") // says that there is none
		return
	}
	typed, accounts := r.PostFormValue("reason"), strings.TrimSpace(r.PostFormValue("accounts"))
	reason, note := oneLine(typed), ""
	d := Decision{Plan: id, Approve: approve, Person: v.Name, Reason: reason, AccountsToTurnOff: -1}
	if n, err := strconv.Atoi(accounts); err == nil {
		d.AccountsToTurnOff = n
	}
	switch {
	case reason == "" && strings.TrimSpace(typed) != "":
		note = "The reason is too long. Nothing was changed."
	case reason == "" && approve:
		note = "Give a reason to approve a plan. Nothing was changed."
	}
	if note != "" {
		s.showPlan(w, r, v, http.StatusBadRequest, note, typed, accounts)
		return
	}
	status, note := s.change(w, r, func(ctx context.Context) error { return s.Office.Decide(ctx, d) })
	if note != "" {
		s.showPlan(w, r, v, status, note, typed, accounts)
		return
	}
	word := "rejected"
	if approve {
		word = "approved"
	}
	http.Redirect(w, r, fmt.Sprintf("/plans/%d?done=%s", id, word), http.StatusSeeOther)
}

// reviewPage is what the pages with review items show.
type reviewPage struct {
	ReviewData
	Plan    int64 // or zero for the last run
	Filters filters
	Rows    []preview.ReviewReport
	Pager   pager
}

func newReviewPage(items []preview.ReviewReport, r *http.Request) reviewPage {
	var p reviewPage
	p.Filters.Path = r.URL.Path
	rows := items
	filter := func(name, label string, value func(preview.ReviewReport) string, show func(string) string) {
		_, c := newChoice(items, r.URL, name, label, value, show)
		rows, _ = newChoice(rows, r.URL, name, label, value, show)
		p.Filters.List = append(p.Filters.List, c)
	}
	filter("kind", "Kind", func(i preview.ReviewReport) string { return string(i.Kind) }, plain)
	filter("school", "School", func(i preview.ReviewReport) string { return i.School }, same)
	p.Rows, p.Pager = paginate(rows, r.URL)
	return p
}

func (s *Server) planReviewPage(w http.ResponseWriter, r *http.Request, v visitor) {
	data := s.loadPlan(w, r, v)
	if data == nil {
		return
	}
	p := newReviewPage(data.Report.Review, r)
	p.Plan, p.At = data.ID, data.CreatedAt
	s.render(w, http.StatusOK, "review.html", page{Title: fmt.Sprintf("Review items of plan %d", data.ID), Visitor: v, At: "/plans", Data: p})
}

func (s *Server) reviewPage(w http.ResponseWriter, r *http.Request, v visitor) {
	data, err := s.Office.Review(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Review items", err)
		return
	}
	p := newReviewPage(data.Items, r)
	p.ReviewData = *data
	s.render(w, http.StatusOK, "review.html", page{Title: "Review items", Visitor: v, At: "/review", Data: p})
}
