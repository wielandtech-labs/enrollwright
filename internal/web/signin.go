// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// nobody stands in for the person in the audit log when a sign-in fails. An
// address could belong to a student, and the log can't be cleaned up.
const nobody = "unknown"

func (s *Server) signInPage(w http.ResponseWriter, r *http.Request, _ visitor) {
	s.showSignIn(w, http.StatusOK, localPath(r.URL.Query().Get("next")), "")
}

func (s *Server) showSignIn(w http.ResponseWriter, status int, next, note string) {
	s.render(w, status, "sign-in.html", page{
		Title: "Sign in", Note: note, Provider: s.provider.Label,
		Start: "/auth/start?" + url.Values{"next": {next}}.Encode(),
	})
}

// startSignIn sends the browser to the provider. With silent=1 it confirms the
// current session without asking the person anything.
func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request, _ visitor) {
	query, now := r.URL.Query(), s.Now()
	f := flow{
		State: randomText(), Nonce: randomText(), Verifier: oauth2.GenerateVerifier(),
		Next: localPath(query.Get("next")), Started: now,
	}
	hint := ""
	if query.Get("silent") == "1" {
		_, sess, ok := s.session(r, now)
		if !ok || sess.emergency {
			http.Redirect(w, r, "/sign-in?"+url.Values{"next": {f.Next}}.Encode(), http.StatusSeeOther)
			return
		}
		f.Silent, hint = true, sess.who.name
	}
	address, err := s.provider.startURL(f, hint)
	if err != nil {
		s.unreachable(w)
		return
	}
	clearFlows(w, r)
	setCookie(w, f.cookie(), s.flows.seal(f), int(flowLife/time.Second))
	http.Redirect(w, r, address, http.StatusSeeOther)
}

// finishSignIn handles the browser coming back from the provider.
func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request, _ visitor) {
	query, now := r.URL.Query(), s.Now()
	f, err := s.flows.take(w, r, query.Get("state"), now)
	if err != nil {
		s.recordFailure(r.Context(), failedOther, audit.ResultFailed, err.Error())
		s.showSignIn(w, http.StatusBadRequest, "/", "That sign-in took too long or started in another browser. Try again.")
		return
	}
	who, err := s.provider.finish(r.Context(), f, query.Get("code"), query.Get("error"))
	if err != nil {
		s.signInFailed(w, r, f, err)
		return
	}

	if f.Silent {
		err := errSessionGone // someone who signed out meanwhile stays signed out
		if c, cookieErr := r.Cookie(sessionCookie); cookieErr == nil {
			err = s.sessions.confirm(c.Value, who, f.Started)
		}
		if err != nil {
			if errors.Is(err, errSomeoneElse) {
				s.recordFailure(r.Context(), failedAccount, audit.ResultRefused, err.Error())
			}
			s.endSession(w, r)
			s.showSignIn(w, http.StatusOK, f.Next, "Sign in again to go on.")
			return
		}
		// The next request checks the role.
		http.Redirect(w, r, f.Next, http.StatusSeeOther)
		return
	}

	settings, err := s.Access()
	if err != nil {
		s.Log.Print("can't sign anyone in, because the roles can't be read: ", err)
		s.recordFailure(r.Context(), failedAccount, audit.ResultFailed, "the settings can't be used")
		s.message(w, http.StatusServiceUnavailable, "The settings can't be used",
			"Nobody can sign in until they are fixed. On the server, run “enrollwright config check”.")
		return
	}
	v, ok := visitorFor(who, settings)
	if !ok {
		// The ID lets an admin look the person up, and holds no name.
		s.recordFailure(r.Context(), failedAccount, audit.ResultRefused, "no role for "+who.id)
		s.endSession(w, r)
		s.noAccess(w)
		return
	}
	if !s.record(r.Context(), audit.Event{Kind: KindSignIn, Person: who.name, Result: audit.ResultOK,
		Reason: "signed in as " + string(v.Role) + ", " + who.id}) {
		s.notSaved(w)
		return
	}
	s.startSession(w, r, session{who: who, started: now, seen: now, checked: f.Started})
	http.Redirect(w, r, f.Next, http.StatusSeeOther)
}

