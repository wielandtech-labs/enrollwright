// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
)

type pendingPage struct {
	Filters filters
	Rows    []PendingRow
	Pager   pager
}

func (s *Server) pendingPage(w http.ResponseWriter, r *http.Request, v visitor) {
	rows, err := s.Office.Pending(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Pending disables", err)
		return
	}
	var p pendingPage
	rows, c := newChoice(rows, r.URL, "school", "School", func(row PendingRow) string { return row.School }, same)
	p.Filters = filters{r.URL.Path, []choice{c}}
	p.Rows, p.Pager = paginate(rows, r.URL)
	s.render(w, http.StatusOK, "pending.html", page{Title: "Pending disables", Visitor: v, At: "/pending", Data: p})
}

type holdsPage struct {
	*HoldsData
	Rows  []HoldRow
	Pager pager
	Form  HoldForm // to add a hold
}

func (s *Server) holdsPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showHolds(w, r, v, http.StatusOK, doneNote(r), HoldForm{Number: r.URL.Query().Get("student")})
}

func (s *Server) showHolds(w http.ResponseWriter, r *http.Request, v visitor, status int, note string, form HoldForm) {
	data, err := s.Office.Holds(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Holds", err)
		return
	}
	p := holdsPage{HoldsData: data, Form: form}
	p.Rows, p.Pager = paginate(data.Holds, &url.URL{Path: "/holds", RawQuery: r.URL.RawQuery})
	s.render(w, status, "holds.html", page{Title: "Holds", Visitor: v, At: "/holds", Note: note, Data: p})
}

// holdForm reads the form. If something is missing, problem says what.
func holdForm(r *http.Request, v visitor, until bool) (form HoldForm, problem string) {
	form = HoldForm{Person: v.Name, Number: strings.TrimSpace(r.PostFormValue("student")), Until: r.PostFormValue("until"), Reason: r.PostFormValue("reason")}
	switch {
	case form.Number == "":
		problem = "Give a student number."
	case until && form.Until == "":
		problem = "Give the last day of the hold."
	case strings.TrimSpace(form.Reason) == "":
		problem = "Give a reason."
	case oneLine(form.Reason) == "":
		problem = "The reason is too long."
	default:
		form.Reason = oneLine(form.Reason)
		return form, ""
	}
	return form, problem + " Nothing was changed."
}

func (s *Server) addHold(w http.ResponseWriter, r *http.Request, v visitor) {
	form, note := holdForm(r, v, true)
	status := http.StatusBadRequest
	if note == "" {
		status, note = s.change(w, r, func(ctx context.Context) error { return s.Office.AddHold(ctx, form) })
	}
	if note != "" {
		s.showHolds(w, r, v, status, note, form)
		return
	}
	http.Redirect(w, r, "/holds?done=held", http.StatusSeeOther)
}

type endHoldPage struct {
	Hold   HoldRow
	Reason string
}

func (s *Server) endHoldPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showEndHold(w, r, v, http.StatusOK, "", HoldForm{Number: r.URL.Query().Get("student")})
}

func (s *Server) showEndHold(w http.ResponseWriter, r *http.Request, v visitor, status int, note string, form HoldForm) {
	data, err := s.Office.Holds(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "End a hold", err)
		return
	}
	i := slices.IndexFunc(data.Holds, func(h HoldRow) bool { return h.Number == form.Number })
	if i < 0 {
		s.showHolds(w, r, v, http.StatusNotFound, "This student has no hold. It may have ended already.", HoldForm{})
		return
	}
	s.render(w, status, "end-hold.html", page{Title: "End a hold", Visitor: v, At: "/holds", Note: note, Data: endHoldPage{data.Holds[i], form.Reason}})
}

func (s *Server) endHold(w http.ResponseWriter, r *http.Request, v visitor) {
	form, note := holdForm(r, v, false)
	status := http.StatusBadRequest
	if note == "" {
		status, note = s.change(w, r, func(ctx context.Context) error { return s.Office.EndHold(ctx, form) })
	}
	if note != "" {
		s.showEndHold(w, r, v, status, note, form)
		return
	}
	http.Redirect(w, r, "/holds?done=ended", http.StatusSeeOther)
}

type rolloverPage struct {
	*RolloverData
	Grades  []gradeChoice
	Filters filters
	Rows    []preview.ReviewReport
	Pager   pager
}

func (s *Server) rolloverPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showRollover(w, r, v, http.StatusOK, doneNote(r))
}

func (s *Server) showRollover(w http.ResponseWriter, r *http.Request, v visitor, status int, note string) {
	data, err := s.Office.Rollover(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Rollover", err)
		return
	}
	address := *r.URL
	address.Path = "/rollover" // not that of a form
	list := newReviewPage(data.Exceptions, &address)
	s.render(w, status, "rollover.html", page{Title: fmt.Sprintf("Rollover of %d", data.Year), Visitor: v, At: "/rollover", Note: note,
		Data: rolloverPage{data, gradeChoices(data.ResetGrades), list.Filters, list.Rows, list.Pager}})
}

type auditPage struct {
	*AuditData
	Form  AuditForm
	Older string // the address of the next page, or empty
}

func (s *Server) auditPage(w http.ResponseWriter, r *http.Request, v visitor) {
	q := r.URL.Query()
	form := AuditForm{Number: strings.TrimSpace(q.Get("student")), From: q.Get("from"), To: q.Get("to")}
	form.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64) // zero means the newest
	p := page{Title: "Audit log", Visitor: v, At: "/audit"}
	for _, day := range []string{form.From, form.To} {
		if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
			p.Note = "A day must be a date such as 2027-07-01. Nothing was searched."
			p.Data = auditPage{AuditData: &AuditData{}, Form: form}
			s.render(w, http.StatusBadRequest, "audit.html", p)
			return
		}
	}
	data, err := s.Office.Audit(r.Context(), form)
	if err != nil {
		s.cantRead(w, r, v, p.Title, err)
		return
	}
	show := auditPage{AuditData: data, Form: form}
	if data.More {
		show.Older = withQuery(r.URL, "before", strconv.FormatInt(data.Events[len(data.Events)-1].ID, 10))
	}
	p.Data = show
	s.render(w, http.StatusOK, "audit.html", p)
}

func (s *Server) targetsPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showTargets(w, r, v, http.StatusOK, doneNote(r))
}

func (s *Server) showTargets(w http.ResponseWriter, r *http.Request, v visitor, status int, note string) {
	data, err := s.Office.Targets(r.Context())
	if err != nil {
		s.cantRead(w, r, v, "Targets", err)
		return
	}
	s.render(w, status, "targets.html", page{Title: "Targets", Visitor: v, At: "/targets", Note: note, Data: data})
}

func (s *Server) switchTarget(w http.ResponseWriter, r *http.Request, v visitor) {
	word := r.PostFormValue("to")
	note, status := "", http.StatusBadRequest
	switch {
	case word != "on" && word != "off":
		note = "Choose on or off. Nothing was changed."
	case word == "on" && r.PostFormValue("looked") != "yes":
		note = "Look at a preview or a plan first, then tick the box. Nothing was changed."
	default:
		status, note = s.change(w, r, func(ctx context.Context) error {
			return s.Office.SwitchTarget(ctx, v.Name, config.Target(r.PostFormValue("target")), r.PostFormValue("name"), word == "on")
		})
	}
	if note != "" {
		s.showTargets(w, r, v, status, note)
		return
	}
	http.Redirect(w, r, "/targets?done="+word, http.StatusSeeOther)
}
