// SPDX-License-Identifier: AGPL-3.0-or-later

// Package graphtest is a small stand-in for Microsoft Graph and for the sign-in
// service, for tests. It knows only the calls that the entra connector makes,
// and it enforces permissions roughly as Microsoft documents them. It can't
// prove that the real service behaves the same.
package graphtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The made-up IDs of the tenant.
const (
	Tenant   = "11111111-2222-3333-4444-555555555555"
	ClientID = "66666666-7777-8888-9999-000000000000"
	Unit     = "aaaaaaaa-0000-4000-8000-000000000001"

	// UserAdministrator is the ID of that role in every tenant.
	UserAdministrator = "fe930be7-5e62-47db-91af-98c3a49a38b1"

	appObject   = "aaaaaaaa-0000-4000-8000-000000000002"
	graphObject = "aaaaaaaa-0000-4000-8000-000000000003"
)

// Fault is what goes wrong with one request.
type Fault struct {
	Status     int    // answer with this and do nothing; zero to do the work
	RetryAfter string // the header
	Code       string // Graph's own word for the error
	LoseAnswer bool   // do the work, then cut the connection
}

// Server is a tenant. Change the fields only between calls to the connector.
type Server struct {
	t      testing.TB
	http   *httptest.Server
	secret string
	cert   *x509.Certificate

	mu        sync.Mutex
	users     []map[string]any
	groups    []map[string]any
	members   map[string][]string // by group or unit ID
	passwords map[string]string
	clock     time.Time
	ids       int
	tokens    int
	old       map[string]*oldCopy

	// PageSize is the most items in one page, whatever the client asks for.
	PageSize int
	// Lag is how many reads of an account show it as it was before a change.
	Lag int
	// SearchLag is how many searches miss an account that was just made.
	SearchLag int
	// Fail is asked about every request, and every one inside a batch. The path
	// has no query.
	Fail func(method, path string) Fault

	// Permissions are the app's Graph permissions.
	Permissions []string
	// RoleScope is where the app is User Administrator, or empty.
	RoleScope string
	// Roles and Eligible hold the IDs of accounts and groups with a role.
	Roles, Eligible []string
	// NoP2 means that the tenant has no license for eligible roles.
	NoP2 bool
	// UnitProperties are more properties of the administrative unit.
	UnitProperties map[string]any

	Requests []string // each method and path, without those in a batch
	Reads    []string // each path and query that was read, also in a batch
}

type oldCopy struct {
	user     map[string]any // nil if there was none
	memberOf []map[string]any
	left     int
}

// New starts a tenant with an administrative unit and an app that may do what
// the setup guide asks for.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		t: t, members: map[string][]string{}, passwords: map[string]string{}, old: map[string]*oldCopy{},
		clock: time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC), PageSize: 7,
		Permissions: []string{"Directory.Read.All", "RoleEligibilitySchedule.Read.Directory", "User.Create", "AdministrativeUnit.ReadWrite.All"},
		RoleScope:   "/administrativeUnits/" + Unit,
	}
	s.secret, s.cert = Certificate(t, time.Now().Add(24*time.Hour))
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.http.Close)
	return s
}

// Certificate makes a certificate and its key as PEM text.
func Certificate(t testing.TB, expires time.Time) (string, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Enrollwright test"},
		NotBefore: expires.Add(-48 * time.Hour), NotAfter: expires}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) +
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})), cert
}

// Secret is the app's certificate and private key.
func (s *Server) Secret() string { return s.secret }

// Client sends what is meant for Microsoft to this server.
func (s *Server) Client() *http.Client {
	target, err := url.Parse(s.http.URL)
	if err != nil {
		s.t.Fatal(err)
	}
	return &http.Client{Transport: transport{target, s.http.Client().Transport}}
}

type transport struct {
	target *url.URL
	next   http.RoundTripper
}

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "graph.microsoft.com" && r.URL.Host != "login.microsoftonline.com" {
		return nil, fmt.Errorf("a request to %s", r.URL.Host)
	}
	r = r.Clone(r.Context())
	r.Header.Set("X-Host", r.URL.Host)
	r.URL.Scheme, r.URL.Host, r.Host = t.target.Scheme, t.target.Host, t.target.Host
	return t.next.RoundTrip(r)
}

