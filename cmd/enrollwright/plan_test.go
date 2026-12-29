// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// plan runs a plan command, and checks that the directory stays as it was.
func (d *district) plan(wantCode int, args ...string) {
	d.t.Helper()
	d.scanned(args)
	before := readFile(d.t, d.directory)
	var stdout, stderr bytes.Buffer
	args = append(args, "--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets"))
	code := planCommand(d.t.Context(), args, &stdout, &stderr)
	d.stdout, d.stderr = stdout.String(), stderr.String()
	if code != wantCode {
		d.t.Fatalf("plan %q: exit code %d, want %d\n%s%s", args[0], code, wantCode, d.stdout, d.stderr)
	}
	if readFile(d.t, d.directory) != before {
		d.t.Fatal("a plan command changed the directory")
	}
}

func (d *district) usernames() int {
	d.t.Helper()
	view, err := store.OpenReadOnly(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	saved, err := view.ReservedUsernames(d.t.Context())
	if err != nil {
		d.t.Fatal(err)
	}
	return len(saved)
}

func TestPlanCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		person, err := currentPerson()
		if err != nil {
			t.Fatal(err)
		}
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")

		// The year is checked before anything permanent is saved.
		d.plan(2, "create", "--create-db", "--school-year", "2028")
		if !strings.Contains(d.stderr, "no plan was saved") || d.usernames() != 0 {
			t.Errorf("a wrong school year: %s", d.stderr)
		}
		d.plan(0, "list")
		if d.stdout != "" || !strings.Contains(d.stderr, "no plans yet") {
			t.Errorf("an empty list: %q %q", d.stdout, d.stderr)
		}

		d.plan(10, "create", "--details")
		d.wantOutput("Plan 1: ready", "Made on March 1, 2027 at 12:00 by "+person, "001001", "changes may be applied before March 2, 2027 at 12:00")
		if strings.Contains(d.stdout, "Smith") || strings.Contains(d.stdout, "asmith") {
			t.Errorf("names without --show-names:\n%s", d.stdout)
		}
		if n := d.usernames(); n != 10 {
			t.Errorf("%d usernames saved, want 10", n)
		}
		d.plan(10, "create", "--school-year", "2027")
		d.wantOutput("Plan 1 has the same changes, so no new plan was saved.")
		d.plan(0, "show", "1", "--details", "--show-names")
		d.wantOutput("Alex Smith", "30asmith")
		if !strings.Contains(d.stderr, "Privacy reminder") {
			t.Errorf("no privacy reminder: %q", d.stderr)
		}

		d.plan(1, "approve", "1", "--reason", "ok")
		if !strings.Contains(d.stderr, "it is ready") {
			t.Errorf("approving a plan that needs no approval: %s", d.stderr)
		}
		d.plan(0, "reject", "--reason", "too early", "1")
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: rejected", "Rejected by "+person+`: "too early"`)

		d.plan(10, "create")
		sleepUntil(2027, time.April, 12)
		d.plan(0, "show", "2")
		d.wantOutput("Plan 2: expired", "it is more than 24 hours old")
		d.plan(1, "reject", "2")
		d.receive("02-transfers.csv")
		d.plan(10, "create")
		d.plan(0, "list")
		for i, want := range []string{"ID  MADE ", "3   2027-04-12 13:00  ready", "2   2027-03-01 12:00  expired", "1   2027-03-01 12:00  rejected"} {
			if line := strings.Split(d.stdout, "\n")[i]; !strings.HasPrefix(line, want) {
				t.Errorf("line %d of the list is %q, want %q", i, line, want)
			}
		}

		// The directory already has everything.
		d.apply(d.latest())
		d.plan(0, "create")
		d.wantOutput("Plan 3 has expired", "There is nothing to change.")
	})
}

func TestPlanApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		person, err := currentPerson()
		if err != nil {
			t.Fatal(err)
		}
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		var rows strings.Builder
		text := readFile(t, filepath.Join(sampleData, "powerschool", "01-spring.csv"))
		header, rest, _ := strings.Cut(text, "\n")
		first, _, _ := strings.Cut(rest, "\n")
		rows.WriteString(text)
		if !strings.Contains(first, "001001") || header == "" {
			t.Fatal("the export starts in another way")
		}
		for i := range 26 {
			rows.WriteString(strings.ReplaceAll(first, "001001", "0020"+string(rune('0'+i/10))+string(rune('0'+i%10))) + "\n")
		}
		write(t, d.export, rows.String())

		d.plan(11, "create", "--create-db")
		d.wantOutput("Plan 1: needs_approval", "Over a limit: google: 36 accounts to create", `run "enrollwright plan approve 1"`)
		d.plan(2, "approve", "1")
		d.plan(0, "approve", "1", "--reason", "new school")
		d.wantOutput("Approved plan 1", "as "+person, "It expires on March 2, 2027 at 12:00.")
		d.plan(0, "show", "1")
		d.wantOutput("Plan 1: approved", "by "+person+`: "new school"`)
		d.plan(0, "list")
		d.wantOutput(person)

		db, err := sql.Open("sqlite", d.db)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "UPDATE plan_changes SET after_values = replace(after_values, '/Students', '/Staff') WHERE position = 1"); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{"show", "reject"} {
			d.plan(1, command, "1")
			if !strings.Contains(d.stderr, "the plan was changed in the database") {
				t.Errorf("%s of an edited plan: %s", command, d.stderr)
			}
		}
	})
}

func TestPlanArguments(t *testing.T) {
	d := newDistrict(t, "empty.csv")
	for _, args := range [][]string{
		{"other"}, {"create", "1"}, {"list", "1"}, {"show"}, {"show", "x"}, {"show", "0"}, {"show", "1", "2"},
		{"approve", "1"}, {"approve", "1", "--reason", " "}, {"approve", "--reason", "ok"}, {"list", "--details"},
		{"create", "--school-year", "27"},
	} {
		d.plan(2, args...)
	}
	for _, args := range [][]string{nil, {"list"}} {
		if code := planCommand(t.Context(), args, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 {
			t.Errorf("%q: exit code %d, want 2", args, code)
		}
	}
	d.plan(1, "list") // no database
	write(t, d.settings, "targets: []\n")
	d.plan(2, "list")
	d.plan(2, "create")
}
