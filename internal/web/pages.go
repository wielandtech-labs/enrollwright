// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
)

var (
	//go:embed pages/*.html
	pageFiles embed.FS
	//go:embed static/style.css
	styleSheet []byte

	pages = template.Must(template.ParseFS(pageFiles, "pages/*.html"))
)

// page is what the templates can show.
type page struct {
	Title    string
	Note     string
	Visitor  visitor
	Provider string // on the sign-in page
	Start    string
	Token    string // on the emergency page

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

func (s *Server) home(w http.ResponseWriter, _ *http.Request, v visitor) {
	s.render(w, http.StatusOK, "home.html", page{Title: "Home", Visitor: v})
}

func (s *Server) style(w http.ResponseWriter, _ *http.Request, _ visitor) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(styleSheet) // the browser may be gone
}