func (s *Server) newID() string {
	s.ids++
	return fmt.Sprintf("bbbbbbbb-0000-4000-8000-%012d", s.ids)
}

// AddUser adds an account, in the unit or outside it, and returns its ID.
func (s *Server) AddUser(inUnit bool, properties map[string]any) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addUser(inUnit, properties)
}

func (s *Server) addUser(inUnit bool, properties map[string]any) string {
	u := map[string]any{"id": s.newID(), "accountEnabled": true, "lastPasswordChangeDateTime": s.tick()}
	maps.Copy(u, properties)
	s.users = append(s.users, u)
	id := u["id"].(string)
	if inUnit {
		s.members[Unit] = append(s.members[Unit], id)
	}
	return id
}

// AddGroup adds an assigned security group. Properties can make it another kind.
func (s *Server) AddGroup(name string, inUnit bool, properties map[string]any) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := map[string]any{"id": s.newID(), "displayName": name, "groupTypes": []string{}, "mailEnabled": false, "securityEnabled": true}
	maps.Copy(g, properties)
	s.groups = append(s.groups, g)
	id := g["id"].(string)
	if inUnit {
		s.members[Unit] = append(s.members[Unit], id)
	}
	return id
}

// AddMember puts an account in a group or unit.
func (s *Server) AddMember(group, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.members[group] = append(s.members[group], user)
}

// Members returns the IDs of a group's members.
func (s *Server) Members(group string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.members[group])
}

// SetUser changes an account, as a technician would.
func (s *Server) SetUser(id string, properties map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(find(s.users, id), properties)
}

// ChangePassword does what a student does.
func (s *Server) ChangePassword(id, password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passwords[id] = password
	find(s.users, id)["lastPasswordChangeDateTime"] = s.tick()
}

// User returns a copy of an account, or nil.
func (s *Server) User(id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(find(s.users, id))
}

// Users returns how many accounts there are.
func (s *Server) Users() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.users)
}

// Password returns the password that was last set.
func (s *Server) Password(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.passwords[id]
}

// RevokeTokens makes Graph refuse the tokens it gave out.
func (s *Server) RevokeTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens++
}

func (s *Server) tick() string {
	s.clock = s.clock.Add(time.Second)
	return s.clock.Format(time.RFC3339)
}

func find(list []map[string]any, id string) map[string]any {
	for _, item := range list {
		if item["id"] == id {
			return item
		}
	}
	return nil
}

// answer is a response before it is written.
type answer struct {
	status     int
	body       any
	retryAfter string
	lose       bool
}

func refuse(status int, code, message string) answer {
	return answer{status: status, body: map[string]any{"error": map[string]any{"code": code, "message": message}}}
}

func notFound() answer {
	return refuse(http.StatusNotFound, "Request_ResourceNotFound", "Resource does not exist.")
}

