// SPDX-License-Identifier: AGPL-3.0-or-later

package google

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/api/option"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const customer = "C0test"

type object = map[string]any

// fake is a small Google Workspace. It keeps users as the JSON that was sent, so
// that a test sees exactly what the connector stores.
type fake struct {
	t      *testing.T
	server *httptest.Server
	key    core.Secret // of its service account

	mu        sync.Mutex
	users     map[string]object // by ID
	groups    map[string]object
	members   map[string][]string // user IDs by group ID
	ous       []string
	unseen    map[string]bool // the users that a search misses
	nextID    int
	pageSize  int
	forbidden map[string]bool // "POST /users" and so on
	requests  []string        // method, path and query
	bodies    []string
	scopes    []string // of the last sign-in
	signIns   int

	// before can answer a request itself. After runs once a request is carried
	// out, and can replace the answer.
	before, after func(w http.ResponseWriter, req *http.Request) (done bool)
	noSignIn      bool
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		t: t, users: map[string]object{}, groups: map[string]object{}, members: map[string][]string{},
		ous: []string{"/Students", "/Students/A", "/Students/B", "/Staff"}, nextID: 100, pageSize: 3, forbidden: map[string]bool{},
	}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := json.Marshal(object{
		"type": "service_account", "client_email": "enrollwright@example.iam.gserviceaccount.com", "private_key_id": "1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": f.server.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.key = core.NewSecret(string(key))
	for _, name := range []string{"group-a", "group-b", "group-c", "group-d", "group-e"} {
		f.addGroup(name + "@students.example.org")
	}
	return f
}

func (f *fake) options() Options {
	return Options{CustomerID: customer, GroupDomain: "students.example.org", Key: f.key, ManagedOUs: [][]string{{"Students"}}}
}

func (f *fake) reader() *Reader {
	f.t.Helper()
	client, err := signIn(f.key, readScopes, []string{f.server.URL + "/token"})
	if err != nil {
		f.t.Fatal(err)
	}
	r, err := newReader(f.options(), client, option.WithEndpoint(f.server.URL))
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fake) directory() *Directory {
	f.t.Helper()
	client, err := signIn(f.key, writeScopes, []string{f.server.URL + "/token"})
	if err != nil {
		f.t.Fatal(err)
	}
	d, err := newDirectory(f.options(), client, option.WithEndpoint(f.server.URL))
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *fake) id() string {
	f.nextID++
	return strconv.Itoa(f.nextID)
}

func (f *fake) addGroup(address string) string {
	id := f.id()
	f.groups[id] = object{"id": id, "email": address, "name": "The same name"}
	return id
}

// addUser adds a user as an admin would, with values on top of the usual ones.
func (f *fake) addUser(address string, more object) string {
	id := f.id()
	u := object{
		"id": id, "primaryEmail": address, "orgUnitPath": "/Students/A", "suspended": false,
		"name": object{"givenName": "Test", "familyName": "Person", "fullName": "Test Person"},
	}
	maps.Copy(u, more)
	f.users[id] = u
	return id
}

func studentID(number string) []any {
	return []any{object{"type": "custom", "customType": typeStudentNumber, "value": number}}
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, status int, reason, message string) {
	answer(w, status, object{"error": object{
		"code": status, "message": message, "errors": []any{object{"reason": reason, "message": message}},
	}})
}

func (f *fake) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.URL.Path == "/token" {
		f.token(w, req)
		return
	}
	body, _ := io.ReadAll(req.Body)
	f.requests = append(f.requests, req.Method+" "+req.URL.RequestURI())
	f.bodies = append(f.bodies, string(body))
	if req.Header.Get("Authorization") != "Bearer "+strconv.Itoa(f.signIns) {
		refuse(w, 401, "authError", "Invalid Credentials")
		return
	}
	path, ok := strings.CutPrefix(req.URL.Path, "/admin/directory/v1/")
	if !ok {
		refuse(w, 404, "notFound", "Not Found")
		return
	}
	if f.before != nil && f.before(w, req) {
		return
	}
	parts := strings.Split(path, "/")
	kind := parts[0]
	switch {
	case kind == "customer" && len(parts) >= 3 && parts[1] == customer:
		kind = parts[2]
	case kind == "groups" && len(parts) >= 3:
		kind = "members"
	}
	if !f.allowed(req.Method, kind) || f.forbidden[req.Method+" "+kind] {
		refuse(w, 403, "forbidden", "Not Authorized to access this resource/api")
		return
	}
	var sent object
	if len(body) > 0 {
		if err := json.Unmarshal(body, &sent); err != nil {
			refuse(w, 400, "badRequest", "Not JSON")
			return
		}
	}
	reply := httptest.NewRecorder()
	switch kind {
	case "users":
		f.serveUsers(reply, req, parts[1:], sent)
	case "groups":
		f.serveGroups(reply, req)
	case "members":
		f.serveMembers(reply, req, parts[1:], sent)
	case "orgunits":
		f.serveOUs(reply, req, sent)
	default:
		refuse(reply, 404, "notFound", "Not Found")
	}
	if f.after != nil && f.after(w, req) {
		return
	}
	maps.Copy(w.Header(), reply.Header())
	w.WriteHeader(reply.Code)
	_, _ = w.Write(reply.Body.Bytes())
}

