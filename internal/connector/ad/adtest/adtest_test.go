// SPDX-License-Identifier: AGPL-3.0-or-later

package adtest

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestLoadRefuses(t *testing.T) {
	valid := map[string]string{
		"address": "127.0.0.1:1636", "server_name": "dc1.ad.example.test", "ca_file": "ca.pem",
		"domain": "ad.example.test", "service_user": "svc@ad.example.test", "service_password": "made-up-password",
	}
	tests := []struct{ name, key, value, want string }{
		{"a domain that could be real", "domain", "ad.example.org", "must end in .test"},
		{"a lookalike ending", "domain", "ad.latest", "must end in .test"},
		{"no domain", "domain", "", "domain is missing"},
		{"no password", "service_password", "", "service_password is missing"},
		{"a file that isn't a certificate", "ca_file", "ca.pem", "no PEM certificate"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			settings := maps.Clone(valid)
			settings[tc.key] = tc.value
			data, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "settings.json")
			if err := errors.Join(
				os.WriteFile(path, data, 0o600),
				os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("not a certificate"), 0o600),
			); err != nil {
				t.Fatal(err)
			}
			_, err = Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got error %v, want one with %q", err, tc.want)
			}
			if strings.Contains(err.Error(), valid["service_password"]) {
				t.Error("the error shows the password")
			}
		})
	}
}

func TestCertificateIsChecked(t *testing.T) {
	d := *Open(t)
	d.roots = x509.NewCertPool()
	_, err := d.SignIn(d.ServiceUser, d.ServicePassword)
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("got error %v, want an unknown certificate authority", err)
	}
}

// TestCreateUserAndSignIn makes an account the way the connector will: disabled
// first, then a password, then enabled.
func TestCreateUserAndSignIn(t *testing.T) {
	d := Open(t)
	service := signIn(t, d)
	name := newName()
	user := name + "@" + d.Name
	dn := "CN=" + name + "," + d.StudentsDN()
	password := newPassword()

	must(t, "create the user", service.Add(newUser(dn, name)))
	must(t, "set the password", setPassword(service, dn, password))
	if _, err := d.SignIn(user, password); !ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
		t.Fatalf("signing in while disabled: got error %v, want invalid credentials", err)
	}

	enable := ldap.NewModifyRequest(dn, nil)
	enable.Replace("userAccountControl", []string{"512"})
	must(t, "enable the user", service.Modify(enable))
	if _, err := d.SignIn(user, newPassword()); !ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
		t.Fatalf("signing in with a wrong password: got error %v, want invalid credentials", err)
	}

	student, err := d.SignIn(user, password)
	must(t, "sign in as the user", err)
	defer closeConn(t, student)
	who, err := student.WhoAmI(nil)
	must(t, "ask who is signed in", err)
	if !strings.HasSuffix(strings.ToLower(who.AuthzID), `\`+name) {
		t.Errorf("signed in as %q, want %s", who.AuthzID, name)
	}
}

// TestServiceAccountLimits checks each write under the student OU next to the
// same write outside it, so a refusal can't come from a mistake in the request.
func TestServiceAccountLimits(t *testing.T) {
	d := Open(t)
	service := signIn(t, d)
	users := "CN=Users," + d.BaseDN()

	add := func(parent string) error {
		name := newName()
		return service.Add(newUser("CN="+name+","+parent, name))
	}
	addOU := func(parent string) error {
		request := ldap.NewAddRequest("OU="+newName()+","+parent, nil)
		request.Attribute("objectClass", []string{"organizationalUnit"})
		return service.Add(request)
	}
	describe := func(dn string) error {
		request := ldap.NewModifyRequest(dn, nil)
		request.Replace("description", []string{"changed by a test"})
		return service.Modify(request)
	}
	move := func(dn, to string) error {
		name, _, _ := strings.Cut(dn, ",")
		return service.ModifyDN(ldap.NewModifyDNRequest(dn, name, true, to))
	}

	name := newName()
	student := "CN=" + name + "," + d.StudentsDN()
	grade9 := "OU=Grade 9," + d.StudentsDN()
	teacher := "CN=teacher1," + d.StaffDN()
	must(t, "create a student", service.Add(newUser(student, name)))
	must(t, "create an OU for students", addOU(d.StudentsDN()))
	must(t, "change a student", describe(student))
	must(t, "reset a student's password", setPassword(service, student, newPassword()))
	must(t, "move a student to a grade", move(student, grade9))
	student = "CN=" + name + "," + grade9
	must(t, "create a student in a grade", add(grade9))

	join := ldap.NewModifyRequest("CN=Domain Admins,"+users, nil)
	join.Add("member", []string{student})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"create a user in the staff OU", add(d.StaffDN())},
		{"create a user in the Users container", add(users)},
		{"create a user at the top of the domain", add(d.BaseDN())},
		{"create an OU at the top of the domain", addOU(d.BaseDN())},
		{"create an OU in the staff OU", addOU(d.StaffDN())},
		{"change a teacher", describe(teacher)},
		{"reset a teacher's password", setPassword(service, teacher, newPassword())},
		{"change the administrator", describe("CN=Administrator," + users)},
		{"change the student OU itself", describe(d.StudentsDN())},
		{"move a student to the staff OU", move(student, d.StaffDN())},
		{"move a teacher to the student OU", move(teacher, d.StudentsDN())},
		{"make a student a domain admin", service.Modify(join)},
	} {
		if !ldap.IsErrorWithCode(tc.err, ldap.LDAPResultInsufficientAccessRights) {
			t.Errorf("%s: got error %v, want insufficient access", tc.name, tc.err)
		}
	}
}

func signIn(t *testing.T, d *Domain) *ldap.Conn {
	t.Helper()
	conn, err := d.SignIn(d.ServiceUser, d.ServicePassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeConn(t, conn) })
	return conn
}

func closeConn(t *testing.T, conn *ldap.Conn) {
	t.Helper()
	if err := conn.Close(); err != nil {
		t.Errorf("close the connection: %v", err)
	}
}

func must(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// newName returns a username no other run has used. AD allows 20 characters.
func newName() string {
	return "t" + strings.ToLower(rand.Text()[:12])
}

func newPassword() core.Secret {
	return core.NewSecret("Aa1-" + rand.Text())
}

// newUser asks for a normal account (512) that is disabled (2).
func newUser(dn, name string) *ldap.AddRequest {
	request := ldap.NewAddRequest(dn, nil)
	request.Attribute("objectClass", []string{"user"})
	request.Attribute("sAMAccountName", []string{name})
	request.Attribute("userAccountControl", []string{"514"})
	return request
}

// setPassword resets a password. AD wants it in quotes, as UTF-16.
func setPassword(conn *ldap.Conn, dn string, password core.Secret) error {
	var encoded []byte
	for _, unit := range utf16.Encode([]rune(`"` + password.Reveal() + `"`)) {
		encoded = binary.LittleEndian.AppendUint16(encoded, unit)
	}
	request := ldap.NewModifyRequest(dn, nil)
	request.Replace("unicodePwd", []string{string(encoded)})
	return conn.Modify(request)
}