func denied() answer {
	return refuse(http.StatusForbidden, "Authorization_RequestDenied", "Insufficient privileges to complete the operation.")
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests = append(s.Requests, r.Method+" "+r.URL.Path)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Error(err)
	}
	var a answer
	path, isGraph := strings.CutPrefix(r.URL.Path, "/v1.0")
	switch {
	case r.Header.Get("X-Host") == "login.microsoftonline.com":
		if a = s.fault(r.Method, r.URL.Path); a.status == 0 {
			lose := a.lose
			a = s.signIn(r, data)
			a.lose = lose
		}
	case r.Header.Get("Authorization") != "Bearer "+s.token():
		a = refuse(http.StatusUnauthorized, "InvalidAuthenticationToken", "Access token has expired.")
	case !isGraph:
		a = notFound()
	case path == "/$batch":
		if a = s.fault(r.Method, path); a.status == 0 {
			lose := a.lose
			a = s.batch(data)
			a.lose = lose
		}
	default:
		a = s.graph(r.Method, path, r.URL.Query(), data)
	}
	if a.lose {
		panic(http.ErrAbortHandler)
	}
	if a.retryAfter != "" {
		w.Header().Set("Retry-After", a.retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	if a.body != nil {
		if err := json.NewEncoder(w).Encode(a.body); err != nil {
			s.t.Error(err)
		}
	}
}

func (s *Server) token() string { return "token-" + strconv.Itoa(s.tokens) }

func (s *Server) fault(method, path string) answer {
	if s.Fail == nil {
		return answer{}
	}
	f := s.Fail(method, path)
	if f.Status == 0 {
		return answer{lose: f.LoseAnswer}
	}
	a := refuse(f.Status, f.Code, "It failed on purpose.")
	a.retryAfter = f.RetryAfter
	return a
}

func (s *Server) signIn(r *http.Request, data []byte) answer {
	no := func(why string) answer {
		return answer{status: http.StatusUnauthorized, body: map[string]any{"error": "invalid_client", "error_description": why}}
	}
	form, err := url.ParseQuery(string(data))
	if err != nil || r.URL.Path != "/"+Tenant+"/oauth2/v2.0/token" {
		return no("AADSTS90002: Tenant not found.")
	}
	if form.Get("client_id") != ClientID || form.Get("scope") != "https://graph.microsoft.com/.default" ||
		form.Get("grant_type") != "client_credentials" ||
		form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		return no("AADSTS700016: Application not found.")
	}
	parts := strings.Split(form.Get("client_assertion"), ".")
	if len(parts) != 3 {
		return no("AADSTS50027: not a token")
	}
	part := func(i int) []byte {
		b, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			s.t.Error(err)
		}
		return b
	}
	var header, claims map[string]any
	if json.Unmarshal(part(0), &header) != nil || json.Unmarshal(part(1), &claims) != nil {
		return no("AADSTS50027: not JSON")
	}
	thumb := sha256.Sum256(s.cert.Raw)
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	err = rsa.VerifyPSS(s.cert.PublicKey.(*rsa.PublicKey), crypto.SHA256, sum[:], part(2), nil)
	if err != nil || header["alg"] != "PS256" || header["x5t#S256"] != base64.RawURLEncoding.EncodeToString(thumb[:]) {
		return no("AADSTS700027: The certificate is not registered.")
	}
	if claims["aud"] != "https://login.microsoftonline.com/"+Tenant+"/oauth2/v2.0/token" || claims["iss"] != ClientID ||
		claims["sub"] != ClientID || claims["jti"] == "" || claims["exp"].(float64) < float64(time.Now().Unix()) {
		return no("AADSTS50027: wrong claims")
	}
	return answer{status: http.StatusOK, body: map[string]any{"access_token": s.token(), "expires_in": 3599, "token_type": "Bearer"}}
}

