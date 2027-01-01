// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// PasswordName is the name in the secrets folder of the service account's password.
const PasswordName = "active-directory-password"

// The kinds of change. It is every kind there is.
var changes = []core.ChangeKind{
	core.ChangeCreateOU, core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup,
	core.ChangeRemoveGroup, core.ChangeSetPassword, core.ChangeEnable, core.ChangeDisable,
}

// Options says which domain to use and how to sign in.
type Options struct {
	Domain     string // such as ad.example.org
	User       string // the service account, as name@domain
	Password   core.Secret
	Controller string // a domain controller's full name; empty to ask DNS
	CAFile     string // a PEM file; empty to trust what the operating system does

	ManagedOUs []string // as in core.Account.Placement; only for Check

	// NumberFrom is an attribute that may have the student number too, for
	// OtherNumbers. It is never written.
	NumberFrom string
}

type domain struct {
	name string
	base string // such as DC=ad,DC=example,DC=org
}

// how says what to do if the controller that was used before can't be reached.
type how int

const (
	choose    how = iota // none was used before
	preferAny            // read from another one
	preferOne            // fail
)

// Reader reads a domain. It has no way to change anything.
//
// It connects when it is first used. Its methods can be called from several
// goroutines, but run one after the other.
type Reader struct {
	options Options
	domain  domain
	dial    func(ctx context.Context, host string) (conn, error)
	lookup  func(ctx context.Context, domain string) ([]*net.SRV, error)
	page    uint32 // how many objects to ask for at once

	mu     sync.Mutex
	conn   conn   // nil if there is none
	at     server // the ID is empty until it is known, or if it doesn't matter
	how    how
	notice string
	closed bool
	// numbers is what the last List found in Options.NumberFrom, by target ID.
	numbers map[string]string
	groups  groupSet // read once, and again if a group is not in it
}

// OpenReader gets a domain ready for reading. It doesn't connect yet.
func OpenReader(o Options) (*Reader, error) {
	if o.Domain == "" || o.User == "" || o.Password.IsZero() {
		// Without a password, LDAP signs in as nobody, and that succeeds.
		return nil, errors.New("active_directory needs a domain, a user and a password")
	}
	roots, err := readRoots(o.CAFile)
	if err != nil {
		return nil, err
	}
	name := strings.ToLower(o.Domain)
	return &Reader{
		options: o, domain: domain{name, domainName(name)}, lookup: lookupSRV, page: 500,
		dial: func(ctx context.Context, host string) (conn, error) {
			return dialLDAPS(ctx, net.JoinHostPort(host, port), host, roots)
		},
	}, nil
}

var _ interface {
	core.Reader
	core.OULister
	core.GroupLister
	core.StudentFinder
} = (*Reader)(nil)

// Name returns the target's name with the domain, so that turning on a test domain
// doesn't turn on the real one.
func (r *Reader) Name() string { return "active_directory (" + r.domain.name + ")" }

// Capabilities returns every kind of change.
func (r *Reader) Capabilities() core.Capabilities { return core.Capabilities{Changes: changes} }

// Prefer names the controller of an earlier plan, from Server. If orAny is true,
// another one is read if that one can't be reached, and Notice then says so.
// Otherwise reading fails. A controller named in the settings wins.
func (r *Reader) Prefer(saved string, orAny bool) error {
	s, err := parseServer(saved)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at, r.how = server{host: s.host}, preferOne
	if orAny {
		r.how = preferAny
	}
	return nil
}

// Require names the controller that a plan was made with. If it isn't there any
// more in the same form, every call fails with core.ErrNewPlan.
func (r *Reader) Require(saved string) error {
	s, err := parseServer(saved)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.at, r.how = s, preferOne
	return nil
}

// Server returns the controller in use, to save with a plan. It is empty before
// the first connection.
func (r *Reader) Server() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.at.id == "" {
		return ""
	}
	return r.at.String()
}

// Notice returns what a person should know about where the accounts were read, or
// nothing.
func (r *Reader) Notice() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.notice
}

// Close ends the connection.
func (r *Reader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.drop()
	return nil
}

// Connector reads and changes a domain.
type Connector struct{ *Reader }

var _ core.Connector = Connector{}

// Open gets a domain ready for reading and writing. It doesn't connect yet.
func Open(o Options) (Connector, error) {
	r, err := OpenReader(o)
	return Connector{r}, err
}

// call runs fn with a connection.
func (r *Reader) call(ctx context.Context, fn func() error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.connect(ctx); err != nil {
		return err
	}
	return r.failed(fn())
}
