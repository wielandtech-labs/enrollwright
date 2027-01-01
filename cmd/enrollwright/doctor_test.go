// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// examine runs the doctor. Every problem has to say how to fix it.
func (d *district) examine(wantCode int, args ...string) {
	d.t.Helper()
	var stdout, stderr bytes.Buffer
	args = append([]string{"--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets")}, args...)
	code := doctorCommand(d.t.Context(), args, &stdout, &stderr)
	d.stdout, d.stderr = stdout.String(), stderr.String()
	if code != wantCode {
		d.t.Errorf("exit code %d, want %d\n%s%s", code, wantCode, d.stdout, d.stderr)
	}
	starts := regexp.MustCompile(`(?m)^(problem|warning|ok) `).FindAllStringIndex(d.stdout, -1)
	for i, at := range starts {
		end := len(d.stdout)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		entry := d.stdout[at[0]:end]
		fix := map[byte]string{'p': "\n         To fix it: ", 'w': "\n         What to do: ", 'o': ""}[entry[0]]
		if _, how, found := strings.Cut(entry, fix); !found || fix != "" && len(strings.TrimSpace(how)) < 15 {
			d.t.Errorf("this doesn't say what to do:\n%s", entry)
		}
	}
	for _, private := range []string{"Smith", "001001", "30asmith", madeUpSecret} {
		if strings.Contains(d.stdout+d.stderr, private) {
			d.t.Errorf("the output has %q:\n%s%s", private, d.stdout, d.stderr)
		}
	}
}

// wantProblem wants one problem, with a part of its text and of how to fix it.
func (d *district) wantProblem(text, fix string) {
	d.t.Helper()
	d.examine(1)
	if strings.Count("\n"+d.stdout, "\nproblem  ") != 1 || !regexp.MustCompile(`(?s)\nproblem  [^\n]*`+regexp.QuoteMeta(text)+`.*\n         To fix it: [^\n]*`+regexp.QuoteMeta(fix)).MatchString("\n"+d.stdout) {
		d.t.Errorf("want only the problem %q and the fix %q in\n%s", text, fix, d.stdout)
	}
}

func (d *district) secret(name, value string) {
	d.t.Helper()
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	if err == nil {
		err = keys.Set(name, core.NewSecret(value))
	}
	if err != nil {
		d.t.Fatal(err)
	}
}

// newPatient is a district without problems.
func newPatient(t *testing.T, more string) *district {
	t.Helper()
	d := newDistrict(t, "empty.csv")
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, d.settings, strings.TrimRight(readFile(t, d.settings), "\r\n")+"\n"+more)
	d.secret("unused", "x") // makes the folder
	return d
}

func TestDoctorFindsProblems(t *testing.T) {
	t.Run("nothing", func(t *testing.T) {
		d := newPatient(t, "")
		before := readFile(t, d.settings) + readFile(t, d.directory)
		d.examine(0)
		d.wantOutput("has no mistakes", "no export has arrived yet", "google.csv can be read", `run "enrollwright target enable google"`,
			"nobody is told about problems", "Problems: 0.", "No account, setting or file was changed.")
		if readFile(t, d.settings)+readFile(t, d.directory) != before {
			t.Error("a file was changed")
		}
	})
	t.Run("settings", func(t *testing.T) {
		d := newPatient(t, "unknown: 1\nother: 2\n")
		d.examine(2)
		if strings.Count(d.stdout, "To fix it: Correct line ") != 2 {
			t.Errorf("want two problems:\n%s", d.stdout)
		}
		d.settings += ".gone"
		d.examine(2)
		d.wantOutput("config init")
	})
	t.Run("secrets folder", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the rights are others there")
		}
		d := newPatient(t, "")
		if err := os.Chmod(filepath.Join(d.folder, "secrets"), 0o777); err != nil { //nolint:gosec // that is the problem
			t.Fatal(err)
		}
		d.wantProblem("every user can change the folder", "Take away the access")
	})
	t.Run("export folder", func(t *testing.T) {
		d := newPatient(t, "")
		if err := os.Remove(filepath.Dir(d.export)); err != nil {
			t.Fatal(err)
		}
		d.wantProblem("Export folder: open "+filepath.Dir(d.export), "source.path")
	})
	t.Run("no right to change files", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("everything is allowed here")
		}
		d := newPatient(t, "")
		if err := os.Chmod(filepath.Dir(d.export), 0o500); err != nil {
			t.Fatal(err)
		}
		d.wantProblem("can't change files", "make and delete files")
	})
	t.Run("database", func(t *testing.T) {
		d := newPatient(t, "")
		if err := os.Remove(d.db); err != nil {
			t.Fatal(err)
		}
		d.wantProblem("open the database", "--create-db")
	})
	t.Run("audit key", func(t *testing.T) {
		d := newPatient(t, "")
		d.target(0, "enable", "google") // writes to the audit log
		d.examine(0)
		d.wantOutput("its key can be read", "it is turned on, so runs can change it")
		if err := os.Remove(filepath.Join(d.folder, "secrets", "audit-key")); err != nil {
			t.Fatal(err)
		}
		d.wantProblem("Audit log: its key can't be read", "audit new-key")
	})
	t.Run("directory file", func(t *testing.T) {
		d := newPatient(t, "")
		write(t, d.directory, "nonsense\n")
		d.wantProblem("Target google", "file_targets.google")
	})
}

