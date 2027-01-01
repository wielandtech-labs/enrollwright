// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"context"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

const testBase = "DC=ad,DC=example,DC=test"

// forest is a made-up domain with several controllers. It has the limits of
// Windows, which Samba doesn't: 1,000 objects without paging, and 1,500 values.
type forest struct {
	hosts   map[string]*controller
	entries []*ldap.Entry // the groups, then the users
	dialed  []string
	filters []string // of every search below the domain
	broken  error    // what every call but connecting fails with
}

type controller struct {
	id       byte // of its database
	down     bool
	readOnly bool
	refuse   bool // the sign-in
	base     string
}

func (f *forest) dial(_ context.Context, host string) (conn, error) {
	f.dialed = append(f.dialed, host)
	c := f.hosts[host]
	if c == nil || c.down {
		return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	}
	return &fakeConn{forest: f, controller: c}, nil
}

type fakeConn struct {
	*forest
	*controller
	closed bool
}

func (c *fakeConn) Bind(string, string) error {
	if c.refuse {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("data 52e,"))
	}
	return nil
}
func (c *fakeConn) Add(*ldap.AddRequest) error           { return errors.New("not in this test") }
func (c *fakeConn) Modify(*ldap.ModifyRequest) error     { return c.broken }
func (c *fakeConn) ModifyDN(*ldap.ModifyDNRequest) error { return errors.New("not in this test") }
func (c *fakeConn) IsClosing() bool                      { return c.closed }
func (c *fakeConn) Close() error                         { c.closed = true; return nil }

func guid(n byte) string { return string(append(make([]byte, 15), n)) }

func (c *fakeConn) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	one := func(attributes map[string][]string) (*ldap.SearchResult, error) {
		return &ldap.SearchResult{Entries: []*ldap.Entry{ldap.NewEntry(r.BaseDN, attributes)}}, nil
	}
	switch r.BaseDN {
	case "":
		root := map[string][]string{"defaultNamingContext": {c.base}, "dsServiceName": {"CN=NTDS"}}
		if c.readOnly {
			root["supportedCapabilities"] = []string{partialSecrets}
		}
		return one(root)
	case "CN=NTDS":
		return one(map[string][]string{"invocationId": {guid(c.id)}})
	}
	if c.broken != nil {
		return nil, c.broken
	}
	var matches []*ldap.Entry
	if r.BaseDN == testBase {
		c.filters = append(c.filters, r.Filter)
	}
	number, byNumber := strings.CutPrefix(r.Filter, "(&"+users+"("+attrStudentNumber+"=")
	for _, e := range c.entries {
		isGroup := e.GetAttributeValue(attrControl) == ""
		id, _ := guidText(e.GetRawAttributeValue("objectGUID"))
		name, _ := guidName(id)
		if r.BaseDN == e.DN || r.BaseDN == name || r.BaseDN == testBase && (r.Filter == groups && isGroup || r.Filter == users && !isGroup ||
			byNumber && !isGroup && strings.EqualFold(number, e.GetAttributeValue(attrStudentNumber)+"))")) {
			matches = append(matches, limitValues(e, r.Attributes))
		}
	}
	if len(matches) == 0 && r.Scope == ldap.ScopeBaseObject {
		return nil, ldap.NewError(ldap.LDAPResultNoSuchObject, errors.New("no such object"))
	}
	paging, ok := ldap.FindControl(r.Controls, ldap.ControlTypePaging).(*ldap.ControlPaging)
	if !ok {
		if len(matches) > 1000 {
			return nil, ldap.NewError(ldap.LDAPResultSizeLimitExceeded, errors.New("size limit"))
		}
		return &ldap.SearchResult{Entries: matches}, nil
	}
	start, _ := strconv.Atoi(string(paging.Cookie))
	end := min(start+int(min(paging.PagingSize, 1000)), len(matches))
	answer := ldap.NewControlPaging(0)
	if end < len(matches) {
		answer.SetCookie([]byte(strconv.Itoa(end)))
	}
	return &ldap.SearchResult{Entries: matches[start:end], Controls: []ldap.Control{answer}}, nil
}