func (s *Server) batch(data []byte) answer {
	var in struct {
		Requests []struct {
			ID, Method, URL string
			Body            json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &in); err != nil || len(in.Requests) == 0 || len(in.Requests) > 20 {
		return refuse(http.StatusBadRequest, "BadRequest", "A batch has 1 to 20 requests.")
	}
	var out []map[string]any
	for _, req := range in.Requests {
		u, err := url.Parse(req.URL)
		if err != nil {
			s.t.Error(err)
			continue
		}
		a := s.graph(req.Method, u.Path, u.Query(), req.Body)
		item := map[string]any{"id": req.ID, "status": a.status, "body": a.body, "headers": map[string]string{"Content-Type": "application/json"}}
		if a.retryAfter != "" {
			item["headers"] = map[string]string{"Retry-After": a.retryAfter}
		}
		out = append(out, item)
	}
	slices.Reverse(out) // Graph promises no order
	return answer{status: http.StatusOK, body: map[string]any{"responses": out}}
}

func (s *Server) may(permission string) bool { return slices.Contains(s.Permissions, permission) }

// mayChange reports whether the app's role covers an account or group.
func (s *Server) mayChange(id string) bool {
	return s.RoleScope == "/" || s.RoleScope == "/administrativeUnits/"+Unit && slices.Contains(s.members[Unit], id)
}

const idPattern = `([0-9a-f]{8}-[0-9a-f-]{27})`

var (
	userPath        = regexp.MustCompile(`^/users/([^/]+)$`)
	memberOfPath    = regexp.MustCompile(`^/users/` + idPattern + `/memberOf$`)
	groupMembers    = regexp.MustCompile(`^/groups/` + idPattern + `/members/\$ref$`)
	groupMember     = regexp.MustCompile(`^/groups/` + idPattern + `/members/` + idPattern + `/\$ref$`)
	referencePrefix = regexp.MustCompile(`^https://graph\.microsoft\.com/v1\.0/(directoryObjects|users)/` + idPattern + `$`)
	filterPattern   = regexp.MustCompile(`^(\w+) eq '((?:[^']|'')*)'$`)
)

func (s *Server) graph(method, path string, query url.Values, data []byte) answer {
	a := s.fault(method, path)
	if a.status != 0 {
		return a
	}
	lose := a.lose
	if method == http.MethodGet {
		s.Reads = append(s.Reads, path+"?"+query.Encode())
		a = s.get(path, query)
	} else {
		a = s.change(method, path, data)
	}
	a.lose = lose
	return a
}

func (s *Server) get(path string, query url.Values) answer {
	const units = "/directory/administrativeUnits/"
	eligible := path == "/roleManagement/directory/roleEligibilityScheduleInstances"
	switch {
	case eligible && s.NoP2:
		return refuse(http.StatusBadRequest, "AadPremiumLicenseRequired", "The tenant needs a license.")
	case eligible && !s.may("RoleEligibilitySchedule.Read.Directory"), !eligible && !s.may("Directory.Read.All"):
		return denied()
	case eligible:
		return s.roles(s.Eligible, query, path)
	case path == "/roleManagement/directory/roleAssignments":
		return s.roles(s.Roles, query, path)
	case path == "/users":
		return s.search(query, path)
	case path == "/groups":
		return s.page(s.groups, query, path)
	case path == units+Unit:
		unit := map[string]any{"id": Unit, "membershipType": nil, "visibility": nil}
		maps.Copy(unit, s.UnitProperties)
		return answer{status: http.StatusOK, body: unit}
	case path == units+Unit+"/members":
		return s.page(s.objects(s.members[Unit]), query, path)
	case path == units+Unit+"/members/microsoft.graph.group":
		groups := slices.DeleteFunc(s.objects(s.members[Unit]), func(o map[string]any) bool { return find(s.groups, o["id"].(string)) == nil })
		for _, g := range groups {
			delete(g, "@odata.type") // the address says what they are
		}
		return s.page(groups, query, path)
	case path == "/servicePrincipals(appId='"+ClientID+"')":
		return answer{status: http.StatusOK, body: map[string]any{"id": appObject}}
	case path == "/servicePrincipals(appId='00000003-0000-0000-c000-000000000000')":
		var roles []map[string]any
		for _, name := range s.Permissions {
			roles = append(roles, map[string]any{"id": "role-" + name, "value": name})
		}
		roles = append(roles, map[string]any{"id": "role-other", "value": "User.ReadWrite.All"})
		return answer{status: http.StatusOK, body: map[string]any{"id": graphObject, "appRoles": roles}}
	case path == "/servicePrincipals/"+appObject+"/appRoleAssignments":
		grants := []map[string]any{{"appRoleId": "role-other", "resourceId": "another-service"}}
		for _, name := range s.Permissions {
			grants = append(grants, map[string]any{"appRoleId": "role-" + name, "resourceId": graphObject})
		}
		return s.page(grants, query, path)
	}
	if m := memberOfPath.FindStringSubmatch(path); m != nil {
		if s.readUser(m[1], false) == nil {
			return notFound()
		}
		if old := s.old[m[1]]; old != nil && old.left > 0 {
			return s.page(old.memberOf, query, path)
		}
		return s.page(s.memberOf(m[1]), query, path)
	}
	if m := userPath.FindStringSubmatch(path); m != nil {
		id := m[1]
		if strings.Contains(id, "@") {
			for _, u := range s.users {
				if name, _ := u["userPrincipalName"].(string); strings.EqualFold(name, id) {
					return answer{status: http.StatusOK, body: selected(u, query)}
				}
			}
			return notFound()
		}
		if u := s.readUser(id, true); u != nil {
			return answer{status: http.StatusOK, body: selected(u, query)}
		}
	}
	return notFound()
}

// readUser returns an account, or an old copy for a while after a change. Count
// is false for the read of its groups that comes with it.
func (s *Server) readUser(id string, count bool) map[string]any {
	old := s.old[id]
	if old == nil || old.left == 0 && count {
		delete(s.old, id)
		return find(s.users, id)
	}
	if count {
		old.left--
		if old.left == 0 {
			delete(s.old, id) // the groups are up to date first, so one read is mixed
		}
	}
	return old.user
}

// keepOld remembers an account as it is before a change.
func (s *Server) keepOld(id string) {
	if s.Lag > 0 {
		s.old[id] = &oldCopy{user: maps.Clone(find(s.users, id)), memberOf: s.memberOf(id), left: s.Lag}
	}
}

func (s *Server) memberOf(id string) []map[string]any {
	var list []map[string]any
	for _, container := range slices.Sorted(maps.Keys(s.members)) {
		if slices.Contains(s.members[container], id) {
			kind := "#microsoft.graph.group"
			if find(s.groups, container) == nil {
				kind = "#microsoft.graph.administrativeUnit"
			}
			list = append(list, map[string]any{"@odata.type": kind, "id": container})
		}
	}
	return list
}

func (s *Server) objects(ids []string) []map[string]any {
	var list []map[string]any
	for _, id := range ids {
		kind := "#microsoft.graph.user"
		if find(s.groups, id) != nil {
			kind = "#microsoft.graph.group"
		}
		list = append(list, map[string]any{"@odata.type": kind, "id": id})
	}
	return list
}

func (s *Server) roles(ids []string, query url.Values, path string) answer {
	list := []map[string]any{}
	for _, id := range ids {
		list = append(list, map[string]any{"principalId": id, "roleDefinitionId": "a-role", "directoryScopeId": "/"})
	}
	if s.RoleScope != "" && strings.HasSuffix(path, "roleAssignments") {
		list = append(list, map[string]any{"principalId": appObject, "roleDefinitionId": UserAdministrator, "directoryScopeId": s.RoleScope})
	}
	return s.filter(list, query, path)
}

func (s *Server) filter(list []map[string]any, query url.Values, path string) answer {
	if text := query.Get("$filter"); text != "" {
		m := filterPattern.FindStringSubmatch(text)
		if m == nil {
			return refuse(http.StatusBadRequest, "BadRequest", "Invalid filter clause.")
		}
		value := strings.ReplaceAll(m[2], "''", "'")
		list = slices.DeleteFunc(slices.Clone(list), func(item map[string]any) bool {
			have, _ := item[m[1]].(string)
			return !strings.EqualFold(have, value)
		})
	}
	return s.page(list, query, path)
}

func (s *Server) search(query url.Values, path string) answer {
	list := s.users
	if query.Get("$filter") != "" && s.SearchLag > 0 && len(list) > 0 {
		s.SearchLag--
		list = list[:len(list)-1]
	}
	return s.filter(list, query, path)
}

// page returns part of a list, and the address of the next part.
func (s *Server) page(list []map[string]any, query url.Values, path string) answer {
	start, _ := strconv.Atoi(query.Get("$skiptoken"))
	end := min(start+s.PageSize, len(list))
	items := []map[string]any{}
	for _, item := range list[start:end] {
		items = append(items, selected(item, query))
	}
	body := map[string]any{"value": items}
	if end < len(list) {
		next := url.Values{}
		maps.Copy(next, query)
		next.Set("$skiptoken", strconv.Itoa(end))
		body["@odata.nextLink"] = "https://graph.microsoft.com/v1.0" + path + "?" + next.Encode()
	}
	return answer{status: http.StatusOK, body: body}
}

// selected leaves out what the request did not ask for. Without $select, Graph
// leaves out properties such as employeeId, and so a test would fail here too.
func selected(item map[string]any, query url.Values) map[string]any {
	names := strings.Split(query.Get("$select"), ",")
	if names[0] == "" {
		names = []string{"id", "displayName", "userPrincipalName", "principalId", "roleDefinitionId", "directoryScopeId", "appRoleId", "resourceId"}
	}
	out := map[string]any{}
	for name, value := range item {
		if strings.HasPrefix(name, "@") || slices.Contains(names, name) {
			out[name] = value
		}
	}
	return out
}

func (s *Server) change(method, path string, data []byte) answer {
	var body map[string]any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &body); err != nil {
			return refuse(http.StatusBadRequest, "BadRequest", "Not JSON.")
		}
	}
	done := answer{status: http.StatusNoContent}
	switch {
	case method == http.MethodPost && path == "/users":
		if !s.may("User.Create") {
			return denied()
		}
		return s.createUser(body)
	case method == http.MethodPost && path == "/directory/administrativeUnits/"+Unit+"/members/$ref":
		if !s.may("AdministrativeUnit.ReadWrite.All") {
			return denied()
		}
		return s.addMember(Unit, body)
	}
	if m := groupMembers.FindStringSubmatch(path); m != nil && method == http.MethodPost {
		if !s.mayChange(m[1]) {
			return denied()
		}
		return s.addMember(m[1], body)
	}
	if m := groupMember.FindStringSubmatch(path); m != nil && method == http.MethodDelete {
		if !s.mayChange(m[1]) {
			return denied()
		}
		if !slices.Contains(s.members[m[1]], m[2]) {
			return notFound()
		}
		s.keepOld(m[2])
		s.members[m[1]] = slices.DeleteFunc(s.members[m[1]], func(id string) bool { return id == m[2] })
		return done
	}
	if m := userPath.FindStringSubmatch(path); m != nil && method == http.MethodPatch {
		u := find(s.users, m[1])
		switch {
		case u == nil:
			return notFound()
		case !s.mayChange(m[1]):
			return denied()
		}
		if bad := s.checkUser(m[1], body); bad.status != 0 {
			return bad
		}
		s.keepOld(m[1])
		s.setUser(u, body)
		return done
	}
	// A delete without $ref at the end would delete the account.
	s.t.Errorf("unexpected %s %s", method, path)
	return notFound()
}

