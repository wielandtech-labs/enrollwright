// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// SecretName is the name in the secrets folder of the app's certificate and
// private key, as PEM text.
const SecretName = "entra-certificate"

// Options says which tenant to connect to and which part of it to manage.
type Options struct {
	Tenant      string // these three are IDs in lowercase
	ClientID    string
	Unit        string // the administrative unit that holds the students
	Certificate core.Secret

	// Root is the placement of an account that is in the unit but in no
	// placement group, such as /Students.
	Root string
	// PlacementGroups gives the group that stands for each placement.
	PlacementGroups map[string]string

	// NumberFrom is one of extensionAttribute1 to 15 that may have the student number
	// too, for OtherNumbers. It is never written.
	NumberFrom string

	HTTP *http.Client // nil for the usual one; tests use another

	// Count is told about each answer, also about each one in a batch. It must be fast.
	// Nil counts nothing.
	Count func(connector.Answer)
}

// Reader reads the tenant. It has no way to change it.
type Reader struct {
	options Options
	client  *client
	now     func() time.Time

	mu      sync.Mutex
	catalog *catalog          // nil until it is needed
	numbers map[string]string // what the last List found in Options.NumberFrom, by ID
}

// Connector reads and changes the tenant.
type Connector struct {
	*Reader
	writing sync.Mutex // one change at a time
	// last is what each account should look like after our own last change to it.
	last map[string]state // by account ID
	// tried has the changes that were sent, even if the answer was lost.
	tried map[string]bool // by change ID
	// passwords has the version of the account after each set_password.
	passwords map[string]string // by change ID
}

var (
	_ core.Reader        = (*Reader)(nil)
	_ core.GroupLister   = (*Reader)(nil)
	_ core.StudentFinder = (*Reader)(nil)
	_ core.Connector     = (*Connector)(nil)
)

var guid = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// OpenReader prepares a connection for reading only. It doesn't connect yet.
func OpenReader(o Options) (*Reader, error) {
	if !guid.MatchString(o.Tenant) || !guid.MatchString(o.ClientID) || !guid.MatchString(o.Unit) || o.Root == "" {
		return nil, fmt.Errorf("open entra: the tenant, app, administrative unit or first managed OU is missing")
	}
	cert, key, err := parseCertificate(o.Certificate)
	if err != nil {
		return nil, fmt.Errorf("open entra: %s in the secrets folder can't be used: %w", SecretName, err)
	}
	count := o.Count
	if count == nil {
		count = func(connector.Answer) {}
	}
	hc := http.Client{Timeout: 100 * time.Second}
	if o.HTTP != nil {
		hc = *o.HTTP
	}
	// Graph's own answers never redirect, and following one could send the
	// token or a change somewhere else.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	thumb := sha256.Sum256(cert.Raw)
	auth := &signer{
		http: &hc, now: time.Now, endpoint: loginHost + "/" + o.Tenant + "/oauth2/v2.0/token", clientID: o.ClientID,
		key: key, expires: cert.NotAfter, thumb: base64.RawURLEncoding.EncodeToString(thumb[:]),
	}
	return &Reader{options: o, now: time.Now, client: &client{http: &hc, auth: auth, now: time.Now, wait: sleep, count: count}}, nil
}

// Open prepares a connection for reading and writing.
func Open(o Options) (*Connector, error) {
	r, err := OpenReader(o)
	if err != nil {
		return nil, err
	}
	return &Connector{Reader: r, last: map[string]state{}, tried: map[string]bool{}, passwords: map[string]string{}}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Name includes the tenant, so that turning on a test tenant doesn't turn on the
// real one.
func (r *Reader) Name() string { return "entra (tenant " + r.options.Tenant + ")" }

// Capabilities leaves out create_ou, because Entra has no OUs and Enrollwright
// never creates groups.
func (r *Reader) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: []core.ChangeKind{
		core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeDisable,
		core.ChangeEnable, core.ChangeSetPassword, core.ChangeAddGroup, core.ChangeRemoveGroup,
	}}
}

// List returns every account in the tenant. Those outside the administrative
// unit have no placement and no groups; they are there so that their names count
// as taken.
func (r *Reader) List(ctx context.Context) ([]core.Account, error) {
	accounts, err := r.list(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the accounts in entra: %w", err)
	}
	return accounts, nil
}

// Get returns one account.
func (r *Reader) Get(ctx context.Context, targetID string) (core.Account, error) {
	s, err := r.state(ctx, targetID)
	if err != nil {
		return core.Account{}, fmt.Errorf("read an account in entra: %w", err)
	}
	return r.account(s), nil
}

// FindStudent returns the accounts that have the student number.
func (r *Reader) FindStudent(ctx context.Context, studentNumber string) ([]core.Account, error) {
	return r.findStudent(ctx, studentNumber, r.Get)
}