// limitValues returns the values as AD does: 1,500 of an attribute at once.
func limitValues(e *ldap.Entry, wanted []string) *ldap.Entry {
	const most = 1500
	out := &ldap.Entry{DN: e.DN}
	for _, name := range wanted {
		name, limits, ranged := strings.Cut(name, ";range=")
		for _, a := range e.Attributes {
			if a.Name != name {
				continue
			}
			start := 0
			if ranged {
				from, _, _ := strings.Cut(limits, "-")
				start, _ = strconv.Atoi(from)
			}
			end, last := len(a.Values), "*"
			if end-start > most {
				end = start + most
				last = strconv.Itoa(end - 1)
			}
			if ranged || last != "*" {
				out.Attributes = append(out.Attributes, &ldap.EntryAttribute{Name: name})
				name = fmt.Sprintf("%s;range=%d-%s", name, start, last)
			}
			out.Attributes = append(out.Attributes, ldap.NewEntryAttribute(name, a.Values[start:end]))
		}
	}
	return out
}

func sid(parts ...uint32) string {
	raw := []byte{1, byte(len(parts)), 0, 0, 0, 0, 0, 5}
	for _, p := range parts {
		raw = binary.LittleEndian.AppendUint32(raw, p)
	}
	return string(raw)
}

func (f *forest) group(n uint32, name string, in ...string) string {
	dn := "CN=" + name + ",OU=Groups," + testBase
	f.entries = append(f.entries, ldap.NewEntry(dn, map[string][]string{
		attrUsername: {name}, "objectSid": {sid(21, 1, 2, 3, n)}, attrMemberOf: in,
	}))
	return dn
}

func (f *forest) user(n int, in ...string) string {
	name := fmt.Sprintf("s%d", n)
	id := binary.BigEndian.AppendUint64(make([]byte, 8), uint64(n))
	f.entries = append(f.entries, ldap.NewEntry("CN="+name+",OU=Grade 9,OU=Students,"+testBase, map[string][]string{
		"objectGUID": {string(id)}, "objectSid": {sid(21, 1, 2, 3, uint32(10000+n))}, "sAMAccountType": {"805306368"},
		attrStudentNumber: {strconv.Itoa(n)}, attrUsername: {name}, attrControl: {"512"}, "primaryGroupID": {"513"},
		attrMemberOf: in, "tokenGroups": {sid(21, 1, 2, 3, 513)},
	}))
	text, _ := guidText(id)
	return text
}

func newForest() *forest {
	return &forest{hosts: map[string]*controller{
		"dc1.ad.example.test": {id: 1, base: testBase},
		"dc2.ad.example.test": {id: 2, base: testBase},
	}}
}

func (f *forest) open(t *testing.T, named string) Connector {
	t.Helper()
	c, err := Open(Options{Domain: "AD.example.test", User: "svc@ad.example.test", Password: core.NewSecret("made-up"), Controller: named})
	if err != nil {
		t.Fatal(err)
	}
	c.dial = f.dial
	c.lookup = func(context.Context, string) ([]*net.SRV, error) {
		return []*net.SRV{ // in any order, as DNS gives them
			{Target: "dc2.ad.example.test.", Weight: 100}, {Target: "DC1.ad.example.test.", Weight: 100},
			{Target: "dc3.ad.example.test.", Priority: 5},
		}, nil
	}
	return c
}

func TestListsAreComplete(t *testing.T) {
	f := newForest()
	var many []string
	for i := range 1600 {
		many = append(many, f.group(uint32(2000+i), fmt.Sprintf("g%04d", i)))
	}
	for i := range 2300 {
		f.user(i)
	}
	f.user(2300, many...)
	c := f.open(t, "")
	list, err := c.List(t.Context())
	if err != nil || len(list) != 2301 {
		t.Fatalf("%d accounts, %v", len(list), err)
	}
	if got := len(list[2300].Groups); got != 1600 {
		t.Errorf("%d groups, want 1600", got)
	}
	names, err := c.ListGroups(t.Context())
	if err != nil || len(names) != 1600 {
		t.Errorf("%d groups are listed, %v", len(names), err)
	}
	one, err := c.Get(t.Context(), list[2300].TargetID)
	if err != nil || one.Version != list[2300].Version {
		t.Errorf("Get and List give different versions (%v)", err)
	}
}

