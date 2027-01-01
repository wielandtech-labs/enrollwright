// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// user is what Graph says about an account. A value that isn't set is empty.
type user struct {
	ID                         string    `json:"id"`
	EmployeeID                 string    `json:"employeeId"`
	MailNickname               string    `json:"mailNickname"`
	UserPrincipalName          string    `json:"userPrincipalName"`
	Mail                       string    `json:"mail"`
	ProxyAddresses             []string  `json:"proxyAddresses"`
	AccountEnabled             bool      `json:"accountEnabled"`
	GivenName                  string    `json:"givenName"`
	Surname                    string    `json:"surname"`
	DisplayName                string    `json:"displayName"`
	Department                 string    `json:"department"`
	JobTitle                   string    `json:"jobTitle"`
	OfficeLocation             string    `json:"officeLocation"`
	CompanyName                string    `json:"companyName"`
	OnPremisesSyncEnabled      bool      `json:"onPremisesSyncEnabled"`
	LastPasswordChangeDateTime time.Time `json:"lastPasswordChangeDateTime"`

	// Extension holds extensionAttribute1 to 15. It is read only if one of them has
	// the student number, and never written.
	Extension map[string]any `json:"onPremisesExtensionAttributes"`
}

const userQuery = "$select=id,employeeId,mailNickname,userPrincipalName,mail,proxyAddresses,accountEnabled," +
	"givenName,surname,displayName,department,jobTitle,officeLocation,companyName,onPremisesSyncEnabled,lastPasswordChangeDateTime"

// fieldProperties gives the Graph property for each name in Account.Fields.
var fieldProperties = map[string]string{
	core.FieldFirstName:   "givenName",
	core.FieldLastName:    "surname",
	core.FieldDisplayName: "displayName",
	core.FieldDepartment:  "department",
	core.FieldTitle:       "jobTitle",
	core.FieldOffice:      "officeLocation",
	core.FieldCompany:     "companyName",
}

// text returns where a property that is text is kept.
func (u *user) text(property string) *string {
	switch property {
	case "employeeId":
		return &u.EmployeeID
	case "mailNickname":
		return &u.MailNickname
	case "userPrincipalName":
		return &u.UserPrincipalName
	case "givenName":
		return &u.GivenName
	case "surname":
		return &u.Surname
	case "displayName":
		return &u.DisplayName
	case "department":
		return &u.Department
	case "jobTitle":
		return &u.JobTitle
	case "officeLocation":
		return &u.OfficeLocation
	case "companyName":
		return &u.CompanyName
	}
	panic("unknown property " + property) // ours, not the caller's
}

func (u user) property(name string) string { return *u.text(name) }

// object is anything that can be a member or have one.
type object struct {
	Type string `json:"@odata.type"`
	ID   string `json:"id"`
}

const (
	typeUser  = "#microsoft.graph.user"
	typeGroup = "#microsoft.graph.group"
	typeRole  = "#microsoft.graph.directoryRole"
	typeUnit  = "#microsoft.graph.administrativeUnit"
)

type group struct {
	ID                    string   `json:"id"`
	DisplayName           string   `json:"displayName"`
	GroupTypes            []string `json:"groupTypes"`
	MailEnabled           bool     `json:"mailEnabled"`
	SecurityEnabled       bool     `json:"securityEnabled"`
	OnPremisesSyncEnabled bool     `json:"onPremisesSyncEnabled"`
	IsAssignableToRole    bool     `json:"isAssignableToRole"`
}

const groupQuery = "$select=id,displayName,groupTypes,mailEnabled,securityEnabled,onPremisesSyncEnabled,isAssignableToRole"

// problem returns why Enrollwright must not or can't change who is in a group.
func (g group) problem(inUnit bool) string {
	unified := slices.Contains(g.GroupTypes, "Unified")
	switch {
	case slices.Contains(g.GroupTypes, "DynamicMembership"):
		return "it is a dynamic group, so a rule in Entra decides who is in it"
	case g.IsAssignableToRole:
		return "it can hold an admin role, so its members could become admins"
	case g.OnPremisesSyncEnabled:
		return "it is synced from Active Directory, so it can only be changed there"
	case g.MailEnabled && !unified || !g.SecurityEnabled && !unified:
		return "it is a distribution list or a mail-enabled security group, which Microsoft Graph can't change"
	case !inUnit:
		return "it is not in the administrative unit; add the group itself to the unit"
	}
	return ""
}

