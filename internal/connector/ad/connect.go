// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	port        = "636" // LDAPS. There is no setting for another one
	dialTimeout = 15 * time.Second
	callTimeout = time.Minute

	// partialSecrets is what a read-only controller says that it can do. Changes
	// can't be made there.
	partialSecrets = "1.2.840.113556.1.4.1920"
)

// conn is the part of an LDAP connection that this package uses. There is no
// delete.
type conn interface {
	Bind(user, password string) error
	Search(*ldap.SearchRequest) (*ldap.SearchResult, error)
	Add(*ldap.AddRequest) error
	Modify(*ldap.ModifyRequest) error
	ModifyDN(*ldap.ModifyDNRequest) error
	IsClosing() bool
	Close() error
}

// server names a domain controller, and its database. The ID of the database is
// new after a restore from a backup, or if another machine gets the name.
type server struct{ host, id string }

func (s server) String() string { return s.host + " " + s.id }

func parseServer(text string) (server, error) {
	host, id, ok := strings.Cut(text, " ")
	if !ok || host == "" || id == "" {
		return server{}, errors.New("the saved domain controller can't be read")
	}
	return server{host, id}, nil
}

// dialLDAPS opens an encrypted connection and checks the certificate.
func dialLDAPS(ctx context.Context, address, host string, roots *x509.CertPool) (conn, error) {
	d := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: dialTimeout},
		Config:    &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: host},
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	raw, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	c := ldap.NewConn(raw, true)
	c.SetTimeout(callTimeout)
	c.Start()
	return c, nil
}

// readRoots reads the certificates to trust. Without a file, those of the
// operating system are used.
func readRoots(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("active_directory.ca_file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("active_directory.ca_file has no PEM certificate in it")
	}
	return roots, nil
}

// controllers asks DNS for the domain controllers, best first. The order is always
// the same, so that runs use the same one if nothing says otherwise.
func controllers(ctx context.Context, lookup func(context.Context, string) ([]*net.SRV, error), domain string) ([]string, error) {
	records, err := lookup(ctx, domain)
	if err != nil {
		err = fmt.Errorf("find the domain controllers of %s through DNS: %w. If this server can't ask the domain's DNS, name one in active_directory.controller", domain, err)
		if dns, ok := errors.AsType[*net.DNSError](err); ok && (dns.IsTimeout || dns.IsTemporary) {
			return nil, &core.RetryableError{Err: err}
		}
		return nil, err
	}
	slices.SortStableFunc(records, func(a, b *net.SRV) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(b.Weight, a.Weight), cmp.Compare(a.Target, b.Target))
	})
	var hosts []string
	for _, r := range records {
		if host := strings.ToLower(strings.TrimSuffix(r.Target, ".")); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("DNS lists no domain controllers for %s", domain)
	}
	return hosts, nil
}

func lookupSRV(ctx context.Context, domain string) ([]*net.SRV, error) {
	_, records, err := net.DefaultResolver.LookupSRV(ctx, "ldap", "tcp", "dc._msdcs."+domain)
	return records, err
}

// errSignIn means that another controller would refuse the sign-in too. Trying it
// on each could lock the account.
var errSignIn = errors.New("Active Directory refused the sign-in. Check active_directory.user, and store the password again with \"enrollwright secrets set " + PasswordName + "\"") //nolint:staticcheck // a name

// connect makes sure that there is a connection. Once a controller was used, it
// never moves to another.
func (r *Reader) connect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.closed {
		return errors.New("the connection is closed")
	}
	if r.conn != nil {
		if !r.conn.IsClosing() {
			return nil
		}
		r.drop()
	}
	hosts, exact, err := r.candidates(ctx)
	if err != nil {
		return err
	}
	var failures []error
	retry := true
	for i, host := range hosts {
		c, found, err := r.open(ctx, host)
		if err == nil && exact && found.id != r.at.id {
			err = errors.Join(fmt.Errorf("the database of domain controller %s is not the one the plan was made with: %w", host, core.ErrNewPlan), c.Close())
		}
		if err == nil {
			r.conn, r.at = c, found
			if i > 0 && r.how == preferAny {
				r.notice = fmt.Sprintf("domain controller %s, which was used last, can't be reached. This was read from %s, which may not know the latest changes yet", hosts[0], host)
			}
			return nil
		}
		err = fmt.Errorf("domain controller %s: %w", host, err)
		if errors.Is(err, errSignIn) || errors.Is(err, core.ErrNewPlan) {
			return err
		}
		failures = append(failures, err)
		retry = retry && temporary(err)
	}
	err = errors.Join(failures...)
	if r.how != choose {
		err = fmt.Errorf("%w. Changes reach other controllers only after a delay, so none was tried instead. If this one is gone for good, name another in active_directory.controller and make a new plan", err)
	}
	if retry {
		return &core.RetryableError{Err: err}
	}
	return err
}