func TestDoctorChecksCredentials(t *testing.T) {
	const dashboard = "dashboard: {url: 'https://e.example.org', listen: '127.0.0.1:8443', certificate: '%s', sign_in: google, domain: example.org, client_id: app-1, roles: {admin: [a@example.org]}}\n"
	files, _, _ := dashboardFixture(t) // for its certificate, which expires in an hour
	keys, err := secrets.Open(files.secrets)
	if err != nil {
		t.Fatal(err)
	}
	key, err := keys.Get(tlsKeyName)
	if err != nil {
		t.Fatal(err)
	}
	certificate := readFile(t, filepath.Join(filepath.Dir(files.settings), "cert.pem"))

	d := newPatient(t, "")
	path := filepath.Join(d.folder, "cert.pem")
	d.write(strings.Replace(dashboard, "%s", path, 1) + "alerts: {webhook: 'https://example.org'}\n")
	d.secret(clientSecretName, madeUpSecret)
	d.secret(config.WebhookSecretName, "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	d.secret(tlsKeyName, key.Reveal())
	d.wantProblem("the certificate for dashboard-tls-key can't be read", "PEM file")
	write(t, path, certificate)
	d.examine(0)
	d.wantOutput("dashboard-tls-key expires on", "dashboard-client-secret is stored, but it doesn't say when it expires", "alerts.expires", "add --send-test")

	_, other := certificateAndKey(t, time.Now().Add(time.Hour))
	d.secret(tlsKeyName, other)
	d.wantProblem("private key", "secrets set dashboard-tls-key")
	old, other := certificateAndKey(t, time.Now().Add(-time.Minute))
	d.secret(tlsKeyName, other)
	write(t, path, old)
	d.wantProblem("dashboard-tls-key expired on", "Get a new one")
	write(t, path, certificate)
	d.secret(tlsKeyName, key.Reveal())

	d.write(strings.Replace(dashboard, "%s", path, 1) + "alerts: {webhook: 'https://example.org', expires: {dashboard-client-secret: 2020-01-01}}\n")
	d.wantProblem("dashboard-client-secret expired on January 1, 2020", "secrets set dashboard-client-secret")
	d.write("alerts: {webhook: 'https://example.org', expires: {dashboard-client-secret: 2099-01-01}}\n")
	d.examine(0)

	d.secret(config.WebhookSecretName, madeUpSecret)
	d.wantProblem("alert-webhook-secret can't be used", "secrets set alert-webhook-secret")
	if err := os.Remove(filepath.Join(d.folder, "secrets", config.WebhookSecretName)); err != nil {
		t.Fatal(err)
	}
	d.examine(1)
	if strings.Count(d.stdout, "secrets set alert-webhook-secret") == 0 {
		t.Errorf("a missing key:\n%s", d.stdout)
	}
}

// write replaces everything that newPatient was given.
func (d *district) write(more string) {
	d.t.Helper()
	before, _, _ := strings.Cut(strings.ReplaceAll(readFile(d.t, d.settings), "\r\n", "\n"), "\ndashboard:")
	before, _, _ = strings.Cut(before, "\nalerts:")
	write(d.t, d.settings, strings.TrimRight(before, "\n")+"\n"+more)
}

// checkedOutbox can be tried without a message, like email.
type checkedOutbox struct {
	outbox
	checks int
}

func (c *checkedOutbox) Check(ctx context.Context) error {
	c.checks++
	if c.deliver != nil {
		return c.deliver(ctx)
	}
	return nil
}

func TestDoctorTriesAlerts(t *testing.T) {
	d := newPatient(t, "alerts: {email: {server: mail.example.org, from: e@example.org, to: [it@example.org]}}\n")
	o := &checkedOutbox{outbox: outbox{t: t}}
	real := openSender
	openSender = func(string, *config.Alerts, string) (alert.Sender, error) { return o, nil }
	t.Cleanup(func() { openSender = real })
	d.examine(0)
	if o.checks != 1 || len(o.tries) != 0 {
		t.Errorf("%d checks and %d messages", o.checks, len(o.tries))
	}
	d.examine(0, "--send-test")
	d.wantOutput("a test message was sent")
	if o.checks != 1 || len(o.arrived) != 1 || o.arrived[0].Title != "Test message" {
		t.Errorf("%d checks, messages %v", o.checks, o.arrived)
	}
	o.fail(func(context.Context) error { return errors.New("the mail server refused the username") })
	d.wantProblem("Email: the mail server refused the username", "secrets set smtp-password")
	d.examine(1, "--send-test")
	d.wantOutput("the test message: the mail server refused")
}

func TestDoctorChecksTheDirectory(t *testing.T) {
	d, tenant, _, _ := newEntraDistrict(t)
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	d.examine(0)
	d.wantOutput("entra-certificate expires on", "Sign-in with the certificate")
	settings, err := config.Load(d.settings)
	if err != nil {
		t.Fatal(err)
	}
	if dates, _ := expiryDates(settings, filepath.Join(d.folder, "secrets")); dates[alert.EntraCertificate].Before(time.Now()) {
		t.Errorf("the dates are %v", dates)
	}
	tenant.RoleScope = ""
	d.examine(1)
	d.wantOutput("The User Administrator role on the administrative unit", "missing")
	d.secret(entra.SecretName, "nonsense")
	d.examine(1)
	d.wantOutput("the certificate for entra-certificate can't be read", "enrollwright secrets set entra-certificate", "docs/entra-setup.md")
	if w := wrote(tenant); len(w) != 0 {
		t.Errorf("sent %q", w)
	}
}

func TestDoctorArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"--config", "x", "more"}, {"--config", "x", "--db", ""}, {"--other"}} {
		var out bytes.Buffer
		if code := doctorCommand(t.Context(), args, &out, &out); code != 2 || !strings.Contains(out.String(), "Usage: enrollwright doctor") {
			t.Errorf("%q: %d, %s", args, code, &out)
		}
	}
}