// catalog is what the groups in the tenant are.
type catalog struct {
	byID        map[string]group
	byName      map[string]string // the ID of any group with this folded name
	usable      map[string]bool   // by ID
	problems    map[string]string // by folded name
	placementOf map[string]string // the placement that a usable group stands for, by group ID
	// missing holds groups that an account is in but that could not be found.
	missing map[string]bool
}

func (r *Reader) loadCatalog(ctx context.Context) (*catalog, error) {
	groups, err := readAll[group](ctx, r.client, "/groups?"+groupQuery+"&$top=999")
	if err != nil {
		return nil, err
	}
	// Only its groups, because it can have thousands of accounts.
	members, err := r.unitMembers(ctx, "/microsoft.graph.group")
	if err != nil {
		return nil, err
	}
	c := &catalog{
		byID: map[string]group{}, byName: map[string]string{}, usable: map[string]bool{}, problems: map[string]string{},
		placementOf: map[string]string{}, missing: map[string]bool{},
	}
	unitGroups := map[string]bool{}
	for _, m := range members {
		unitGroups[m.ID] = true
	}
	count := map[string]int{}
	for _, g := range groups {
		if _, twice := c.byID[g.ID]; twice {
			continue // it moved to another page while we read
		}
		c.byID[g.ID] = g
		key := core.FoldCase(g.DisplayName)
		c.byName[key] = g.ID
		if count[key]++; count[key] > 1 {
			c.problems[key] = "several groups have this name, and nothing says which one is meant"
		} else if why := g.problem(unitGroups[g.ID]); why != "" {
			c.problems[key] = why
		}
	}
	for key, id := range c.byName {
		if c.problems[key] == "" {
			c.usable[id] = true
		}
	}
	for path, name := range r.options.PlacementGroups {
		if id := c.byName[core.FoldCase(name)]; c.usable[id] {
			c.placementOf[id] = path
		}
	}
	return c, nil
}

// unitMembers returns the members of the administrative unit. Kind is empty for all
// of them, or such as "/microsoft.graph.group". Graph then leaves out their types.
func (r *Reader) unitMembers(ctx context.Context, kind string) ([]object, error) {
	members, err := readAll[object](ctx, r.client, "/directory/administrativeUnits/"+r.options.Unit+"/members"+kind+"?$select=id&$top=999")
	if hasStatus(err, http.StatusNotFound) {
		return nil, errors.New("the administrative unit in entra.administrative_unit does not exist")
	}
	return members, err
}

// unitUsers returns the IDs of the accounts in the administrative unit.
func (r *Reader) unitUsers(ctx context.Context) (map[string]bool, error) {
	members, err := r.unitMembers(ctx, "")
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, m := range members {
		if m.Type == typeUser {
			ids[m.ID] = true
		}
	}
	return ids, nil
}

// groups returns the catalog, and reads it the first time.
func (r *Reader) groups(ctx context.Context) (*catalog, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.catalog == nil {
		c, err := r.loadCatalog(ctx)
		if err != nil {
			return nil, err
		}
		r.catalog = c
	}
	return r.catalog, nil
}

// place is a placement group that an account is in.
type place struct{ group, path string }

// state is everything about an account that matters here.
type state struct {
	user
	inUnit     bool
	privileged bool
	groups     []string          // the IDs of usable groups, sorted
	names      map[string]string // of those groups, by ID
	places     []place           // sorted by group
}

