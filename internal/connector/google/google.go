// SPDX-License-Identifier: AGPL-3.0-or-later

// Package google connects to Google Workspace through the Directory API.
package google

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2/google"
	"golang.org/x/time/rate"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// The scopes to ask for. docs/google-setup.md says why each one is needed.
var (
	readScopes = []string{
		admin.AdminDirectoryUserReadonlyScope,
		admin.AdminDirectoryOrgunitReadonlyScope,
		admin.AdminDirectoryGroupReadonlyScope, // also covers the members
	}
	writeScopes = []string{
		admin.AdminDirectoryUserScope,
		admin.AdminDirectoryOrgunitScope,
		admin.AdminDirectoryGroupReadonlyScope,
		admin.AdminDirectoryGroupMemberScope,
	}
)

// Google's limits are at
// https://developers.google.com/workspace/admin/directory/v1/limits
const (
	requestsPerSecond = 35 // Google allows 2,400 a minute
	createsPerSecond  = 10
	ousPerSecond      = 1

	usersPerPage  = 500 // the most that Google allows
	groupsPerPage = 200 // the same, also for members

	membershipReaders = 8 // groups whose members are read at the same time
	readTries         = 5
	timeForOneRequest = time.Minute
)

// tokenURLs are where a real key signs in. Another address in the key file would
// be sent a signed request.
var tokenURLs = []string{"https://oauth2.googleapis.com/token", "https://accounts.google.com/o/oauth2/token"}

// Options says which Google Workspace to connect to.
type Options struct {
	CustomerID string
	// GroupDomain is left out of the names of groups in that domain.
	GroupDomain string
	Key         core.Secret // the JSON key file of a service account
	ManagedOUs  [][]string  // only Check uses these
	// EmployeeID says that OtherNumbers returns the Employee ID of each account.
	EmployeeID bool
	// Count is told about each answer. It must be fast. Nil counts nothing.
	Count func(connector.Answer)
}

// Reader reads accounts, OUs and groups. The scopes it signs in with can't write.
type Reader struct {
	options  Options
	service  *admin.Service
	requests *rate.Limiter

	numbersMu sync.Mutex
	numbers   map[string]string // the Employee IDs that the last List found
}

// Directory reads and changes Google Workspace.
type Directory struct {
	*Reader
	creates *rate.Limiter
	ous     *rate.Limiter

	mu     sync.Mutex
	made   map[string]made // the last change to each account, by its ID
	newOUs map[string]bool // paths made by this run, in core.FoldCase
}

var (
	_ core.Reader        = (*Reader)(nil)
	_ core.OULister      = (*Reader)(nil)
	_ core.GroupLister   = (*Reader)(nil)
	_ core.StudentFinder = (*Reader)(nil)
	_ core.Connector     = (*Directory)(nil)
)

// OpenReader prepares to read. It sends nothing until it is used.
func OpenReader(options Options) (*Reader, error) {
	client, err := signIn(options.Key, readScopes, tokenURLs)
	if err != nil {
		return nil, err
	}
	return newReader(options, client)
}

// Open prepares to read and write. It sends nothing until it is used.
func Open(options Options) (*Directory, error) {
	client, err := signIn(options.Key, writeScopes, tokenURLs)
	if err != nil {
		return nil, err
	}
	return newDirectory(options, client)
}

// signIn returns a client that signs in as the service account itself, not on
// behalf of a person.
func signIn(key core.Secret, scopes, allowedTokenURLs []string) (*http.Client, error) {
	config, err := google.JWTConfigFromJSON([]byte(key.Reveal()), scopes...)
	if err != nil || config.Email == "" || len(config.PrivateKey) == 0 {
		// The error itself could repeat part of the key.
		return nil, errors.New("the Google credential is not the JSON key file of a service account")
	}
	if !slices.Contains(allowedTokenURLs, config.TokenURL) {
		return nil, errors.New("the Google key file has a token_uri that is not Google's")
	}
	client := config.Client(context.Background())
	client.Timeout = timeForOneRequest
	return client, nil
}

func newReader(options Options, client *http.Client, more ...option.ClientOption) (*Reader, error) {
	if options.CustomerID == "" {
		return nil, errors.New("connecting to Google needs the customer ID")
	}
	service, err := admin.NewService(context.Background(), append([]option.ClientOption{
		option.WithHTTPClient(client),
		// Otherwise GOOGLE_SDK_GO_LOGGING_LEVEL=debug makes Google's client log
		// every request body, passwords included.
		option.WithLogger(slog.New(slog.DiscardHandler)),
	}, more...)...)
	if err != nil {
		return nil, fmt.Errorf("connect to Google: %w", err)
	}
	return &Reader{options: options, service: service, requests: rate.NewLimiter(requestsPerSecond, requestsPerSecond)}, nil
}

