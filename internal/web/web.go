// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
)

// The kinds of audit events that signing in makes.
const (
	KindSignIn     audit.Kind = "sign_in"
	KindSignInLink audit.Kind = "sign_in_link" // an emergency link was created
)

// maxBody is far more than any form here needs.
const maxBody = 64 << 10

// Options is what a Server needs.
type Options struct {
	Settings     config.DashboardServer
	ClientSecret core.Secret
	// Access returns who has which role in the settings as they are now. It is
	// called for every request, so that a change applies at once. If it fails,
	// nobody gets in.
	Access func() (config.Access, error)
	// Record saves an audit event. If it fails, the sign-in fails too.
	Record func(context.Context, audit.Event) error
	// UseLink uses up an emergency link and returns who created it. If the link
	// is not valid, the error matches store.ErrLinkNotValid.
	UseLink func(ctx context.Context, token string) (createdBy string, err error)
	// HelpDesk does the work behind the password pages.
	HelpDesk HelpDesk
	// Sheets does the work behind the password sheets.
	Sheets Sheets
	// Healthy answers /healthz. Anyone may ask, so it must be fast. Without it, the
	// answer is always yes.
	Healthy func() bool
	// Office does the work behind the other pages.
	Office Office
	// Metrics returns the numbers for a monitoring tool, as metrics.ContentType. Nil
	// means that there is no such page.
	Metrics func(context.Context) ([]byte, error)
	// MetricsToken is what the tool has to send. Needed with Metrics.
	MetricsToken core.Secret

	Version   string // shown on every page
	SourceURL string // the exact source of this build, which every page links to
	Now       func() time.Time
	Log       *log.Logger // gets no names or tokens
}

// Server is the dashboard's http.Handler.
type Server struct {
	Options
	handler  http.Handler
	provider *provider
	sessions sessions
	// usualPort means that the address is https:// without a port.
	usualPort bool
	flows     flows
	failures  [failureKinds]failureCount
	tickets   tickets
}

// New checks the options and returns the dashboard. It does not contact the
// sign-in provider yet, so that the dashboard starts without the internet.
func New(o Options) (*Server, error) {
	source, err := url.Parse(o.SourceURL)
	if err != nil || (source.Scheme != "https" && source.Scheme != "http") || source.Host == "" {
		return nil, errors.New("the dashboard needs a link to its source code")
	}
	if o.Metrics != nil {
		if err := CheckMetricsToken(o.MetricsToken); err != nil {
			return nil, err
		}
	}
	p, err := newProvider(o)
	if err != nil {
		return nil, err
	}
	address, err := url.Parse(o.Settings.URL)
	if err != nil {
		return nil, err
	}
	s := &Server{Options: o, provider: p, flows: newFlows(), tickets: tickets{pause: doubleClick}, usualPort: address.Scheme == "https" && address.Port() == ""}
	mux, err := s.mux(s.routes())
	if err != nil {
		return nil, err
	}
	s.handler = mux
	return s, nil
}

// access says who may use a route. Its zero value is not valid, so a route
// without a choice stops the program from starting.
type access string

const (
	public         = access("public") // no sign-in needed
	accessViewer   = access(config.RoleViewer)
	accessOperator = access(config.RoleOperator)
	accessAdmin    = access(config.RoleAdmin)
	accessAnyRole  = access("any role")
	accessReset    = access("reset") // may reset and print passwords, in at least one school
	accessToken    = access("token") // only a program that sends MetricsToken, and no person
)

// ranks orders the roles in which each one may do what those before it may. A
// role that isn't here, such as helpdesk, gets no access through its rank.
var ranks = map[access]int{accessViewer: 1, accessOperator: 2, accessAdmin: 3}

type route struct {
	method, path string
	access       access
	handle       func(http.ResponseWriter, *http.Request, visitor)
}

// visitor is the person who made a request. It is empty on a public route.
type visitor struct {
	Name string
	Role config.Role // the highest one
	ID   string      // from the provider
	// Desk is the schools where the person may reset and print passwords.
	Desk helpdesk.Scope
}

// may reports whether the person has access.
func (v visitor) may(need access) bool {
	switch need {
	case accessAnyRole:
		return v.Role != ""
	case accessReset:
		return v.Desk.Any()
	}
	return ranks[need] > 0 && ranks[access(v.Role)] >= ranks[need]
}

// visitorFor returns what the settings let someone do. Without a role, ok is false.
func visitorFor(who identity, a config.Access) (v visitor, ok bool) {
	v = visitor{Name: who.name, ID: who.id, Role: roleOf(who, a.Roles)}
	for _, desk := range a.HelpDesk {
		if who.isMember(desk.Member) {
			v.Desk.Schools = append(v.Desk.Schools, desk.Schools...)
		}
	}
	slices.Sort(v.Desk.Schools)
	v.Desk.Schools = slices.Compact(v.Desk.Schools)
	if v.Role == config.RoleAdmin {
		v.Desk = helpdesk.Scope{All: true}
	}
	if v.Role == "" && v.Desk.Any() {
		v.Role = config.RoleHelpdesk
	}
	return v, v.Role != ""
}