// token gives out a new token, and notes the scopes that were asked for.
func (f *fake) token(w http.ResponseWriter, req *http.Request) {
	if f.noSignIn {
		answer(w, 400, object{"error": "invalid_grant"})
		return
	}
	var claims struct{ Scope, Sub string }
	parts := strings.Split(req.FormValue("assertion"), ".")
	if len(parts) == 3 {
		data, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(data, &claims)
	}
	if claims.Sub != "" {
		f.t.Errorf("the sign-in is on behalf of %q, which needs domain-wide delegation", claims.Sub)
	}
	f.scopes = strings.Fields(claims.Scope)
	f.signIns++
	answer(w, 200, object{"access_token": strconv.Itoa(f.signIns), "token_type": "Bearer", "expires_in": 3600})
}

// allowed reports whether one of the scopes covers a request, as in Google's
// reference for each method.
func (f *fake) allowed(method, kind string) bool {
	const prefix = "https://www.googleapis.com/auth/admin.directory."
	var enough []string
	switch kind {
	case "users":
		enough = []string{"user"}
	case "orgunits":
		enough = []string{"orgunit"}
	case "groups":
		enough = []string{"group"}
	case "members":
		enough = []string{"group", "group.member"}
	}
	if method == http.MethodGet {
		for _, scope := range slices.Clone(enough) {
			enough = append(enough, scope+".readonly")
		}
	}
	return slices.ContainsFunc(f.scopes, func(s string) bool { return slices.Contains(enough, strings.TrimPrefix(s, prefix)) })
}

// page answers with one page of a list.
func (f *fake) page(w http.ResponseWriter, req *http.Request, name string, items []object) {
	query := req.URL.Query()
	start, _ := strconv.Atoi(query.Get("pageToken"))
	size := f.pageSize
	if n, _ := strconv.Atoi(query.Get("maxResults")); n > 0 {
		size = min(size, n)
	}
	end := min(start+size, len(items))
	body := object{name: items[start:end]}
	if end < len(items) {
		body["nextPageToken"] = strconv.Itoa(end)
	}
	answer(w, 200, body)
}

func sorted(all map[string]object) []object {
	var list []object
	for _, id := range slices.Sorted(maps.Keys(all)) {
		list = append(list, all[id])
	}
	return list
}

// findUser looks for an ID or an address.
func (f *fake) findUser(key string) object {
	if u := f.users[key]; u != nil {
		return u
	}
	for _, u := range f.users {
		aliases, _ := u["aliases"].([]any)
		if strings.EqualFold(u["primaryEmail"].(string), key) || slices.Contains(aliases, any(key)) {
			return u
		}
	}
	return nil
}

func (f *fake) hasOU(path any) bool {
	return slices.ContainsFunc(f.ous, func(p string) bool { return strings.EqualFold(p, fmt.Sprint(path)) })
}

// view is a user as Google shows it, with what it works out itself.
func view(u object) object {
	shown := maps.Clone(u)
	delete(shown, "password")
	if name, ok := shown["name"].(object); ok {
		name = maps.Clone(name)
		name["fullName"] = fmt.Sprint(name["givenName"], " ", name["familyName"])
		shown["name"] = name
	}
	return shown
}