func newDirectory(options Options, client *http.Client, more ...option.ClientOption) (*Directory, error) {
	r, err := newReader(options, client, more...)
	if err != nil {
		return nil, err
	}
	return &Directory{
		Reader:  r,
		creates: rate.NewLimiter(createsPerSecond, 1),
		ous:     rate.NewLimiter(ousPerSecond, 1),
		made:    map[string]made{},
		newOUs:  map[string]bool{},
	}, nil
}

// Name has the customer ID in it, so that turning on a test tenant doesn't turn
// on the real one.
func (r *Reader) Name() string { return "google (" + r.options.CustomerID + ")" }

// Capabilities returns every kind of change.
func (r *Reader) Capabilities() core.Capabilities {
	return core.Capabilities{Changes: []core.ChangeKind{
		core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeDisable, core.ChangeEnable,
		core.ChangeSetPassword, core.ChangeAddGroup, core.ChangeRemoveGroup, core.ChangeCreateOU,
	}}
}

// List returns every account, staff included, because their names are taken too.
func (r *Reader) List(ctx context.Context) ([]core.Account, error) {
	var users []*admin.User
	err := pages(ctx, r, func(token string) (string, error) {
		page, err := r.service.Users.List().Customer(r.options.CustomerID).ViewType("admin_view").Projection("full").
			MaxResults(usersPerPage).PageToken(token).
			Fields("nextPageToken", googleapi.Field("users("+userFields+")")).Context(ctx).Do()
		if err != nil {
			return "", err
		}
		users = append(users, page.Users...)
		return page.NextPageToken, nil
	})
	if err != nil {
		return nil, err
	}
	groups, err := r.memberships(ctx)
	if err != nil {
		return nil, err
	}
	accounts := make([]core.Account, 0, len(users))
	numbers := map[string]string{}
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.Id] { // an account that moved to a later page meanwhile
			continue
		}
		seen[u.Id] = true
		acct, err := account(u, groups[u.Id])
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, acct)
		if r.options.EmployeeID {
			number, err := employeeID(u)
			if err != nil {
				return nil, err
			}
			if number != "" {
				numbers[u.Id] = number
			}
		}
	}
	r.numbersMu.Lock()
	r.numbers = numbers
	r.numbersMu.Unlock()
	return accounts, nil
}

// OtherNumbers returns the Employee ID of each account of the last List that has
// one, by target ID. It is empty without Options.EmployeeID.
func (r *Reader) OtherNumbers() map[string]string {
	r.numbersMu.Lock()
	defer r.numbersMu.Unlock()
	return maps.Clone(r.numbers)
}

// Get returns one account.
func (r *Reader) Get(ctx context.Context, targetID string) (core.Account, error) {
	_, acct, err := r.find(ctx, targetID)
	return acct, err
}

// FindStudent returns the accounts that have the student number. The search of Google
// can take hours to show a new one, so each account that it finds is read again.
func (r *Reader) FindStudent(ctx context.Context, studentNumber string) ([]core.Account, error) {
	users, err := r.search(ctx, studentNumber, "id,externalIds")
	if err != nil {
		return nil, err
	}
	accounts := []core.Account{}
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.Id] {
			continue
		}
		seen[u.Id] = true
		ids, err := entries(u.ExternalIds)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(ids, func(id entry) bool {
			return isExternalID(id, typeStudentNumber) && text(id, "value") == studentNumber
		}) {
			continue // such as a teacher whose Employee ID is the same number
		}
		_, acct, err := r.find(ctx, u.Id)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if acct.StudentNumber == studentNumber {
			accounts = append(accounts, acct)
		}
	}
	return accounts, nil
}

// search returns these fields of the users that have a value as an external ID. It
// can be of another kind, such as the Employee ID.
func (r *Reader) search(ctx context.Context, value string, fields googleapi.Field) ([]*admin.User, error) {
	var users []*admin.User
	query := "externalId='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
	err := pages(ctx, r, func(token string) (string, error) {
		page, err := r.service.Users.List().Customer(r.options.CustomerID).ViewType("admin_view").Projection("full").
			Query(query).MaxResults(usersPerPage).PageToken(token).Fields("nextPageToken", "users("+fields+")").Context(ctx).Do()
		if err != nil {
			return "", err
		}
		users = append(users, page.Users...)
		return page.NextPageToken, nil
	})
	return users, err
}