// routes lists everything the dashboard serves. A GET must not change anything.
func (s *Server) routes() []route {
	routes := []route{
		{"GET", "/{$}", accessAnyRole, s.home},
		{"GET", "/plans", accessViewer, s.plansPage},
		{"GET", "/plans/{id}", accessViewer, s.planPage},
		{"GET", "/plans/{id}/review", accessViewer, s.planReviewPage},
		{"POST", "/plans/{id}/approve", accessOperator, s.approvePlan},
		{"POST", "/plans/{id}/reject", accessOperator, s.rejectPlan},
		{"POST", "/plans/new", accessOperator, s.makePlan},
		{"POST", "/plans/{id}/apply", accessOperator, s.applyPlan},
		{"GET", "/runs", accessViewer, s.runsPage},
		{"GET", "/runs/{id}", accessViewer, s.runPage},
		{"GET", runNowPath, accessViewer, s.runPage},
		{"POST", "/runs/{id}/stop", accessOperator, s.stopRun},
		{"GET", "/pending", accessViewer, s.pendingPage},
		{"GET", "/holds", accessViewer, s.holdsPage},
		{"POST", "/holds/add", accessOperator, s.addHold},
		{"GET", "/holds/end", accessOperator, s.endHoldPage},
		{"POST", "/holds/end", accessOperator, s.endHold},
		{"GET", "/review", accessViewer, s.reviewPage},
		{"GET", "/rollover", accessViewer, s.rolloverPage},
		{"POST", "/rollover/preview", accessOperator, s.previewRollover},
		{"POST", "/rollover/finish", accessOperator, s.finishRollover},
		{"GET", "/audit", accessViewer, s.auditPage},
		{"GET", "/targets", accessViewer, s.targetsPage},
		{"POST", "/targets/switch", accessAdmin, s.switchTarget},
		{"GET", "/passwords", accessReset, s.searchPage},
		{"POST", "/passwords", accessReset, s.search},
		{"POST", "/passwords/confirm", accessReset, s.confirmPage},
		{"POST", "/passwords/reset", accessReset, s.resetPassword},
		{"GET", "/sheets", accessReset, s.sheetsPage},
		{"POST", "/sheets/open", accessReset, s.openSheet},
		// For someone who loads the address of a form's answer again.
		{"GET", "/plans/{id}/approve", accessViewer, s.planPage},
		{"GET", "/plans/{id}/reject", accessViewer, s.planPage},
		{"GET", "/plans/new", accessViewer, s.home},
		{"GET", "/plans/{id}/apply", accessViewer, s.planPage},
		{"GET", "/runs/{id}/stop", accessViewer, s.runPage},
		{"GET", "/rollover/preview", accessViewer, s.rolloverPage},
		{"GET", "/rollover/finish", accessViewer, s.rolloverPage},
		{"GET", "/holds/add", accessViewer, s.holdsPage},
		{"GET", "/targets/switch", accessViewer, s.targetsPage},
		{"GET", "/passwords/confirm", accessReset, s.searchPage},
		{"GET", "/passwords/reset", accessReset, s.searchPage},
		{"GET", "/sheets/open", accessReset, s.sheetsPage},
		{"GET", "/sign-in", public, s.signInPage},
		{"GET", "/auth/start", public, s.startSignIn},
		{"GET", "/auth/callback", public, s.finishSignIn},
		{"POST", "/sign-out", public, s.signOut},
		{"GET", "/local-login", public, s.localLoginPage},
		{"POST", "/local-login", public, s.localLogin},
		{"GET", healthPath, public, s.health},
		{"GET", "/static/style.css", public, s.style},
		{"GET", "/static/htmx.min.js", public, s.script},
		{"", "/", public, s.notFound},
	}
	if s.Metrics != nil {
		routes = append(routes, route{"GET", metricsPath, accessToken, s.metrics})
	}
	return routes
}