func (r *Reader) findStudent(ctx context.Context, studentNumber string, get func(context.Context, string) (core.Account, error)) ([]core.Account, error) {
	users, err := readAll[user](ctx, r.client, "/users?"+equals("employeeId", studentNumber)+"&$select=id,employeeId")
	if err != nil {
		return nil, fmt.Errorf("search for a student's accounts in entra: %w", err)
	}
	accounts := []core.Account{}
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.ID] {
			continue
		}
		seen[u.ID] = true
		a, err := get(ctx, u.ID)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if a.StudentNumber == studentNumber { // the search ignores letter case, and can be out of date
			accounts = append(accounts, a)
		}
	}
	return accounts, nil
}

// ListGroups returns the groups that Enrollwright may change, apart from the
// placement groups.
func (r *Reader) ListGroups(ctx context.Context) ([]string, error) {
	c, err := r.groups(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the groups in entra: %w", err)
	}
	names := []string{}
	for id := range c.usable {
		if _, isPlacement := c.placementOf[id]; !isPlacement {
			names = append(names, c.byID[id].DisplayName)
		}
	}
	slices.Sort(names)
	return names, nil
}

// CheckGroups returns why Enrollwright can't put students in these groups, by
// name. A group that doesn't exist is left out, unless it is a placement group.
// Those are always checked.
func (r *Reader) CheckGroups(ctx context.Context, names []string) (map[string]string, error) {
	c, err := r.groups(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the groups in entra: %w", err)
	}
	problems := map[string]string{}
	for _, name := range names {
		key := core.FoldCase(name)
		for _, group := range r.options.PlacementGroups {
			if core.FoldCase(group) == key {
				problems[name] = "it stands for an OU under entra.placement_groups, so it can't be listed under groups as well"
			}
		}
		if why := c.problems[key]; why != "" {
			problems[name] = why
		}
	}
	for _, name := range r.options.PlacementGroups {
		key := core.FoldCase(name)
		switch {
		case c.problems[key] != "":
			problems[name] = c.problems[key]
		case c.byName[key] == "":
			problems[name] = "it is listed under entra.placement_groups, but does not exist"
		}
	}
	return problems, nil
}

// Get returns one account. If it doesn't show our own last change yet, Get waits
// for a moment.
func (d *Connector) Get(ctx context.Context, targetID string) (core.Account, error) {
	d.writing.Lock()
	defer d.writing.Unlock()
	s, err := d.current(ctx, targetID)
	if err != nil {
		return core.Account{}, fmt.Errorf("read an account in entra: %w", err)
	}
	return d.account(s), nil
}

// FindStudent returns the accounts that have the student number, as Get does.
func (d *Connector) FindStudent(ctx context.Context, studentNumber string) ([]core.Account, error) {
	return d.findStudent(ctx, studentNumber, d.Get)
}

func (r *Reader) account(s state) core.Account {
	a := core.Account{
		TargetID: s.ID, StudentNumber: s.EmployeeID, Username: s.MailNickname, Email: s.UserPrincipalName,
		Enabled: s.AccountEnabled, Fields: map[string]string{}, Privileged: s.privileged, ReadOnly: s.OnPremisesSyncEnabled,
		Version: s.version(),
	}
	for name, property := range fieldProperties {
		a.Fields[name] = s.property(property)
	}
	for _, address := range append([]string{s.Mail}, s.ProxyAddresses...) {
		kind, rest, found := strings.Cut(address, ":")
		if found && !strings.EqualFold(kind, "smtp") {
			continue // such as SIP
		}
		if found {
			address = rest
		}
		if address != "" && !strings.EqualFold(address, s.UserPrincipalName) && !slices.Contains(a.Aliases, address) {
			a.Aliases = append(a.Aliases, address)
		}
	}
	if s.inUnit {
		a.Placement = r.placement(s)
		for _, id := range s.groups {
			a.Groups = append(a.Groups, s.names[id])
		}
		slices.Sort(a.Groups)
	}
	return a
}

// placement returns where an account in the unit is. If its placement groups
// don't fit any one place, the result is one that no student should have, so
// that the next plan has a move that repairs it.
func (r *Reader) placement(s state) string {
	switch {
	case len(s.places) == 1:
		return s.places[0].path
	case len(s.places) > 1:
		return r.options.Root + "/(in several placement groups)"
	case r.groupFor(r.options.Root) != "":
		return r.options.Root + "/(in no placement group)"
	}
	return r.options.Root
}

// groupFor returns the name of the group for a placement, or nothing.
func (r *Reader) groupFor(placement string) string {
	for path, group := range r.options.PlacementGroups {
		if core.FoldCase(path) == core.FoldCase(placement) {
			return group
		}
	}
	return ""
}