func (r *Reader) newState(c *catalog, u user, memberOf []object, hasRole bool) state {
	s := state{user: u, privileged: hasRole, names: map[string]string{}}
	for _, m := range memberOf {
		switch m.Type {
		case typeRole:
			s.privileged = true
		case typeUnit:
			s.inUnit = s.inUnit || m.ID == r.options.Unit
		case typeGroup:
			// Such a group can be given a role at any time.
			s.privileged = s.privileged || c.byID[m.ID].IsAssignableToRole
			if path, ok := c.placementOf[m.ID]; ok {
				s.places = append(s.places, place{m.ID, path})
			} else if c.usable[m.ID] && !slices.Contains(s.groups, m.ID) {
				s.groups = append(s.groups, m.ID)
				s.names[m.ID] = c.byID[m.ID].DisplayName
			}
		}
	}
	if !s.inUnit {
		// List doesn't read the groups of these accounts, and nothing uses them.
		s.groups, s.names, s.places = nil, nil, nil
	}
	s.sort()
	return s
}

func (s *state) sort() {
	slices.Sort(s.groups)
	slices.SortFunc(s.places, func(a, b place) int { return strings.Compare(a.group, b.group) })
	s.places = slices.Compact(s.places)
}

// copy returns a state that can be changed without changing s.
func (s state) copy() state {
	s.groups, s.places = slices.Clone(s.groups), slices.Clone(s.places)
	names := map[string]string{}
	for id, name := range s.names {
		names[id] = name
	}
	s.names = names
	return s
}

// version has three parts, because they matter for different changes: what the
// account is, its placement groups, and when its password was last set. Students
// set their own passwords all the time, and that must not hold up a move.
//
// Mail and aliases are left out, because Exchange changes them a while after a
// change to the account. So are roles, which are checked before every change.
func (s state) version() string {
	return s.identity() + "." + s.placeHash() + "." + s.passwordTime()
}

func (s state) identity() string {
	groups := append([]string{}, s.groups...) // none is always the same, and never nil
	return hash(16, s.ID, s.EmployeeID, s.MailNickname, s.UserPrincipalName, s.AccountEnabled, s.GivenName, s.Surname,
		s.DisplayName, s.Department, s.JobTitle, s.OfficeLocation, s.CompanyName, s.OnPremisesSyncEnabled, s.inUnit, groups)
}

func (s state) placeHash() string {
	var ids []string
	for _, p := range s.places {
		ids = append(ids, p.group)
	}
	return hash(8, ids)
}

func (s state) passwordTime() string {
	if s.LastPasswordChangeDateTime.IsZero() {
		return "0"
	}
	return strconv.FormatInt(s.LastPasswordChangeDateTime.Unix(), 10)
}

// looksLike compares everything but the time of the password.
func (s state) looksLike(other state) bool {
	return s.identity() == other.identity() && s.placeHash() == other.placeHash()
}

func hash(size int, values ...any) string {
	data, _ := json.Marshal(values) // text, booleans and lists of text always work
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:size])
}

const (
	assignments = "/roleManagement/directory/roleAssignments"
	eligible    = "/roleManagement/directory/roleEligibilityScheduleInstances"
)

type assignment struct {
	PrincipalID string `json:"principalId"`
	RoleID      string `json:"roleDefinitionId"`
	Scope       string `json:"directoryScopeId"`
}

// noEligibleRoles reports whether a tenant can't have eligible roles, because it
// has no license for them.
func noEligibleRoles(err error) bool {
	e, ok := errors.AsType[*graphError](err)
	return ok && e.code == "AadPremiumLicenseRequired"
}

func (r *Reader) list(ctx context.Context) ([]core.Account, error) {
	c, err := r.loadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.catalog = c
	r.mu.Unlock()

	unitUsers, err := r.unitUsers(ctx)
	if err != nil {
		return nil, err
	}
	query := userQuery
	if r.options.NumberFrom != "" {
		query += ",onPremisesExtensionAttributes"
	}
	users, err := readAll[user](ctx, r.client, "/users?"+query+"&$top=999")
	if err != nil {
		return nil, err
	}
	hasRole := map[string]bool{}
	for _, path := range []string{assignments, eligible} {
		roles, err := readAll[assignment](ctx, r.client, path)
		if err != nil && (path != eligible || !noEligibleRoles(err)) {
			return nil, err
		}
		for _, a := range roles {
			hasRole[a.PrincipalID] = true
		}
	}
	var inUnit []string
	seen := map[string]bool{}
	users = slices.DeleteFunc(users, func(u user) bool {
		twice := seen[u.ID] // it moved to another page while we read
		seen[u.ID] = true
		return twice
	})
	for _, u := range users {
		if unitUsers[u.ID] {
			inUnit = append(inUnit, u.ID)
		}
	}
	memberOf, err := r.memberships(ctx, inUnit)
	if err != nil {
		return nil, err
	}
	accounts := make([]core.Account, len(users))
	numbers := map[string]string{}
	for i, u := range users {
		if number, _ := u.Extension[r.options.NumberFrom].(string); strings.TrimSpace(number) != "" {
			numbers[u.ID] = strings.TrimSpace(number)
		}
		accounts[i] = r.account(r.newState(c, u, memberOf[u.ID], hasRole[u.ID]))
	}
	r.mu.Lock()
	r.numbers = numbers
	r.mu.Unlock()
	return accounts, nil
}

