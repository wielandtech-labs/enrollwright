// SPDX-License-Identifier: AGPL-3.0-or-later

// Package adtest connects tests to a disposable Active Directory domain, either
// the Samba one that "make ad-up" starts or a Windows one set up as described in
// docs/dev/windows-ad.md.
//
// Nothing here or in the tests deletes an object. Whoever runs the domain
// throws all of it away.
package adtest

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// EnvVar names the settings file of the domain to test. "make test-ad" sets it.
const EnvVar = "ENROLLWRIGHT_AD_TEST"

const timeout = 15 * time.Second

// Domain is a test domain and the service account the tests use.
type Domain struct {
	Address         string // host:port for LDAPS
	ServerName      string // the name in the domain controller's certificate
	Name            string // such as ad.example.test
	ServiceUser     string
	ServicePassword core.Secret

	roots *x509.CertPool
}

// Open returns the domain that EnvVar names, and skips the test if it is unset.
func Open(t testing.TB) *Domain {
	t.Helper()
	path := os.Getenv(EnvVar)
	if path == "" {
		t.Skipf("needs an Active Directory test domain: run 'make ad-up', then 'make test-ad'")
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Load reads a settings file. It refuses a domain whose name doesn't end in
// .test, because that ending is reserved and no real domain should have it.
func Load(path string) (*Domain, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the test domain's settings: %w", err)
	}
	var file struct {
		Address         string `json:"address"`
		ServerName      string `json:"server_name"`
		CAFile          string `json:"ca_file"` // relative to the settings file
		Domain          string `json:"domain"`
		ServiceUser     string `json:"service_user"`
		ServicePassword string `json:"service_password"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, setting := range []struct{ name, value string }{
		{"address", file.Address},
		{"server_name", file.ServerName},
		{"ca_file", file.CAFile},
		{"domain", file.Domain},
		{"service_user", file.ServiceUser},
		{"service_password", file.ServicePassword},
	} {
		if setting.value == "" {
			return nil, fmt.Errorf("%s: %s is missing", path, setting.name)
		}
	}
	if !strings.HasSuffix(strings.ToLower(file.Domain), ".test") {
		return nil, fmt.Errorf("%s: the domain must end in .test, so that tests never run against a real one", path)
	}

	ca := file.CAFile
	if !filepath.IsAbs(ca) {
		ca = filepath.Join(filepath.Dir(path), ca)
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return nil, fmt.Errorf("read the test domain's certificate authority: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s: no PEM certificate found", ca)
	}
	return &Domain{
		Address:         file.Address,
		ServerName:      file.ServerName,
		Name:            file.Domain,
		ServiceUser:     file.ServiceUser,
		ServicePassword: core.NewSecret(file.ServicePassword),
		roots:           roots,
	}, nil
}

// BaseDN returns the domain's own path, such as DC=ad,DC=example,DC=test.
func (d *Domain) BaseDN() string {
	return "DC=" + strings.ReplaceAll(d.Name, ".", ",DC=")
}

// StudentsDN returns the OU that the service account may write under.
func (d *Domain) StudentsDN() string { return "OU=Students," + d.BaseDN() }

// StaffDN returns an OU that the service account may not write to.
func (d *Domain) StaffDN() string { return "OU=Staff," + d.BaseDN() }

// GroupsDN returns the OU that holds the groups for students. It has nothing else,
// and the service account may change who is in them.
func (d *Domain) GroupsDN() string { return "OU=Student Groups," + d.BaseDN() }

// Roots returns the certificates to trust.
func (d *Domain) Roots() *x509.CertPool { return d.roots }

// The groups and accounts that the domain starts with. A Windows domain gets the
// same ones; see docs/dev/windows-ad.md.
const (
	GroupPrefix = "student-group-" // followed by 1 to Groups
	Groups      = 8
	// AdminGroup is next to the groups for students, but is in Domain Admins.
	AdminGroup = "student-group-admin"
)

// AdminAccounts returns the usernames of accounts in the student OU that must be
// refused: a member of Domain Admins, a member through another group, one whose
// primary group it is, and one with only adminCount left.
func AdminAccounts() []string {
	return []string{"admin-direct", "admin-nested", "admin-primary", "admin-before"}
}

// SignIn opens an LDAPS connection, checks the certificate and signs in. It
// fails if the server's domain isn't the one in the settings.
func (d *Domain) SignIn(user string, password core.Secret) (*ldap.Conn, error) {
	conn, err := ldap.DialURL("ldaps://"+d.Address,
		ldap.DialWithDialer(&net.Dialer{Timeout: timeout}),
		ldap.DialWithTLSConfig(&tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    d.roots,
			ServerName: d.ServerName,
		}))
	if err != nil {
		return nil, fmt.Errorf("connect to the test domain: %w", err)
	}
	conn.SetTimeout(timeout)
	if err := d.checkDomain(conn); err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	if err := conn.Bind(user, password.Reveal()); err != nil {
		return nil, errors.Join(fmt.Errorf("sign in as %s: %w", user, err), conn.Close())
	}
	return conn, nil
}

func (d *Domain) checkDomain(conn *ldap.Conn) error {
	const attribute = "defaultNamingContext"
	found, err := conn.Search(ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{attribute}, nil))
	if err != nil {
		return fmt.Errorf("ask the server for its domain: %w", err)
	}
	if len(found.Entries) != 1 {
		return errors.New("the server doesn't say which domain it holds")
	}
	if got := found.Entries[0].GetAttributeValue(attribute); !strings.EqualFold(got, d.BaseDN()) {
		return fmt.Errorf("the server holds %q, not the test domain %q", got, d.BaseDN())
	}
	return nil
}
