// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
)

// HelpDesk finds students and resets their passwords. The errors are those of
// package helpdesk.
type HelpDesk interface {
	Search(ctx context.Context, scope helpdesk.Scope, text string) (found []core.Student, more bool, err error)
	Find(ctx context.Context, scope helpdesk.Scope, number string) (core.Student, error)
	// Reset can also fail with ErrBusy. Its other errors must be safe to log.
	Reset(ctx context.Context, who helpdesk.Person, number string) (*reset.Result, error)
	LimitsReached(ctx context.Context, since time.Time) ([]helpdesk.Limit, error)
}

// ErrBusy means that a run or another reset has the database. Nothing was changed.
var ErrBusy = errors.New("a run or another reset is using the database")

const (
	// limitNotice is how long the home page tells admins that someone reached the
	// limit.
	limitNotice = 24 * time.Hour

	// ticketLife is how long someone can look at a student before the reset.
	ticketLife = 15 * time.Minute
	// resetTime is the longest that a reset may take. It reads every account of
	// every directory first.
	resetTime = 10 * time.Minute
	// resultLife is how long a password that no browser got yet stays in memory.
	resultLife = 5 * time.Minute
	// doubleClick is the least time that an answer takes. The second click of a
	// double click makes the browser drop the answer to the first one, so the
	// password must not be in that.
	doubleClick = time.Second
)

// deskPage is what the password pages show.
type deskPage struct {
	Query    string
	Searched bool
	Students []core.Student
	More     bool

	Student core.Student // on the confirm page
	Ticket  string

	Result   *reset.Result
	Password string
	NotSaved bool
}

// Active reports whether a student's password can be reset.
func (deskPage) Active(s core.Student) bool { return s.Status == core.StatusActive }

// TargetLabel is what staff call a directory.
func (deskPage) TargetLabel(target config.Target) string {
	switch target {
	case config.TargetAD:
		return "Active Directory"
	case config.TargetEntra:
		return "Microsoft Entra"
	case config.TargetGoogle:
		return "Google"
	}
	return string(target)
}

func (s *Server) searchPage(w http.ResponseWriter, _ *http.Request, v visitor) {
	s.showSearch(w, http.StatusOK, v, "")
}

func (s *Server) showSearch(w http.ResponseWriter, status int, v visitor, note string) {
	s.render(w, status, "passwords.html", page{Title: "Reset a password", Visitor: v, Note: note})
}

// search is a POST, so that names stay out of the browser's history and the logs of
// a proxy.
func (s *Server) search(w http.ResponseWriter, r *http.Request, v visitor) {
	text := strings.TrimSpace(r.PostFormValue("q"))
	if text == "" {
		s.showSearch(w, http.StatusOK, v, "Type a student number, a username or a name.")
		return
	}
	found, more, err := s.HelpDesk.Search(r.Context(), v.Desk, text)
	if err != nil {
		s.deskFailed(w, r, v, err)
		return
	}
	s.render(w, http.StatusOK, "passwords.html", page{Title: "Reset a password", Visitor: v,
		Desk: deskPage{Query: text, Searched: true, Students: found, More: more}})
}

func (s *Server) deskFailed(w http.ResponseWriter, r *http.Request, v visitor, err error) {
	if r.Context().Err() == nil { // else the browser left
		s.Log.Print("can't look up a student: ", err)
	}
	s.showSearch(w, http.StatusServiceUnavailable, v, "The students can't be read now. Enrollwright's output on the server has the reason.")
}

func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request, v visitor) {
	s.showConfirm(w, r, v, http.StatusOK, r.PostFormValue("student"), "")
}

func (s *Server) showConfirm(w http.ResponseWriter, r *http.Request, v visitor, status int, number, note string) {
	student, err := s.HelpDesk.Find(r.Context(), v.Desk, number)
	switch {
	case errors.Is(err, helpdesk.ErrNotFound), errors.Is(err, helpdesk.ErrOtherSchool):
		if errors.Is(err, helpdesk.ErrOtherSchool) {
			s.recordOtherSchool(r.Context(), v, number)
		}
		s.noStudent(w, v)
		return
	case err != nil:
		s.deskFailed(w, r, v, err)
		return
	}
	p := page{Title: "Is this the right student?", Visitor: v, Note: note, Desk: deskPage{Student: student}}
	if p.Desk.Active(student) {
		p.Desk.Ticket = s.tickets.add(sessionID(r), number, s.Now())
	}
	s.render(w, status, "confirm.html", p)
}

// noStudent says the same whether the student exists in another school or not at all.
func (s *Server) noStudent(w http.ResponseWriter, v visitor) {
	s.showSearch(w, http.StatusNotFound, v, "There is no such student in your schools.")
}

// recordOtherSchool saves that someone asked for a student whom no page of theirs
// has a button for.
func (s *Server) recordOtherSchool(ctx context.Context, v visitor, number string) {
	if s.failures[failedStudent].next(s.Now()) > failureLimit {
		return
	}
	s.record(ctx, audit.Event{Kind: helpdesk.KindReset, StudentNumber: number, Person: v.Name, Result: audit.ResultRefused,
		Reason: helpdesk.ErrOtherSchool.Error() + ", " + v.ID})
}