func TestProtectedAccounts(t *testing.T) {
	f := newForest()
	admins := f.group(512, "Dominio-Admins") // the name is translated
	deep := f.group(2001, "deep", f.group(2002, "middle", admins))
	hidden := "CN=hidden,OU=Groups," + testBase // the service account can't see it
	f.group(2003, "a", "CN=b,OU=Groups,"+testBase)
	loop := f.group(2004, "b", "CN=a,OU=Groups,"+testBase)
	set := func(id, attribute, value string) string {
		e := f.entries[len(f.entries)-1]
		e.Attributes = slices.DeleteFunc(e.Attributes, func(a *ldap.EntryAttribute) bool { return a.Name == attribute })
		e.Attributes = append(e.Attributes, ldap.NewEntryAttribute(attribute, []string{value}))
		return id
	}
	want := map[string]bool{
		f.user(1):                                     false,
		f.user(2, admins):                             true,
		f.user(3, deep):                               true,
		f.user(4, hidden):                             true,
		f.user(5, loop):                               false,
		set(f.user(6), "primaryGroupID", "512"):       true,
		set(f.user(7), "primaryGroupID", "2001"):      true,
		set(f.user(8), "adminCount", "1"):             true,
		set(f.user(9), "adminCount", "0"):             false,
		set(f.user(10), "objectSid", sid(21, 9, 502)): true, // krbtgt
	}
	// Enterprise Admins of another domain, which only tokenGroups shows.
	foreign := set(f.user(11), "tokenGroups", sid(21, 9, 9, 9, 519))
	c := f.open(t, "")
	list, err := c.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list {
		if a.TargetID != foreign && a.Privileged != want[a.TargetID] {
			t.Errorf("List: %s is protected = %v", a.Username, a.Privileged)
		}
	}
	want[foreign] = true
	for id, protected := range want {
		a, err := c.Get(t.Context(), id)
		if err != nil || a.Privileged != protected {
			t.Errorf("Get: %s is protected = %v (%v)", a.Username, a.Privileged, err)
		}
		if !protected {
			continue
		}
		_, err = c.Apply(t.Context(), core.Change{
			ID: "1", Kind: core.ChangeDisable, StudentNumber: a.StudentNumber, TargetID: id, BaseVersion: a.Version,
			After: map[string]string{core.KeyEnabled: "false"},
		})
		if !errors.Is(err, core.ErrRefused) {
			t.Errorf("%s: got error %v, want ErrRefused", a.Username, err)
		}
	}
	for _, name := range []string{"Dominio-Admins", "middle", "deep"} {
		if g := c.groups[c.fold("CN="+name+",OU=Groups,"+testBase)]; !g.protected {
			t.Errorf("%s is not protected", name)
		}
	}

	set(f.user(12), "tokenGroups", "")
	f.entries[len(f.entries)-1].Attributes = slices.DeleteFunc(f.entries[len(f.entries)-1].Attributes,
		func(a *ldap.EntryAttribute) bool { return a.Name == "tokenGroups" })
	id, _ := guidText(f.entries[len(f.entries)-1].GetRawAttributeValue("objectGUID"))
	if _, err := c.Get(t.Context(), id); err == nil {
		t.Error("an account whose groups can't be read was accepted")
	}
}