// OtherNumbers returns the value of Options.NumberFrom for each account of the last
// List that has one, by target ID.
func (r *Reader) OtherNumbers() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.numbers)
}

// atOnce is how many batches are read at the same time. With 20 accounts each,
// 10,000 students take 500 batches.
const atOnce = 8

// memberships returns what each account is a direct member of.
func (r *Reader) memberships(ctx context.Context, ids []string) (map[string][]object, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	result := make(map[string][]object, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, atOnce)
	for chunk := range slices.Chunk(ids, batchSize) {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			paths := make([]string, len(chunk))
			for i, id := range chunk {
				paths[i] = memberOfPath(id)
			}
			replies, err := r.client.batch(ctx, paths...)
			for i := 0; err == nil && i < len(replies); i++ {
				var list []object
				if list, err = r.readMemberOf(ctx, replies[i]); err == nil {
					mu.Lock()
					result[chunk[i]] = list
					mu.Unlock()
				}
			}
			if err != nil {
				cancel(err) // the first one counts
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func memberOfPath(id string) string { return "/users/" + id + "/memberOf?$select=id&$top=999" }

// readMemberOf returns nothing for an account that is gone by now.
func (r *Reader) readMemberOf(ctx context.Context, answer reply) ([]object, error) {
	var first page[object]
	if err := answer.read(&first); hasStatus(err, http.StatusNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return readRest(ctx, r.client, first)
}

// state reads one account.
func (r *Reader) state(ctx context.Context, id string) (state, error) {
	if !guid.MatchString(id) {
		return state{}, core.ErrNotFound // Graph would also take a username here
	}
	c, err := r.groups(ctx)
	if err != nil {
		return state{}, err
	}
	filter := "?" + equals("principalId", id)
	replies, err := r.client.batch(ctx, "/users/"+id+"?"+userQuery, memberOfPath(id), assignments+filter, eligible+filter)
	if err != nil {
		return state{}, err
	}
	var u user
	if err := replies[0].read(&u); hasStatus(err, http.StatusNotFound) {
		return state{}, core.ErrNotFound
	} else if err != nil {
		return state{}, err
	}
	memberOf, err := r.readMemberOf(ctx, replies[1])
	if err != nil {
		return state{}, err
	}
	hasRole := false
	for i, answer := range replies[2:] {
		var roles page[assignment]
		if err := answer.read(&roles); err != nil && (i == 0 || !noEligibleRoles(err)) {
			return state{}, err
		}
		hasRole = hasRole || len(roles.Value) > 0 || roles.Next != ""
	}
	if c, err = r.withGroups(ctx, c, memberOf); err != nil {
		return state{}, err
	}
	return r.newState(c, u, memberOf, hasRole), nil
}

// withGroups reads the catalog again if someone has made a group since. It could
// be one that holds a role.
func (r *Reader) withGroups(ctx context.Context, c *catalog, memberOf []object) (*catalog, error) {
	isNew := func(m object) bool {
		_, known := c.byID[m.ID]
		return m.Type == typeGroup && !known && !c.missing[m.ID]
	}
	if !slices.ContainsFunc(memberOf, isNew) {
		return c, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	newer, err := r.loadCatalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the groups: %w", err)
	}
	c, r.catalog = newer, newer
	for _, m := range memberOf {
		if isNew(m) {
			c.missing[m.ID] = true
		}
	}
	return c, nil
}