// candidates returns the controllers that may be used, best first. If exact is
// true, its database must also be the same as before.
func (r *Reader) candidates(ctx context.Context) (hosts []string, exact bool, err error) {
	named := strings.ToLower(r.options.Controller)
	switch {
	case r.at.id != "":
		if named != "" && named != r.at.host {
			return nil, false, fmt.Errorf("the plan was made with domain controller %s, but the settings name %s: %w", r.at.host, named, core.ErrNewPlan)
		}
		return []string{r.at.host}, true, nil
	case named != "":
		return []string{named}, false, nil
	case r.at.host != "" && r.how == preferOne:
		return []string{r.at.host}, false, nil
	}
	hosts, err = controllers(ctx, r.lookup, r.domain.name)
	if last := r.at.host; last != "" {
		if err != nil {
			return []string{last}, false, nil //nolint:nilerr // DNS isn't needed to try the last one
		}
		hosts = append([]string{last}, slices.DeleteFunc(hosts, func(h string) bool { return h == last })...)
	}
	return hosts, false, err
}

// open connects to one controller, checks that it is the right domain and signs in.
func (r *Reader) open(ctx context.Context, host string) (_ conn, _ server, err error) {
	c, err := r.dial(ctx, host)
	if err != nil {
		return nil, server{}, fmt.Errorf("connect with LDAPS: %w", err)
	}
	defer func() {
		if err != nil {
			_ = c.Close() // the first error says more
		}
	}()
	root, err := base(c, "", "defaultNamingContext", "dsServiceName", "supportedCapabilities")
	if err != nil {
		return nil, server{}, fmt.Errorf("ask which domain it holds: %w", err)
	}
	if got := root.GetAttributeValue("defaultNamingContext"); !strings.EqualFold(got, r.domain.base) {
		return nil, server{}, fmt.Errorf("it holds %q, not the domain %s", got, r.domain.name)
	}
	if slices.Contains(root.GetAttributeValues("supportedCapabilities"), partialSecrets) {
		return nil, server{}, errors.New("it is a read-only controller, where no changes can be made")
	}
	if err := c.Bind(r.options.User, r.options.Password.Reveal()); err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return nil, server{}, errSignIn
		}
		return nil, server{}, fmt.Errorf("sign in: %w", err)
	}
	service, err := base(c, root.GetAttributeValue("dsServiceName"), "invocationId")
	if err != nil {
		return nil, server{}, fmt.Errorf("read the ID of its database: %w", err)
	}
	id, err := guidText(service.GetRawAttributeValue("invocationId"))
	if err != nil {
		return nil, server{}, fmt.Errorf("read the ID of its database: %w", err)
	}
	return c, server{host, id}, nil
}

func (r *Reader) drop() {
	if r.conn != nil {
		_ = r.conn.Close() // it is of no use any more
		r.conn = nil
	}
}

// base reads one object.
func base(c conn, dn string, attributes ...string) (*ldap.Entry, error) {
	found, err := c.Search(ldap.NewSearchRequest(dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", attributes, nil))
	if err != nil {
		return nil, err
	}
	if len(found.Entries) != 1 {
		return nil, ldap.NewError(ldap.LDAPResultNoSuchObject, errors.New("the object can't be read"))
	}
	return found.Entries[0], nil
}

// temporary reports whether the same call may work later.
func temporary(err error) bool {
	// These are wrapped in network errors, but don't go away.
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return false
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return false
	}
	if ldap.IsErrorAnyOf(err, ldap.ErrorNetwork, ldap.LDAPResultBusy, ldap.LDAPResultUnavailable,
		ldap.LDAPResultTimeout, ldap.LDAPResultServerDown, ldap.LDAPResultConnectError) {
		return true
	}
	_, network := errors.AsType[net.Error](err)
	return network || errors.Is(err, context.DeadlineExceeded)
}

// failed turns a failed call into the errors that every connector reports. After a
// network error the connection is of no use.
func (r *Reader) failed(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*core.RetryableError](err); ok || !temporary(err) {
		return err
	}
	if !ldap.IsErrorAnyOf(err, ldap.LDAPResultBusy, ldap.LDAPResultUnavailable) {
		r.drop()
	}
	return &core.RetryableError{Err: err}
}