// find gets a user by ID or by any of its addresses.
func (r *Reader) find(ctx context.Context, key string) (*admin.User, core.Account, error) {
	if key == "" {
		return nil, core.Account{}, core.ErrNotFound
	}
	u, err := call(ctx, r, func() (*admin.User, error) {
		return r.service.Users.Get(key).ViewType("admin_view").Projection("full").Fields(userFields).Context(ctx).Do()
	})
	if err != nil {
		return nil, core.Account{}, accountError(err)
	}
	var groups []string
	err = pages(ctx, r, func(token string) (string, error) {
		page, err := r.service.Groups.List().UserKey(u.Id).MaxResults(groupsPerPage).PageToken(token).
			Fields("nextPageToken", "groups(email)").Context(ctx).Do()
		if err != nil {
			return "", err
		}
		for _, g := range page.Groups {
			groups = append(groups, r.groupName(g.Email))
		}
		return page.NextPageToken, nil
	})
	if err != nil {
		return nil, core.Account{}, accountError(err)
	}
	acct, err := account(u, groups)
	return u, acct, err
}

// ListOUs returns the path of every OU below the top level.
func (r *Reader) ListOUs(ctx context.Context) ([]string, error) {
	list, err := read(ctx, r, func() (*admin.OrgUnits, error) {
		return r.service.Orgunits.List(r.options.CustomerID).Type("all").
			Fields("organizationUnits(orgUnitPath)").Context(ctx).Do()
	})
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, ou := range list.OrganizationUnits {
		if ou.OrgUnitPath != "/" {
			paths = append(paths, ou.OrgUnitPath)
		}
	}
	return paths, nil
}

// ListGroups returns the name of every group.
func (r *Reader) ListGroups(ctx context.Context) ([]string, error) {
	groups, err := r.groups(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = r.groupName(g.Email)
	}
	return names, nil
}

func (r *Reader) groups(ctx context.Context) ([]*admin.Group, error) {
	groups := map[string]*admin.Group{} // by ID, because a group can move to a later page
	err := pages(ctx, r, func(token string) (string, error) {
		page, err := r.service.Groups.List().Customer(r.options.CustomerID).MaxResults(groupsPerPage).PageToken(token).
			Fields("nextPageToken", "groups(id,email,directMembersCount)").Context(ctx).Do()
		if err != nil {
			return "", err
		}
		for _, g := range page.Groups {
			groups[g.Id] = g
		}
		return page.NextPageToken, nil
	})
	return slices.SortedFunc(maps.Values(groups), func(a, b *admin.Group) int { return cmp.Compare(a.Email, b.Email) }), err
}

// memberships returns the names of the groups that each user is directly in, by
// user ID. Asking for each group is far less work than asking for each user.
func (r *Reader) memberships(ctx context.Context) (map[string][]string, error) {
	groups, err := r.groups(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu       sync.Mutex
		firstErr error
		byUser   = map[string][]string{}
		work     = make(chan *admin.Group)
		wg       sync.WaitGroup
	)
	for range membershipReaders {
		wg.Go(func() {
			for g := range work {
				users, err := r.members(ctx, g.Id)
				mu.Lock()
				if err != nil && firstErr == nil {
					firstErr = err
					cancel()
				}
				for _, id := range users {
					byUser[id] = append(byUser[id], r.groupName(g.Email))
				}
				mu.Unlock()
			}
		})
	}
	for _, g := range groups {
		if g.DirectMembersCount > 0 {
			work <- g
		}
	}
	close(work)
	wg.Wait()
	return byUser, firstErr
}

func (r *Reader) members(ctx context.Context, groupID string) ([]string, error) {
	users := map[string]bool{}
	err := pages(ctx, r, func(token string) (string, error) {
		page, err := r.service.Members.List(groupID).MaxResults(groupsPerPage).PageToken(token).
			Fields("nextPageToken", "members(id,type)").Context(ctx).Do()
		if err != nil {
			return "", err
		}
		for _, m := range page.Members {
			if m.Type == "USER" {
				users[m.Id] = true
			}
		}
		return page.NextPageToken, nil
	})
	if hasCode(err, http.StatusNotFound) { // someone deleted the group meanwhile
		return nil, nil
	}
	return slices.Collect(maps.Keys(users)), err
}

// groupName is the group's address, without the domain from the settings.
// Display names won't do, because two groups can have the same one.
func (r *Reader) groupName(address string) string {
	if name, domain, ok := strings.Cut(address, "@"); ok && r.options.GroupDomain != "" && strings.EqualFold(domain, r.options.GroupDomain) {
		return name
	}
	return address
}

func (r *Reader) groupAddress(name string) (string, error) {
	switch {
	case strings.Contains(name, "@"):
		return name, nil
	case r.options.GroupDomain == "":
		return "", errors.New("a group without a domain needs google.group_domain in the settings")
	}
	return name + "@" + r.options.GroupDomain, nil
}
