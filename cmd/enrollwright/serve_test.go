// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// dashboardFixture writes everything "serve" needs and returns its arguments
// and a client that trusts its certificate.
func dashboardFixture(t *testing.T) (files dashboardFiles, args []string, client *http.Client) {
	t.Helper()
	dir := t.TempDir()
	files = dashboardFiles{filepath.Join(dir, "enrollwright.yaml"), filepath.Join(dir, "test.db"), filepath.Join(dir, "secrets")}
	db, err := store.Open(t.Context(), files.database)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificate := filepath.Join(dir, "cert.pem")
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certificate, certificatePEM, 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := secrets.Open(files.secrets)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		clientSecretName: "made-up",
		tlsKeyName:       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	} {
		if err := keys.Set(name, core.NewSecret(value)); err != nil {
			t.Fatal(err)
		}
	}

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	example, err := os.ReadFile(filepath.Join("..", "..", "internal", "config", "testdata", "example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	settings := string(example) + fmt.Sprintf(`dashboard:
  url: https://localhost:%d
  listen: 127.0.0.1:%d
  certificate: '%s'
  sign_in: google
  domain: example.org
  client_id: app-1
  roles:
    admin: [tech@example.org]
`, port, port, certificate)
	if err := os.WriteFile(files.settings, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	trusted := x509.NewCertPool()
	trusted.AppendCertsFromPEM(certificatePEM)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: trusted}}
	t.Cleanup(transport.CloseIdleConnections)
	return files, []string{"--config", files.settings, "--db", files.database, "--secrets", files.secrets},
		&http.Client{Transport: transport, Jar: jar, Timeout: 10 * time.Second}
}

// An emergency link works over HTTPS while a long run holds the database, and
// everything is in the audit log.
func TestServeAndEmergencyLink(t *testing.T) {
	old := source
	t.Cleanup(func() { source = old })
	source = "https://example.org/my-source"
	files, args, client := dashboardFixture(t)

	ctx, stop := context.WithCancel(t.Context())
	out, in := io.Pipe()
	done := make(chan int, 1)
	var serveErrors bytes.Buffer
	go func() {
		done <- dashboardCommand(ctx, "serve", serveUsage, args, in, &serveErrors, serve)
		_ = in.Close()
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		stop()
		t.Fatalf("serve ended with %d: %s", <-done, &serveErrors)
	}
	base := strings.TrimSpace(strings.TrimPrefix(line, "The dashboard is at "))

	run, err := store.Open(t.Context(), files.database)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := dashboardCommand(t.Context(), "web local-login", webUsage, args, &stdout, &stderr, localLogin); code != 0 {
		t.Fatalf("local-login: code %d: %s", code, &stderr)
	}
	link, err := url.Parse(regexp.MustCompile(`https://\S+`).FindString(stdout.String()))
	if err != nil || !strings.HasPrefix(link.String(), base+"/local-login?token=") {
		t.Fatalf("no link in %q", &stdout)
	}
	use := func() (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", base+"/local-login", strings.NewReader(link.RawQuery))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		text, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(text)
	}
	if status, text := use(); status != http.StatusOK || !strings.Contains(text, "(admin)") || !strings.Contains(text, source) {
		t.Errorf("status %d:\n%s", status, text)
	}
	if status, _ := use(); status != http.StatusForbidden {
		t.Errorf("the link worked twice: status %d", status)
	}
	if err := run.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	if code := <-done; code != 0 {
		t.Errorf("serve ended with %d: %s", code, &serveErrors)
	}

	stdout.Reset()
	if code := auditCommand(t.Context(), []string{"search", "--db", files.database, "--format", "csv"}, &stdout, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	for _, want := range []string{"sign_in_link,", "signed in as admin with an emergency link", "an emergency link was not valid,unknown,,refused"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("%q is not in the audit log:\n%s", want, &stdout)
		}
	}
	if token := link.Query().Get("token"); strings.Contains(stdout.String()+serveErrors.String(), token) {
		t.Error("the link was recorded")
	}
	stdout.Reset()
	if code := auditCommand(t.Context(), []string{"verify", "--db", files.database, "--secrets", files.secrets}, &stdout, &stderr); code != 0 ||
		!strings.Contains(stdout.String(), "Checked 3 events") {
		t.Errorf("verify: %d, %s%s", code, &stdout, &stderr)
	}
}

func TestDashboardCommandProblems(t *testing.T) {
	old := source
	t.Cleanup(func() { source = old })
	source = "https://example.org/my-source"
	files, args, _ := dashboardFixture(t)
	check := func(name string, args []string, code int, want string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		got := dashboardCommand(ctx, "serve", serveUsage, args, &stdout, &stderr, serve)
		if got != code || !strings.Contains(stderr.String(), want) || stdout.Len() > 0 {
			t.Errorf("%s: code %d, want %d\n%s%s", name, got, code, &stdout, &stderr)
		}
	}
	example := filepath.Join("..", "..", "internal", "config", "testdata", "example.yaml")
	check("no settings", nil, 2, "Usage: enrollwright serve")
	check("no dashboard section", []string{"--config", example}, 2, "no dashboard section")
	check("no database", append(args[:2:2], "--db", files.database+"x", "--secrets", files.secrets), 1, "open the database")
	source = ""
	commitWas := commit
	t.Cleanup(func() { commit = commitWas })
	commit = "abc-dirty"
	check("changed source", args, 1, "make build SOURCE_URL=")
	source = "https://example.org/my-source"
	if err := os.Remove(filepath.Join(files.secrets, tlsKeyName)); err != nil {
		t.Fatal(err)
	}
	check("no private key", args, 1, tlsKeyName)
	if err := os.Remove(filepath.Join(files.secrets, clientSecretName)); err != nil {
		t.Fatal(err)
	}
	check("no client secret", args, 1, clientSecretName)

	var stderr bytes.Buffer
	if code := runWeb([]string{"other"}, io.Discard, &stderr); code != 2 || stderr.String() != webUsage {
		t.Errorf("web other: %d, %s", code, &stderr)
	}
}

func TestCurrentRoles(t *testing.T) {
	files, _, _ := dashboardFixture(t)
	text, err := os.ReadFile(files.settings)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(files.settings)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		from, to string
		ok       bool
	}{
		"same":           {"admin", "admin", true},
		"another role":   {"admin:", "viewer:", true},
		"another domain": {"domain: example.org", "domain: example.com", false},
		"broken":         {"admin:", "owner:", false},
		"removed":        {"dashboard:", "#", false},
	} {
		if err := os.WriteFile(files.settings, []byte(strings.Replace(string(text), tt.from, tt.to, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		roles, err := currentRoles(files.settings, loaded.Dashboard.DashboardServer)
		if (err == nil) != tt.ok || (roles != nil) != tt.ok {
			t.Errorf("%s: %v, %v", name, roles, err)
		}
	}
}

func TestSourceURL(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef01234567"
	for _, tt := range []struct {
		b         build
		own, want string
	}{
		{build{version: "v1", commit: id}, "", repository + "/tree/" + id},
		{build{version: "v1", commit: id}, "https://example.org/x", "https://example.org/x"},
		{build{version: "v1-3-g0123456-dirty", commit: id}, "", ""},
		{build{version: "v1.0.1-0.2027+dirty", commit: id}, "", ""},
		{build{version: "v1", commit: id + "-dirty"}, "", ""},
		{build{version: "v1", commit: unknown}, "", ""},
	} {
		got, err := tt.b.sourceURL(tt.own)
		if got != tt.want || (err != nil) != (tt.want == "") {
			t.Errorf("%+v, %q: %q, %v", tt.b, tt.own, got, err)
		}
	}
}