func (s *Server) checkUser(id string, body map[string]any) answer {
	for name, value := range body {
		if text, ok := value.(string); ok && text == "" {
			return refuse(http.StatusBadRequest, "Request_BadRequest", "Invalid value specified for property '"+name+"'.")
		}
	}
	if name, ok := body["userPrincipalName"].(string); ok {
		for _, u := range s.users {
			if have, _ := u["userPrincipalName"].(string); strings.EqualFold(have, name) && u["id"] != id {
				return refuse(http.StatusBadRequest, "Request_BadRequest", "Another object with the same value for property userPrincipalName already exists.")
			}
		}
	}
	if number, _ := body["employeeId"].(string); len(number) > 16 {
		return refuse(http.StatusBadRequest, "Request_BadRequest", "employeeId is too long.")
	}
	if profile, ok := body["passwordProfile"].(map[string]any); ok {
		password, _ := profile["password"].(string)
		if _, says := profile["forceChangePasswordNextSignIn"].(bool); !says || len(password) < 8 {
			return refuse(http.StatusBadRequest, "Request_BadRequest", "The password "+password+" is not complex enough.")
		}
	}
	return answer{}
}

func (s *Server) setUser(u, body map[string]any) {
	for name, value := range body {
		if name == "passwordProfile" {
			profile := value.(map[string]any)
			s.passwords[u["id"].(string)] = profile["password"].(string)
			u["forceChange"] = profile["forceChangePasswordNextSignIn"]
			u["lastPasswordChangeDateTime"] = s.tick()
			continue
		}
		u[name] = value
	}
}

