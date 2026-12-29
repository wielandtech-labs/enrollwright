// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func (d *district) command(run func(context.Context, []string, *bytes.Buffer, *bytes.Buffer) int, wantCode int, args ...string) {
	d.t.Helper()
	var stdout, stderr bytes.Buffer
	args = append(args, "--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets"))
	code := run(d.t.Context(), args, &stdout, &stderr)
	d.stdout, d.stderr = stdout.String(), stderr.String()
	if code != wantCode {
		d.t.Fatalf("%q: exit code %d, want %d\n%s%s", args[0], code, wantCode, d.stdout, d.stderr)
	}
}

func (d *district) applyPlan(wantCode int, args ...string) {
	d.t.Helper()
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return applyCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
}

func (d *district) target(wantCode int, args ...string) {
	d.t.Helper()
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return targetCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
}

// addAD adds a second target to the settings, and returns its file.
func (d *district) addAD() string {
	d.t.Helper()
	path := filepath.Join(d.folder, "ad.csv")
	write(d.t, path, readFile(d.t, filepath.Join(sampleData, "directory", "empty.csv")))
	text := strings.ReplaceAll(readFile(d.t, d.settings), "\r\n", "\n") // git may check it out with these
	for old, new := range map[string]string{
		"targets: [google]": "targets: [active_directory, google]",
		"file_targets:\n":   "file_targets:\n  active_directory: '" + path + "'\n",
	} {
		if strings.Count(text, old) != 1 {
			d.t.Fatalf("the settings don't have %q once", old)
		}
		text = strings.Replace(text, old, new, 1)
	}
	write(d.t, d.settings, text)
	return path
}

// passwordHashes finds what the file connector saves. Every hash has its own salt.
var passwordHashes = regexp.MustCompile(`pbkdf2-sha256\$[^,\n]+`)

// wantFile compares a CSV file with one in testdata/expected.
func wantFile(t *testing.T, path, expected string) {
	t.Helper()
	lines := func(path string) string { return strings.ReplaceAll(readFile(t, path), "\r\n", "\n") }
	want := lines(filepath.Join(sampleData, "expected", expected))
	if got := passwordHashes.ReplaceAllString(lines(path), "HASH"); got != want {
		t.Errorf("%s: got\n%s\nwant\n%s", expected, got, want)
	}
}

// The sample exports in order, from empty directories to the day on which the
// graduates' accounts are turned off.
func TestApplySampleExports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		ad := d.addAD()
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")

		empty := readFile(t, d.directory)
		d.applyPlan(1, "1")
		if !strings.Contains(d.stderr, "turned off") || readFile(t, d.directory) != empty || readFile(t, ad) != empty {
			t.Errorf("a target that nobody turned on: %s", d.stderr)
		}
		d.target(0, "enable", "google")
		d.target(0, "enable", "active_directory")
		d.applyPlan(0, "1")
		d.wantOutput("Plan 1: made 40 of 40 changes.")
		wantFile(t, d.directory, "google-1-spring.csv")
		wantFile(t, ad, "active_directory-1-spring.csv")
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: applied", "All 40 changes are made.")
		d.plan(0, "create") // a second run changes nothing

		sleepUntil(2027, time.April, 12)
		d.receive("02-transfers.csv")
		d.plan(10, "create")
		d.applyPlan(0, "2")
		wantFile(t, d.directory, "google-2-transfers.csv")
		wantFile(t, ad, "active_directory-2-transfers.csv")

		sleepUntil(2027, time.July, 10)
		d.finishRollover(2027)
		d.receive("03-after-rollover.csv")
		d.plan(10, "create", "--school-year", "2028")
		d.applyPlan(0, "3")
		wantFile(t, d.directory, "google-3-after-rollover.csv")
		wantFile(t, ad, "active_directory-3-after-rollover.csv")

		sleepUntil(2027, time.August, 2)
		d.plan(0, "create", "--school-year", "2028")
		sleepUntil(2027, time.August, 3)
		d.plan(10, "create", "--school-year", "2028")
		d.applyPlan(0, "4")
		wantFile(t, d.directory, "google-4-graduates-off.csv")
		wantFile(t, ad, "active_directory-4-graduates-off.csv")
		d.plan(0, "create", "--school-year", "2028")

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"verify", "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets")}, &out, &out); code != 0 {
			t.Errorf("audit verify: %s", out.String())
		}
	})
}

// Accounts that aren't linked to a student stay as they are.
func TestApplyToExistingDirectory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "google.csv")
		before := strings.Split(readFile(t, d.directory), "\n")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")
		d.target(0, "enable", "google")
		d.applyPlan(0, "1")
		after := strings.Split(readFile(t, d.directory), "\n")
		for _, i := range []int{2, 3} { // the account that may be José's, and an admin
			// The new columns are empty for them.
			rest, same := strings.CutPrefix(after[i], strings.TrimSpace(before[i]))
			if !same || strings.Trim(rest, ",\r") != "" {
				t.Errorf("row %d was %q and is %q", i, before[i], after[i])
			}
		}
		if n := strings.Count(strings.Join(after, "\n"), ",001012,"); n != 1 {
			t.Errorf("Ivy Dunn has %d accounts", n)
		}
	})
}

func TestApplyNeedsApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		text := readFile(t, filepath.Join(sampleData, "powerschool", "01-spring.csv"))
		row := strings.Split(text, "\n")[1]
		for i := range 26 {
			text += strings.ReplaceAll(row, "001001", "0020"+string(rune('0'+i/10))+string(rune('0'+i%10))) + "\n"
		}
		write(t, d.export, text)
		d.plan(11, "create", "--create-db")
		d.target(0, "enable", "google")
		before := readFile(t, d.directory)
		d.applyPlan(11, "1")
		if !strings.Contains(d.stderr, "plan approve 1") || readFile(t, d.directory) != before {
			t.Errorf("without approval: %s", d.stderr)
		}
		d.plan(0, "approve", "1", "--reason", "new school")
		d.applyPlan(0, "1")
		d.applyPlan(1, "1")
	})
}

func TestApplyPartly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		d.addAD()
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")
		d.target(0, "enable", "active_directory")
		d.applyPlan(12, "1")
		d.wantOutput("made 20 of 40", `run "enrollwright target enable google"`, `run "enrollwright apply 1"`)
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: partial", "20 of 40 changes are made.")

		// Someone gives a new student's username to another one in Google.
		row := "x,001009,30ASMITH,x@example.org,true,/Staff,,false,\n"
		write(t, d.directory, readFile(t, d.directory)+row)
		d.target(0, "enable", "google")
		d.applyPlan(12, "1")
		d.wantOutput("after 20 in earlier runs", "Not changed:", "001001", "google (file)", "it changed after the plan was made")
		if strings.Contains(d.stdout, "taken") || strings.Contains(strings.ToLower(d.stdout), "asmith") {
			t.Errorf("the connector's message is shown without --show-names:\n%s", d.stdout)
		}
		d.applyPlan(12, "1", "--show-names")
		d.wantOutput("the username is taken")
	})
}

func TestTargetCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		d.target(1, "enable", "google") // no database
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")
		d.target(0, "list")
		d.wantOutput("google (file)  off")
		d.target(0, "enable", "google")
		d.wantOutput("Turned on google (file).")
		d.target(0, "list")
		person, err := currentPerson()
		if err != nil {
			t.Fatal(err)
		}
		d.wantOutput("google (file)  on", person, "March 1, 2027")
		d.target(0, "disable", "google")
		d.target(0, "list")
		d.wantOutput("google (file)  off")
		d.applyPlan(1, "1")

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", d.db, "--format", "csv"}, &out, &out); code != 0 {
			t.Fatal(out.String())
		}
		for _, want := range []string{"google (file),,enable_target", ",google,,disable_target", person} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the audit log doesn't have %q:\n%s", want, out.String())
			}
		}

		for _, args := range [][]string{{"other"}, {"enable"}, {"enable", "entra"}, {"enable", "google", "x"}, {"list", "google"}} {
			d.target(2, args...)
		}
		for _, args := range [][]string{{}, {"x"}, {"0"}, {"1", "2"}} {
			d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
				return applyCommand(ctx, args, stdout, stderr)
			}, 2, append(args, "--show-names")...)
		}
	})
}

// A real Google Workspace is another target than the CSV file that stood in for
// it. None of this sends anything.
func TestRealGoogleTarget(t *testing.T) {
	d := newDistrict(t, "google.csv")
	text := strings.ReplaceAll(readFile(t, d.settings), "\r\n", "\n")
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	d.target(0, "enable", "google")
	d.target(0, "check", "google")
	d.wantOutput("is a CSV file")

	real := strings.Replace(text, "file_targets:\n  google:", "#", 1)
	if real == text {
		t.Fatal("the settings have no file target")
	}
	write(t, d.settings, real)
	d.target(2, "list")
	if !strings.Contains(d.stderr, "google.customer_id") || !strings.Contains(d.stderr, "google.group_domain") {
		t.Errorf("settings without the section: %s", d.stderr)
	}
	write(t, d.settings, real+"\ngoogle:\n  customer_id: C0test\n  group_domain: students.example.org\n")
	for _, command := range []string{"check", "enable"} {
		d.target(1, command, "google")
		if !strings.Contains(d.stderr, "google-service-account") {
			t.Errorf("%s without a key: %s", command, d.stderr)
		}
	}

	key, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "a@example.iam.gserviceaccount.com", "private_key": "made up",
		"token_uri": "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Set(googleKeyName, core.NewSecret(string(key))); err != nil {
		t.Fatal(err)
	}
	d.target(0, "list")
	d.wantOutput("google (C0test)", "off") // only the file was turned on
	d.target(0, "enable", "google")
	d.target(0, "list")
	d.wantOutput("google (C0test)", "on")
	write(t, d.settings, strings.Replace(readFile(t, d.settings), "C0test", "C0real", 1))
	d.target(0, "list")
	d.wantOutput("google (C0real)", "off")
}

func TestPrintChecks(t *testing.T) {
	for _, tc := range []struct {
		state connector.CheckState
		ok    bool
		want  string
	}{
		{connector.CheckOK, true, "nothing is missing"},
		{connector.CheckMissing, false, "1 missing"},
		{connector.CheckUnconfirmed, true, "1 could not be confirmed"},
	} {
		var out bytes.Buffer
		ok, err := printChecks("google (C0test)", []connector.Check{{Permission: "Users > Read", State: tc.state, Detail: "why"}}, &out)
		if err != nil || ok != tc.ok || !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "Users > Read") {
			t.Errorf("%s: %t, %v\n%s", tc.state, ok, err, out.String())
		}
	}
}