// mux is the only place that registers handlers.
func (s *Server) mux(routes []route) (*http.ServeMux, error) {
	mux := http.NewServeMux()
	for _, r := range routes {
		if r.access != public && r.access != accessAnyRole && r.access != accessReset && r.access != accessToken && ranks[r.access] == 0 {
			return nil, fmt.Errorf("the page %s %s does not say who may use it", r.method, r.path)
		}
		mux.HandleFunc(strings.TrimSpace(r.method+" "+r.path), func(w http.ResponseWriter, req *http.Request) {
			var v visitor
			switch r.access {
			case public:
			case accessToken:
				if !s.hasToken(req) {
					w.Header().Set("WWW-Authenticate", "Bearer")
					http.Error(w, "This page needs the token that is stored as "+MetricsTokenName+".", http.StatusUnauthorized)
					return
				}
			default:
				var ok bool
				if v, ok = s.authorize(w, req, r.access); !ok {
					return
				}
			}
			r.handle(w, req, v)
		})
	}
	return mux, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	// Not no-referrer, which would also hide the Origin of our own forms.
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	// Browsers apply this to every port, so with a port in the address it could
	// break something else on the same server.
	if s.usualPort {
		h.Set("Strict-Transport-Security", "max-age=604800")
	}

	// A monitor may ask by IP address. The answer has nothing that another website
	// could not find out by itself.
	if !s.rightHost(r.Host) && r.URL.Path != healthPath {
		s.message(w, http.StatusMisdirectedRequest, "Wrong address", "Open the dashboard at "+s.Settings.URL+".")
		return
	}
	if !s.sameOrigin(r) {
		s.message(w, http.StatusForbidden, "Request refused", "This request came from another website. Nothing was changed.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	s.handler.ServeHTTP(w, r)
}

const healthPath = "/healthz"

// health says only whether the service can work, because there is no sign-in.
func (s *Server) health(w http.ResponseWriter, _ *http.Request, _ visitor) {
	status, text := http.StatusOK, `{"status":"ok"}`
	if s.Healthy != nil && !s.Healthy() {
		status, text = http.StatusServiceUnavailable, `{"status":"failing"}`
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n")) // the monitor may be gone
}

// rightHost stops another website from reaching the dashboard under its own
// name, by pointing that name at this server.
func (s *Server) rightHost(host string) bool {
	scheme, want, _ := strings.Cut(s.Settings.URL, "://")
	usual := ":443"
	if scheme == "http" {
		usual = ":80"
	}
	return strings.TrimSuffix(strings.ToLower(host), usual) == want
}

// sameOrigin refuses requests that another website made a browser send. Unlike
// http.CrossOriginProtection, it also refuses those that don't say where they
// came from, which no current browser sends.
func (s *Server) sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	return r.Header.Get("Origin") == s.Settings.URL
}

// authorize returns the person behind a request if they have the role. If not,
// it answers the request itself.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, need access) (visitor, bool) {
	reading := r.Method == http.MethodGet || r.Method == http.MethodHead
	now := s.Now()
	id, sess, ok := s.session(r, now)
	if !ok {
		if reading {
			sendTo(w, r, "/sign-in?"+nextQuery(r))
		} else {
			s.message(w, http.StatusForbidden, "Sign in again", "Your session has ended. Nothing was changed.")
		}
		return visitor{}, false
	}

	v := visitor{Name: sess.who.name, ID: sess.who.id, Role: config.RoleAdmin, Desk: helpdesk.Scope{All: true}}
	if !sess.emergency {
		settings, err := s.Access()
		if err != nil {
			s.Log.Print("nobody can use the dashboard, because its roles can't be read: ", err)
			s.message(w, http.StatusServiceUnavailable, "The settings can't be used",
				"Until they are fixed, nobody can use the dashboard. On the server, run “enrollwright config check”. "+
					"If the dashboard's address or sign-in settings changed, restart Enrollwright.")
			return visitor{}, false
		}
		if v, ok = visitorFor(sess.who, settings); !ok {
			s.sessions.remove(id)
			clearCookie(w, sessionCookie)
			s.record(r.Context(), audit.Event{Kind: KindSignIn, Person: sess.who.name, Result: audit.ResultRefused,
				Reason: "signed out, because this person no longer has a role"})
			s.noAccess(w)
			return visitor{}, false
		}
		// The provider has to confirm the sign-in from time to time. A form gets
		// a few more minutes, because it can't be sent again afterwards.
		age := now.Sub(sess.checked)
		if reading && age >= recheckAfter {
			sendTo(w, r, "/auth/start?silent=1&"+nextQuery(r))
			return visitor{}, false
		}
		if age >= recheckLimit {
			s.message(w, http.StatusForbidden, "Try again",
				"Your sign-in has to be confirmed first. Nothing was changed. Go back, reload the page and try again.")
			return visitor{}, false
		}
	}
	if !v.may(need) {
		s.message(w, http.StatusForbidden, "Not allowed", "Your role, "+string(v.Role)+", can't do this.")
		return visitor{}, false
	}
	return v, true
}

// sendTo makes the browser open another address. A script can't follow a redirect to
// the sign-in provider, so htmx is told to open it as a page.
func sendTo(w http.ResponseWriter, r *http.Request, address string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", address)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, address, http.StatusSeeOther)
}

// roleOf returns the highest role with a rank that the settings give someone, or "".
func roleOf(who identity, roles map[config.Role][]string) config.Role {
	var best config.Role
	for role, members := range roles {
		if ranks[access(role)] <= ranks[access(best)] {
			continue
		}
		for _, member := range members {
			if who.isMember(member) {
				best = role
				break
			}
		}
	}
	return best
}

// nextQuery makes signing in return to this page.
func nextQuery(r *http.Request) string {
	if r.Method != http.MethodGet {
		return ""
	}
	return url.Values{"next": {r.URL.RequestURI()}}.Encode()
}

// localPath returns the path if it stays on this server, and "/" if not.
func localPath(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || len(next) > 1024 ||
		!strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, `\`) {
		return "/"
	}
	return next
}

// record saves an audit event and reports whether that worked.
func (s *Server) record(ctx context.Context, e audit.Event) bool {
	// Someone who closes the page must not keep the event out of the log.
	if err := s.Record(context.WithoutCancel(ctx), e); err != nil {
		s.Log.Print("can't save an event in the audit log: ", err)
		return false
	}
	return true
}