func TestControllerStaysTheSame(t *testing.T) {
	const dc1, dc2 = "dc1.ad.example.test", "dc2.ad.example.test"
	f := newForest()
	id := f.user(1)

	first := f.open(t, "")
	if _, err := first.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	saved := first.Server()
	if !strings.HasPrefix(saved, dc1+" ") {
		t.Fatalf("used %q, want the first by name", saved)
	}

	// The connection breaks: it goes on with the same controller.
	f.broken = ldap.NewError(ldap.ErrorNetwork, errors.New("connection reset"))
	var retry *core.RetryableError
	if _, err := first.Get(t.Context(), id); !errors.As(err, &retry) {
		t.Errorf("got error %v, want one to try again", err)
	}
	f.broken = nil
	if _, err := first.Get(t.Context(), id); err != nil || first.Server() != saved {
		t.Errorf("after a break: %v, server %q", err, first.Server())
	}
	// It is down: never move to another during a run.
	f.broken = ldap.NewError(ldap.ErrorNetwork, errors.New("connection reset"))
	_, _ = first.Get(t.Context(), id)
	f.broken, f.dialed, f.hosts[dc1].down = nil, nil, true
	if _, err := first.Get(t.Context(), id); !errors.As(err, &retry) || slices.Contains(f.dialed, dc2) {
		t.Errorf("got error %v after trying %v", err, f.dialed)
	}
	// It comes back with another database, such as from a backup.
	f.hosts[dc1].down, f.hosts[dc1].id = false, 9
	if _, err := first.Get(t.Context(), id); !errors.Is(err, core.ErrNewPlan) {
		t.Errorf("got error %v, want ErrNewPlan", err)
	}

	// The same for a plan that is applied by another process.
	apply := f.open(t, "")
	must(t, apply.Require(saved))
	if _, err := apply.List(t.Context()); !errors.Is(err, core.ErrNewPlan) {
		t.Errorf("got error %v, want ErrNewPlan", err)
	}
	apply = f.open(t, dc2) // the settings name another one now
	must(t, apply.Require(saved))
	if _, err := apply.List(t.Context()); !errors.Is(err, core.ErrNewPlan) {
		t.Errorf("got error %v, want ErrNewPlan", err)
	}
	f.hosts[dc1].id = 1
	apply = f.open(t, "")
	must(t, apply.Require(saved))
	if _, err := apply.List(t.Context()); err != nil || apply.Server() != saved {
		t.Errorf("%v, server %q", err, apply.Server())
	}

	// A later plan sticks to it, whatever its database. Only a preview may read
	// another one.
	f.hosts[dc1].id = 9
	next := f.open(t, "")
	must(t, next.Prefer(saved, false))
	if _, err := next.List(t.Context()); err != nil || next.Server() == saved || !strings.HasPrefix(next.Server(), dc1) {
		t.Errorf("%v, server %q", err, next.Server())
	}
	f.hosts[dc1].down, f.dialed = true, nil
	next = f.open(t, "")
	must(t, next.Prefer(saved, false))
	if _, err := next.List(t.Context()); !errors.As(err, &retry) || slices.Contains(f.dialed, dc2) || !strings.Contains(err.Error(), "active_directory.controller") {
		t.Errorf("got error %v after trying %v", err, f.dialed)
	}
	look := f.open(t, "")
	must(t, look.Prefer(saved, true))
	if _, err := look.List(t.Context()); err != nil || !strings.HasPrefix(look.Server(), dc2) || !strings.Contains(look.Notice(), dc1) {
		t.Errorf("%v, server %q, notice %q", err, look.Server(), look.Notice())
	}
	next = f.open(t, dc2) // a person names another
	must(t, next.Prefer(saved, false))
	if _, err := next.List(t.Context()); err != nil || !strings.HasPrefix(next.Server(), dc2) {
		t.Errorf("%v, server %q", err, next.Server())
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestControllersThatAreNotUsed(t *testing.T) {
	const dc1, dc2 = "dc1.ad.example.test", "dc2.ad.example.test"
	for name, change := range map[string]func(*controller){
		"down":           func(c *controller) { c.down = true },
		"read-only":      func(c *controller) { c.readOnly = true },
		"another domain": func(c *controller) { c.base = "DC=example,DC=org" },
	} {
		f := newForest()
		change(f.hosts[dc1])
		c := f.open(t, "")
		if _, err := c.List(t.Context()); err != nil || !strings.HasPrefix(c.Server(), dc2) {
			t.Errorf("%s: %v, server %q", name, err, c.Server())
		}
		if _, err := f.open(t, dc1).List(t.Context()); err == nil {
			t.Errorf("%s: it was used, because the settings name it", name)
		}
	}

	// A wrong password must not be tried on each one, which could lock the account.
	f := newForest()
	f.hosts[dc1].refuse, f.hosts[dc2].refuse = true, true
	_, err := f.open(t, "").List(t.Context())
	if !errors.Is(err, errSignIn) || len(f.dialed) != 1 {
		t.Errorf("got error %v after trying %v", err, f.dialed)
	}
}

func TestOnlyEncryptedAndTrusted(t *testing.T) {
	if port != "636" {
		t.Errorf("the port is %s", port)
	}
	// A server without encryption never gets the password.
	plain, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = plain.Close() }()
	received := make(chan string, 1)
	go func() {
		c, err := plain.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		buffer := make([]byte, 4096)
		n, _ := c.Read(buffer)
		_, _ = c.Write([]byte("0\x0c\x02\x01\x01a\x07\x0a\x01\x00\x04\x00\x04\x00")) // a plain LDAP "success"
		_, _ = io.Copy(io.Discard, c)
		received <- string(buffer[:n])
	}()
	c := newForest().open(t, "localhost")
	c.dial = func(ctx context.Context, host string) (conn, error) {
		return dialLDAPS(ctx, plain.Addr().String(), host, nil)
	}
	var retry *core.RetryableError
	if _, err := c.List(t.Context()); err == nil || errors.As(err, &retry) {
		t.Errorf("got error %v, want one that is final", err)
	}
	if text := <-received; !strings.HasPrefix(text, "\x16\x03") || strings.Contains(text, "made-up") {
		t.Errorf("the first bytes are not a TLS handshake: %q", text)
	}

	// Neither does one whose certificate isn't trusted, or is for another name.
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	file := filepath.Join(t.TempDir(), "ca.pem")
	must(t, os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	trusted, err := readRoots(file)
	must(t, err)
	address := server.Listener.Addr().String()
	if c, err := dialLDAPS(t.Context(), address, "example.com", trusted); err != nil {
		t.Errorf("the right name and certificate: %v", err)
	} else {
		_ = c.Close()
	}
	if _, err := dialLDAPS(t.Context(), address, "example.com", nil); err == nil || temporary(err) {
		t.Errorf("unknown certificate: got error %v", err)
	}
	if _, err := dialLDAPS(t.Context(), address, "dc1.ad.example.test", trusted); err == nil || temporary(err) {
		t.Errorf("certificate for another name: got error %v", err)
	}
}

func TestSpelling(t *testing.T) {
	d := domain{"ad.example.test", testBase}
	for _, names := range [][]string{
		{"Students"}, {"Students", "A/B, North", "Grade 9"}, {"#1", `a+b"c\d<e>f;g=h`}, {"Übung *()"}, {"ends with #"}, {`\`, `,`},
	} {
		want, err := rules.Placement(config.TargetAD, names)
		must(t, err)
		full, err := d.ouName(want)
		must(t, err)
		rdns, ok := d.inside(strings.ToLower(full[len(full)-len(testBase):]))
		if !ok || len(rdns) != 0 {
			t.Error("the domain is not found in another letter case")
		}
		if rdns, ok = d.inside(full); !ok || spell(rdns) != want {
			t.Errorf("%q became %q", want, spell(rdns))
		}
		if got := rules.SplitPlacement(config.TargetAD, spell(rdns)); len(got) != len(names) {
			t.Errorf("%q has %d parts, want %d", spell(rdns), len(got), len(names))
		}
	}
	// AD writes some characters as numbers, and others may use lowercase.
	rdns, ok := d.inside(`ou=A\2CB,Ou=\20x\20,` + testBase)
	if !ok || spell(rdns) != `OU=A\,B,OU=\ x\ ` {
		t.Errorf("got %q", spell(rdns))
	}
	if _, ok := d.inside("OU=Students,DC=other,DC=example,DC=test"); ok {
		t.Error("another domain was accepted")
	}
}

func TestGUID(t *testing.T) {
	raw := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	text, err := guidText(raw)
	if err != nil || text != "03020100-0504-0706-0809-0a0b0c0d0e0f" {
		t.Errorf("%q, %v", text, err)
	}
	if name, ok := guidName(text); !ok || name != "<GUID=000102030405060708090a0b0c0d0e0f>" {
		t.Errorf("%q", name)
	}
	for _, bad := range []string{"", "x", "03020100-0504-0706-0809-0a0b0c0d0e0", "*)(objectClass=*", text + ">"} {
		if _, ok := guidName(bad); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestChangesThatAreRefused(t *testing.T) {
	f := newForest()
	c := f.open(t, "")
	valid := func() core.Change { return newAccount("1", true) }
	for name, change := range map[string]func(*core.Change){
		"no password":      func(c *core.Change) { c.Password = core.Secret{} },
		"two numbers":      func(c *core.Change) { c.After[core.KeyStudentNumber] = "2" },
		"an unknown field": func(c *core.Change) { c.After[core.FieldKey("adminCount")] = "1" },
		"a group":          func(c *core.Change) { c.After[core.KeyGroup] = "x" },
		"a line break":     func(c *core.Change) { c.After[core.KeyUsername] = "a\nb" },
		"another flag":     func(c *core.Change) { c.After[core.KeyMustChangePassword] = "false" },
		"a delete":         func(c *core.Change) { c.Kind = "delete" },
		"a number that is long": func(c *core.Change) {
			c.StudentNumber = strings.Repeat("1", 17)
			c.After[core.KeyStudentNumber] = c.StudentNumber
		},
		"a link with another number": func(c *core.Change) {
			c.Kind, c.Password, c.After = core.ChangeUpdate, core.Secret{}, map[string]string{core.KeyStudentNumber: "2"}
		},
		"a link that does more": func(c *core.Change) {
			c.Kind, c.Password, c.After = core.ChangeUpdate, core.Secret{}, map[string]string{core.KeyStudentNumber: "1", core.KeyEmail: "x@example.org"}
		},
		"a link with a number that is long": func(c *core.Change) {
			c.Kind, c.Password, c.StudentNumber = core.ChangeUpdate, core.Secret{}, strings.Repeat("1", 17)
			c.After = map[string]string{core.KeyStudentNumber: c.StudentNumber}
		},
		"a password for a move": func(c *core.Change) { c.Kind = core.ChangeMove; c.After = map[string]string{core.KeyPlacement: grade9} },
	} {
		bad := valid()
		change(&bad)
		if _, err := c.Apply(t.Context(), bad); err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), "Quiet-Maple") {
			t.Errorf("%s: the error has the password", name)
		}
	}
	if _, err := Open(Options{Domain: "ad.example.test", User: "svc"}); err == nil {
		t.Error("an empty password was accepted, which signs in as nobody")
	}
	must(t, c.Close())
	if _, err := c.List(t.Context()); err == nil {
		t.Error("a closed connection was opened again")
	}
}

func TestOtherNumbers(t *testing.T) {
	f := newForest()
	id := f.user(1)
	f.user(2)
	f.entries[0].Attributes = append(f.entries[0].Attributes, ldap.NewEntryAttribute("employeeNumber", []string{" 0012 "}))
	c := f.open(t, "")
	list := func() []core.Account {
		accounts, err := c.List(t.Context())
		must(t, err)
		return accounts
	}
	before := list()
	if got := c.OtherNumbers(); len(got) != 0 {
		t.Errorf("not asked for: %v", got)
	}
	c.options.NumberFrom = "employeeNumber"
	after := list()
	if got := c.OtherNumbers(); len(got) != 1 || got[id] != "0012" {
		t.Errorf("got %v", got)
	}
	if after[0].Version != before[0].Version {
		t.Error("reading it changes the version, so Get and List would disagree")
	}
}

func TestFindStudentReadsNobodyElse(t *testing.T) {
	f := newForest()
	club := f.group(2001, "chess")
	admins := f.group(512, "Domain Admins")
	set := func(attribute, value string) {
		e := f.entries[len(f.entries)-1]
		e.Attributes = slices.DeleteFunc(e.Attributes, func(a *ldap.EntryAttribute) bool { return a.Name == attribute })
		e.Attributes = append(e.Attributes, ldap.NewEntryAttribute(attribute, []string{value}))
	}
	one := f.user(1, club)
	two, three := f.user(2), f.user(3, admins)
	set(attrStudentNumber, "2") // a second account of student 2
	lower := f.user(4)
	set(attrStudentNumber, "a4")
	upper := f.user(5)
	set(attrStudentNumber, "A4")
	for i := range 1200 {
		f.user(100 + i)
	}
	c := f.open(t, "")
	for number, want := range map[string][]string{"1": {one}, "2": {two, three}, "a4": {lower}, "A4": {upper}, "77": {}} {
		found, err := c.FindStudent(t.Context(), number)
		if err != nil || found == nil || len(found) != len(want) {
			t.Fatalf("student %s: %d accounts, %v", number, len(found), err)
		}
		for i, a := range found {
			same, err := c.Get(t.Context(), a.TargetID)
			if err != nil || a.TargetID != want[i] || a.StudentNumber != number || a.Version != same.Version || a.Privileged != (a.TargetID == three) {
				t.Errorf("student %s: got %+v, %v", number, a, err)
			}
		}
	}
	found, err := c.FindStudent(t.Context(), "1")
	must(t, err)
	_, err = c.Apply(t.Context(), core.Change{
		ID: "1", Kind: core.ChangeSetPassword, StudentNumber: "1", TargetID: one, BaseVersion: found[0].Version, Password: core.NewSecret("Quiet-Maple-Lantern-41"),
	})
	must(t, err)
	for _, filter := range f.filters {
		if filter != groups && !strings.Contains(filter, attrStudentNumber+"=") {
			t.Errorf("searched for %s", filter)
		}
	}
}