// resetPassword answers the form of the confirm page. The browser sends the form
// again if someone refreshes the answer, so each form resets one password only, and
// its password is shown once.
func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request, v visitor) {
	used := func() {
		s.showSearch(w, http.StatusConflict, v,
			"This form was used already or is too old. A password is never shown twice. If you didn't see it, find the student and reset it again.")
	}
	// The server's usual limits are too short for this. Not every
	// ResponseWriter has them.
	limit := time.Now().Add(resetTime + time.Minute)
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(limit)
	_ = control.SetWriteDeadline(limit)

	t := s.tickets.use(r.PostFormValue("ticket"), sessionID(r), s.Now(), func(number string) (*reset.Result, error) {
		// It goes on if the browser leaves.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), resetTime)
		defer cancel()
		return s.runReset(ctx, helpdesk.Person{Name: v.Name, ID: v.ID, Scope: v.Desk}, number)
	})
	if t == nil {
		used()
		return
	}
	select {
	case <-t.done:
	case <-r.Context().Done():
		return // the same form can still get the answer
	}
	result, err, ok := s.tickets.take(r.Context(), t)
	if !ok {
		used()
		return
	}
	refusal, refused := errors.AsType[reset.Refusal](err)
	switch {
	case errors.Is(err, ErrBusy):
		s.showConfirm(w, r, v, http.StatusServiceUnavailable, t.student,
			"Enrollwright is busy with a run or another reset. Nothing was changed. Try again in a few minutes.")
	case errors.Is(err, helpdesk.ErrLimit):
		s.showSearch(w, http.StatusTooManyRequests, v,
			"You reached the limit of password resets in an hour. Nothing was changed. The admins can see this. Try again later.")
	case errors.Is(err, helpdesk.ErrNotFound), errors.Is(err, helpdesk.ErrOtherSchool):
		s.noStudent(w, v)
	case refused:
		s.showSearch(w, http.StatusConflict, v, "The password was not reset, because "+strings.TrimSuffix(string(refusal), ".")+". Nothing was changed.")
	case result == nil:
		s.showSearch(w, http.StatusServiceUnavailable, v,
			"The password was not reset, and nothing was changed. Enrollwright's output on the server has the reason.")
	default:
		p := page{Title: "New password", Visitor: v,
			Desk: deskPage{Student: result.Student, Result: result, Password: result.Password.Reveal(), NotSaved: err != nil}}
		if p.Desk.Password == "" {
			p.Title = "The password was not reset"
		}
		if result.Unclear {
			p.Title = "The password may have changed"
		}
		s.render(w, http.StatusOK, "result.html", p)
	}
}

// runReset does the reset and logs what the page doesn't explain.
func (s *Server) runReset(ctx context.Context, who helpdesk.Person, number string) (result *reset.Result, err error) {
	defer func() {
		if recover() != nil { // not in a handler, so net/http doesn't do it
			s.Log.Printf("a password reset crashed:\n%s", debug.Stack())
			result, err = &reset.Result{Unclear: true}, errors.New("the reset crashed")
		}
	}()
	result, err = s.HelpDesk.Reset(ctx, who, number)
	switch err { //nolint:errorlint // one with a second problem has to be logged
	case nil, ErrBusy, helpdesk.ErrLimit, helpdesk.ErrNotFound, helpdesk.ErrOtherSchool:
	default:
		// Not a bare refusal, but also one that could not be saved.
		if _, refused := err.(reset.Refusal); !refused { //nolint:errorlint // see above
			s.Log.Printf("the password reset of student %q had a problem: %v", number, err)
		}
	}
	return result, err
}

func sessionID(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "" // can't happen after authorize
	}
	return c.Value
}

// tickets are the confirm pages that people have open. Each one allows one reset,
// and holds its result until a browser gets it. They are only in memory.
type tickets struct {
	pause time.Duration // doubleClick, except in tests

	mu  sync.Mutex
	all map[string]*ticket
}

type ticket struct {
	id, session, student string
	made                 time.Time
	started              bool

	done   chan struct{} // closed once the reset has ended
	result *reset.Result
	err    error
}

func (t *tickets) add(session, student string, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.all == nil {
		t.all = map[string]*ticket{}
	}
	for id, old := range t.all {
		if !old.started && now.Sub(old.made) >= ticketLife {
			delete(t.all, id)
		}
	}
	n := &ticket{id: randomText(), session: session, student: student, made: now, done: make(chan struct{})}
	t.all[n.id] = n
	return n.id
}

// use starts the ticket's reset, unless an earlier request did. It returns nil if
// the ticket is not there any more or belongs to another session.
func (t *tickets) use(id, session string, now time.Time, do func(student string) (*reset.Result, error)) *ticket {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := t.all[id]
	if n == nil || !sameText(n.session, session) || !n.started && now.Sub(n.made) >= ticketLife {
		return nil
	}
	if !n.started {
		n.started = true
		go func() {
			began := time.Now()
			result, err := do(n.student)
			time.Sleep(t.pause - time.Since(began))
			t.mu.Lock()
			n.result, n.err = result, err
			t.mu.Unlock()
			close(n.done)
			time.AfterFunc(resultLife, func() { _, _, _ = t.take(context.Background(), n) })
		}()
	}
	return n
}

// take removes a ticket and returns its result. Only one caller gets it, and one
// that has left doesn't count.
func (t *tickets) take(ctx context.Context, n *ticket) (result *reset.Result, err error, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if ctx.Err() != nil || t.all[n.id] != n {
		return nil, nil, false
	}
	delete(t.all, n.id)
	result, err = n.result, n.err
	n.result = nil
	return result, err, true
}