func (s *Server) signInFailed(w http.ResponseWriter, r *http.Request, f flow, err error) {
	problem, isRefusal := errors.AsType[*signInError](err)
	if f.Silent {
		// Otherwise an account that was just closed could go on.
		s.endSession(w, r)
		if isRefusal && problem.needsPerson {
			s.showSignIn(w, http.StatusOK, f.Next, "Sign in again to go on.")
			return
		}
	}
	if !isRefusal {
		s.recordFailure(r.Context(), failedOther, audit.ResultTemporaryFailure, errUnreachable.Error())
		s.unreachable(w)
		return
	}
	s.recordFailure(r.Context(), failedOther, audit.ResultRefused, problem.reason)
	s.message(w, http.StatusForbidden, "You are not signed in",
		"The sign-in was refused. Use your school account. If it keeps failing, an administrator can find the reason with “enrollwright audit search”.")
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request, _ visitor) {
	s.endSession(w, r)
	http.Redirect(w, r, "/sign-in", http.StatusSeeOther)
}

func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.remove(c.Value)
		clearCookie(w, sessionCookie)
	}
}

// LocalLoginURL returns the emergency link for a token.
func LocalLoginURL(base, token string) string {
	return base + "/local-login?" + url.Values{"token": {token}}.Encode()
}

// NewLinkToken returns a token for an emergency link.
func NewLinkToken() string { return randomText() }

// localLoginPage does not use the link up. Mail and chat programs open links by
// themselves, and a person has to press the button.
func (s *Server) localLoginPage(w http.ResponseWriter, r *http.Request, _ visitor) {
	s.render(w, http.StatusOK, "local-login.html", page{Title: "Emergency access", Token: r.URL.Query().Get("token")})
}

func (s *Server) localLogin(w http.ResponseWriter, r *http.Request, _ visitor) {
	createdBy, err := s.UseLink(r.Context(), r.PostFormValue("token"))
	if errors.Is(err, store.ErrLinkNotValid) {
		s.recordFailure(r.Context(), failedLink, audit.ResultRefused, "an emergency link was not valid")
		s.message(w, http.StatusForbidden, "This link does not work",
			"It was already used or is more than ten minutes old. Make a new one on the server with “enrollwright web local-login”.")
		return
	}
	if err != nil {
		if r.Context().Err() == nil { // else the browser left, which anyone can repeat
			s.Log.Print(err)
		}
		s.notSaved(w)
		return
	}
	who := identity{id: "emergency", name: "emergency link from " + createdBy}
	if !s.record(r.Context(), audit.Event{Kind: KindSignIn, Person: who.name, Result: audit.ResultOK,
		Reason: "signed in as admin with an emergency link"}) {
		s.notSaved(w)
		return
	}
	now := s.Now()
	s.startSession(w, r, session{who: who, emergency: true, started: now, seen: now})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

const (
	failureWindow = time.Hour
	failureLimit  = 100
)

// failureCount limits how many failed sign-ins are recorded, because anyone who
// can reach the dashboard can cause them and events are never deleted.
type failureCount struct {
	mu    sync.Mutex
	since time.Time
	n     int
}

// failure is a kind of failed sign-in. Each has its own limit, so that strangers
// can't keep a failure by someone with a district account out of the log.
type failure int

const (
	failedOther   failure = iota
	failedAccount         // with an account that belongs to the district
	failedLink            // with an emergency link
	failedStudent         // not a sign-in, but a request for a student of another school
	failureKinds
)

func (c *failureCount) next(now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.since) >= failureWindow {
		c.since, c.n = now, 0
	}
	c.n++
	return c.n
}

func (s *Server) recordFailure(ctx context.Context, kind failure, result audit.Result, reason string) {
	switch n := s.failures[kind].next(s.Now()); {
	case n > failureLimit:
		return
	case n == failureLimit:
		result, reason = audit.ResultRefused, "too many failures of this kind, so the next ones are not recorded, for up to an hour: "+reason
	}
	s.record(ctx, audit.Event{Kind: KindSignIn, Person: nobody, Result: result, Reason: reason})
}