func (s *Server) createUser(body map[string]any) answer {
	for _, name := range []string{"accountEnabled", "displayName", "mailNickname", "userPrincipalName", "passwordProfile"} {
		if body[name] == nil {
			return refuse(http.StatusBadRequest, "Request_BadRequest", "A value is required for property '"+name+"'.")
		}
	}
	if bad := s.checkUser("", body); bad.status != 0 {
		return bad
	}
	id := s.addUser(false, nil)
	u := find(s.users, id)
	s.setUser(u, body)
	if s.Lag > 0 {
		s.old[id] = &oldCopy{left: s.Lag}
	}
	return answer{status: http.StatusCreated, body: map[string]any{"id": id, "displayName": u["displayName"]}}
}

func (s *Server) addMember(container string, body map[string]any) answer {
	text, _ := body["@odata.id"].(string)
	m := referencePrefix.FindStringSubmatch(text)
	if m == nil || find(s.users, m[2]) == nil {
		return notFound()
	}
	if slices.Contains(s.members[container], m[2]) {
		return refuse(http.StatusBadRequest, "Request_BadRequest", "One or more added object references already exist for the following modified properties: 'members'.")
	}
	s.keepOld(m[2])
	s.members[container] = append(s.members[container], m[2])
	return answer{status: http.StatusNoContent}
}
