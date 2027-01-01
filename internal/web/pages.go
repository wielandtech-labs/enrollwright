// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
)

var (
	//go:embed pages/*.html
	pageFiles embed.FS
	//go:embed static/style.css
	styleSheet []byte
	// See static/README.md.
	//go:embed static/htmx.min.js
	htmx []byte

	pages = template.Must(template.New("").Funcs(helpers).ParseFS(pageFiles, "pages/*.html"))
)

// page is what the templates can show.
type page struct {
	Title    string
	Note     string
	At       string // the link of the menu that this page belongs to
	Visitor  visitor
	Provider string // on the sign-in page
	Start    string
	Token    string // on the emergency page
	Limits   []helpdesk.Limit
	Sheets   sheetNotices // on the home page
	Desk     deskPage
	Data     any // for the pages that only one template shows

	// render fills these in.
	Version, SourceURL string
}

func (s *Server) render(w http.ResponseWriter, status int, name string, p page) {
	p.Version, p.SourceURL = s.Version, s.SourceURL
	var out bytes.Buffer
	if err := pages.ExecuteTemplate(&out, name, p); err != nil {
		s.Log.Printf("can't show %s: %v", name, err)
		http.Error(w, "This page can't be shown.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status >= http.StatusBadRequest {
		w.Header().Set("HX-Refresh", "true") // htmx would show nothing, so it loads the whole page
	}
	w.WriteHeader(status)
	_, _ = out.WriteTo(w) // the browser may be gone
}

func (s *Server) message(w http.ResponseWriter, status int, title, note string) {
	s.render(w, status, "message.html", page{Title: title, Note: note})
}

func (s *Server) noAccess(w http.ResponseWriter) {
	s.message(w, http.StatusForbidden, "No access",
		"You signed in, but your account has no role in Enrollwright. Ask the person who manages it.")
}

func (s *Server) unreachable(w http.ResponseWriter) {
	s.message(w, http.StatusServiceUnavailable, "Can't reach "+s.provider.Label,
		"Try again in a minute. If you need to get in now, someone with access to the server can run “enrollwright web local-login”.")
}

func (s *Server) notSaved(w http.ResponseWriter) {
	s.message(w, http.StatusServiceUnavailable, "You are not signed in",
		"The sign-in could not be saved in the audit log. Enrollwright's output on the server has the reason.")
}

func (s *Server) notFound(w http.ResponseWriter, _ *http.Request, _ visitor) {
	s.message(w, http.StatusNotFound, "Page not found", "There is nothing at this address.")
}

func (s *Server) home(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showHome(w, r, v, http.StatusOK, "")
}

func (s *Server) showHome(w http.ResponseWriter, r *http.Request, v visitor, status int, note string) {
	if v.Role == config.RoleHelpdesk { // nothing else is for them
		http.Redirect(w, r, "/passwords", http.StatusSeeOther)
		return
	}
	p := page{Title: "Home", Visitor: v, At: "/", Note: note}
	if v.may(accessAdmin) {
		var err error
		if p.Limits, err = s.HelpDesk.LimitsReached(r.Context(), s.Now().Add(-limitNotice)); err != nil {
			s.Log.Print("can't look for people who reached the limit of password resets: ", err)
			p.Note += " Enrollwright can't tell whether someone reached the limit of password resets. Its output on the server has the reason."
		}
		opened, err := s.Sheets.SheetsOpened(r.Context(), s.Now().Add(-sheetNotice))
		if err != nil {
			s.Log.Print("can't look for people who opened password sheets: ", err)
			p.Note += " Enrollwright can't tell who opened password sheets. Its output on the server has the reason."
		}
		p.Sheets = sheetNotices{opened[:min(len(opened), maxSheetNotices)], max(0, len(opened)-maxSheetNotices)}
	}
	data, err := s.Office.Home(r.Context())
	if err != nil {
		s.cantRead(w, r, v, p.Title, err)
		return
	}
	p.Data = data
	s.render(w, status, "home.html", p)
}

func (s *Server) style(w http.ResponseWriter, _ *http.Request, _ visitor) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(styleSheet) // the browser may be gone
}

func (s *Server) script(w http.ResponseWriter, _ *http.Request, _ visitor) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(htmx) // the browser may be gone
}
