// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// The provider confirms each sign-in again after this time, which is when a
	// lost group or a closed account is noticed. recheckLimit is the promise in
	// docs/SPEC.md.
	recheckAfter = 10 * time.Minute
	recheckLimit = 15 * time.Minute

	sessionIdle = 30 * time.Minute
	sessionLife = 8 * time.Hour

	emergencyIdle = 15 * time.Minute
	emergencyLife = time.Hour

	// flowLife is how long someone may take to sign in with the provider.
	flowLife = 10 * time.Minute
)

// Browsers accept a cookie whose name starts with __Host- only from this exact
// server over HTTPS, or from localhost.
const (
	sessionCookie = "__Host-enrollwright"
	flowCookie    = "__Host-enrollwright-flow-" // and the start of the state
)

// session is held in memory only, so a restart signs everyone out.
type session struct {
	who       identity
	emergency bool // signed in with a link from the server, as admin
	started   time.Time
	seen      time.Time
	checked   time.Time // when the provider was last asked about this person
}

func (s session) ended(now time.Time) bool {
	idle, life := sessionIdle, sessionLife
	if s.emergency {
		idle, life = emergencyIdle, emergencyLife
	}
	return now.Sub(s.seen) >= idle || now.Sub(s.started) >= life
}

type sessions struct {
	mu  sync.Mutex
	all map[string]session
}

// add starts a session and returns its ID.
func (s *sessions) add(sess session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all == nil {
		s.all = map[string]session{}
	}
	for id, old := range s.all {
		if old.ended(sess.started) {
			delete(s.all, id)
		}
	}
	id := randomText()
	s.all[id] = sess
	return id
}

// use returns a session that has not ended. If a person used it, it lasts longer.
func (s *sessions) use(id string, now time.Time, byPerson bool) (session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.all[id]
	if !ok {
		return session{}, false
	}
	if sess.ended(now) {
		delete(s.all, id)
		return session{}, false
	}
	if byPerson {
		sess.seen = now
		s.all[id] = sess
	}
	return sess, true
}

var (
	errSessionGone = errors.New("the session ended while it was being confirmed")
	errSomeoneElse = errors.New("the provider confirmed a different account")
)

// confirm updates a session with what the provider now says about the same
// person.
func (s *sessions) confirm(id string, who identity, checked time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.all[id]
	if !ok || sess.emergency {
		return errSessionGone
	}
	if sess.who.id != who.id {
		return errSomeoneElse
	}
	// With two tabs, an older answer can arrive last.
	if checked.After(sess.checked) {
		sess.who, sess.checked = who, checked
		s.all[id] = sess
	}
	return nil
}

func (s *sessions) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.all, id)
}

// session returns the session that a request belongs to.
func (s *Server) session(r *http.Request, now time.Time) (string, session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", session{}, false
	}
	// Confirming a session isn't use either, because a page does it by itself.
	sess, ok := s.sessions.use(c.Value, now, !byItself(r) && r.URL.Path != "/auth/start")
	return c.Value, sess, ok
}

// startSession replaces whatever session the browser had.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, sess session) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.remove(c.Value)
	}
	setCookie(w, sessionCookie, s.sessions.add(sess), 0)
}

// flow is one attempt to sign in with the provider. The browser keeps it in an
// encrypted cookie, so that strangers can't fill the server's memory.
type flow struct {
	State, Nonce, Verifier string
	Next                   string
	Silent                 bool // confirms a session without asking the person
	Started                time.Time
}

func (f flow) cookie() string { return flowCookie + f.State[:8] }

// maxFlows is how many sign-ins one browser can have open, for several tabs.
const maxFlows = 8

// clearFlows forgets the browser's open sign-ins if there are too many. Another
// website could otherwise start so many that the cookies get too long to send.
func clearFlows(w http.ResponseWriter, r *http.Request) {
	var names []string
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, flowCookie) {
			names = append(names, c.Name)
		}
	}
	if len(names) >= maxFlows {
		for _, name := range names {
			clearCookie(w, name)
		}
	}
}

// flows encrypts flow cookies with a key that lasts until the program stops.
type flows struct{ aead cipher.AEAD }

func newFlows() flows {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // can't happen with 32 bytes
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic(err) // can't happen with AES
	}
	return flows{aead}
}

func (f flows) seal(v flow) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // a flow can always be written as JSON
	}
	return base64.RawURLEncoding.EncodeToString(f.aead.Seal(nil, nil, data, nil))
}

var errNoFlow = errors.New("this browser did not start the sign-in, or took too long")

// take returns the flow that a callback with this state belongs to, and removes
// its cookie.
func (f flows) take(w http.ResponseWriter, r *http.Request, state string, now time.Time) (flow, error) {
	if len(state) < 8 {
		return flow{}, errNoFlow
	}
	c, err := r.Cookie(flow{State: state}.cookie())
	if err != nil {
		return flow{}, errNoFlow
	}
	data, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return flow{}, errNoFlow
	}
	data, err = f.aead.Open(nil, nil, data, nil)
	if err != nil {
		return flow{}, errNoFlow
	}
	var v flow
	if err := json.Unmarshal(data, &v); err != nil || !sameText(v.State, state) || now.Sub(v.Started) >= flowLife {
		return flow{}, errNoFlow
	}
	clearCookie(w, v.cookie())
	return v, nil
}

func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, MaxAge: maxAge, Path: "/", Secure: true, HttpOnly: true,
		// Strict would hide the cookie when the provider sends someone back.
		SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, name string) { setCookie(w, name, "", -1) }

// randomText returns 256 random bits that can be used in a URL.
func randomText() string {
	data := make([]byte, 32)
	_, _ = rand.Read(data) // never fails
	return base64.RawURLEncoding.EncodeToString(data)
}