func (f *fake) serveUsers(w http.ResponseWriter, req *http.Request, rest []string, sent object) {
	query := req.URL.Query()
	switch {
	case req.Method == http.MethodGet && len(rest) == 0:
		if query.Get("customer") != customer || query.Get("viewType") != "admin_view" {
			refuse(w, 400, "badRequest", "Bad Request")
			return
		}
		var list []object
		for _, u := range sorted(f.users) {
			if want, ok := strings.CutPrefix(query.Get("query"), "externalId="); ok {
				ids, _ := u["externalIds"].([]any)
				want = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(strings.TrimSuffix(strings.TrimPrefix(want, "'"), "'"))
				if f.unseen[u["id"].(string)] || !slices.ContainsFunc(ids, func(id any) bool { return strings.EqualFold(fmt.Sprint(id.(object)["value"]), want) }) {
					continue
				}
			}
			list = append(list, view(u))
		}
		f.page(w, req, "users", list)
	case req.Method == http.MethodPost:
		name, _ := sent["name"].(object)
		if sent["primaryEmail"] == nil || sent["password"] == nil || name["givenName"] == nil || name["familyName"] == nil {
			refuse(w, 400, "invalid", "Invalid Input: a required field is missing")
			return
		}
		if f.findUser(sent["primaryEmail"].(string)) != nil {
			refuse(w, 409, "duplicate", "Entity already exists.")
			return
		}
		if !f.hasOU(sent["orgUnitPath"]) {
			refuse(w, 400, "invalid", "Invalid Input: INVALID_OU_ID")
			return
		}
		sent["id"] = f.id()
		sent["nonEditableAliases"] = []any{sent["primaryEmail"].(string) + ".test-google-a.com"}
		f.users[sent["id"].(string)] = sent
		answer(w, 200, view(sent))
	default:
		u := f.findUser(rest[0])
		if u == nil {
			refuse(w, 404, "notFound", "Resource Not Found: userKey")
			return
		}
		if req.Method == http.MethodPut {
			if email, ok := sent["primaryEmail"].(string); ok {
				if other := f.findUser(email); other != nil && other["id"] != u["id"] {
					refuse(w, 409, "duplicate", "Entity already exists.")
					return
				}
			}
			if ou := sent["orgUnitPath"]; ou != nil && !f.hasOU(ou) {
				refuse(w, 400, "invalid", "Invalid Input: INVALID_OU_ID")
				return
			}
			maps.Copy(u, sent)
		}
		answer(w, 200, view(u))
	}
}

func (f *fake) serveGroups(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	var list []object
	for _, g := range sorted(f.groups) {
		id := g["id"].(string)
		if user := query.Get("userKey"); user != "" && !slices.Contains(f.members[id], user) {
			continue
		}
		g = maps.Clone(g)
		g["directMembersCount"] = strconv.Itoa(len(f.members[id]))
		list = append(list, g)
	}
	if (query.Get("userKey") == "") == (query.Get("customer") != customer) {
		refuse(w, 400, "badRequest", "Bad Request")
		return
	}
	f.page(w, req, "groups", list)
}

func (f *fake) serveMembers(w http.ResponseWriter, req *http.Request, rest []string, sent object) {
	id := rest[0]
	for _, g := range f.groups {
		if g["email"] == strings.ToLower(rest[0]) {
			id = g["id"].(string)
		}
	}
	if f.groups[id] == nil {
		refuse(w, 404, "notFound", "Resource Not Found: groupKey")
		return
	}
	switch req.Method {
	case http.MethodGet:
		// A group inside a group is not a student.
		list := []object{{"id": "nested", "type": "GROUP"}}
		for _, user := range f.members[id] {
			list = append(list, object{"id": user, "type": "USER"})
		}
		f.page(w, req, "members", list)
	case http.MethodPost:
		u := f.findUser(fmt.Sprint(sent["email"]))
		switch {
		case u == nil:
			refuse(w, 404, "notFound", "Resource Not Found: memberKey")
		case slices.Contains(f.members[id], u["id"].(string)):
			refuse(w, 409, "duplicate", "Member already exists.")
		default:
			f.members[id] = append(f.members[id], u["id"].(string))
			answer(w, 200, object{"id": u["id"]})
		}
	case http.MethodDelete:
		if !slices.Contains(f.members[id], rest[2]) {
			refuse(w, 404, "notFound", "Resource Not Found: memberKey")
			return
		}
		f.members[id] = slices.DeleteFunc(f.members[id], func(user string) bool { return user == rest[2] })
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fake) serveOUs(w http.ResponseWriter, req *http.Request, sent object) {
	if req.Method == http.MethodGet {
		var list []object
		for _, path := range f.ous {
			list = append(list, object{"orgUnitPath": path})
		}
		answer(w, 200, object{"organizationUnits": list})
		return
	}
	parent, name := fmt.Sprint(sent["parentOrgUnitPath"]), sent["name"]
	switch {
	case name == nil:
		refuse(w, 400, "required", "Required parameter: name")
	case parent != "/" && !f.hasOU(parent):
		refuse(w, 400, "invalid", "Invalid Parent Orgunit Id")
	case f.hasOU(strings.TrimSuffix(parent, "/") + "/" + name.(string)):
		refuse(w, 400, "invalid", "Invalid Ou Id")
	default:
		path := strings.TrimSuffix(parent, "/") + "/" + name.(string)
		f.ous = append(f.ous, path)
		answer(w, 200, object{"orgUnitPath": path})
	}
}
