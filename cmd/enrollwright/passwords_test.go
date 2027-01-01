// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func (d *district) passwords(wantCode int, args ...string) {
	d.t.Helper()
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return passwordsCommand(ctx, args, stdout, stderr)
	}, wantCode, append([]string{"export"}, args...)...)
}

// printed counts the events about printed passwords, by result.
func (d *district) printed() map[string]int {
	d.t.Helper()
	view, err := store.OpenReadOnly(d.t.Context(), d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	found := map[string]int{}
	if err := view.EachAuditEvent(d.t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
		if e.Kind == string(passwords.KindPrint) {
			found[e.Result+": "+e.Reason]++
		}
		return nil
	}); err != nil {
		d.t.Fatal(err)
	}
	return found
}

var slip = regexp.MustCompile(`(?s)<dt>Username</dt><dd>([^<]+)</dd>.*?<dt>Works for</dt><dd>([^<]+)</dd>.*?<dd class="password">([^<]+)</dd>`)

// The whole way from the export to a sheet whose passwords work in both targets.
func TestPasswordsExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		ad := d.addAD()
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db", "--details")
		d.wantOutput("must_change_password")
		out := filepath.Join(d.folder, "sheet.html")
		d.passwords(1, "--school", "300", "--out", out)
		if !strings.Contains(d.stderr, "no first passwords to print") || len(d.printed()) != 0 {
			t.Errorf("before the run: %s, events %v", d.stderr, d.printed())
		}
		d.target(0, "enable", "active_directory")
		d.target(0, "enable", "google")
		d.applyPlan(0, "1")

		d.passwords(0, "--school", "300", "--out", out)
		page := readFile(t, out)
		if !strings.Contains(d.stdout, "6 students") || !strings.Contains(d.stdout, "erased on March 15, 2027") || !strings.Contains(d.stderr, "then delete it") {
			t.Errorf("stdout %q, stderr %q", d.stdout, d.stderr)
		}
		if info, err := os.Stat(out); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("the file's mode: %v, %v", info, err)
		}
		slips := slip.FindAllStringSubmatch(page, -1)
		if len(slips) != 6 {
			t.Fatalf("%d slips, want 6:\n%s", len(slips), page)
		}
		for _, s := range slips {
			if s[2] != "school computers, Google" {
				t.Errorf("%s works in %s", s[1], s[2])
			}
			if strings.Contains(d.stdout+d.stderr, s[3]) {
				t.Error("a password was printed")
			}
			for _, path := range []string{ad, d.directory} {
				if !signsIn(t, path, s[1], s[3]) {
					t.Errorf("%s can't sign in to %s with the printed password", s[1], filepath.Base(path))
				}
			}
		}
		if strings.Contains(page, "Mei") {
			t.Error("the sheet has a student of another school")
		}

		// It never replaces a file, but can be written again.
		d.passwords(2, "--school", "300", "--out", out)
		d.passwords(0, "--school", "300", "--out", filepath.Join(d.folder, "again.html"))
		if readFile(t, filepath.Join(d.folder, "again.html")) != page {
			t.Error("the second sheet is different")
		}
		d.passwords(2, "--school", "999", "--out", filepath.Join(d.folder, "other.html"))
		d.passwords(2, "--school", "300", "--out", filepath.Join(d.folder, "missing", "other.html"))
		d.passwords(2, "--school", "", "--out", filepath.Join(d.folder, "other.html"))
		events := d.printed()
		if reason := "First passwords of school 300, 6 in all."; len(events) != 2 || events["started: "+reason] != 2 || events["ok: "+reason] != 2 {
			t.Errorf("events %v", events)
		}

		// Google must never ask for a new password if AD does.
		rows, err := csv.NewReader(strings.NewReader(readFile(t, d.directory))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(rows[0], ","), "must_change_password") {
			t.Error("the Google accounts have to change their passwords")
		}

		time.Sleep(15 * 24 * time.Hour)
		d.passwords(1, "--school", "300", "--out", filepath.Join(d.folder, "late.html"))
		if _, err := os.Stat(filepath.Join(d.folder, "late.html")); err == nil {
			t.Error("a file was written without any password")
		}
	})
}

func signsIn(t *testing.T, path, username, password string) bool {
	t.Helper()
	dir, err := file.OpenReader("x", path)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := dir.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if a.Username == username {
			ok, err := dir.CheckPassword(t.Context(), a.TargetID, core.NewSecret(password))
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
	}
	return false
}

// Only Google is a target, so Google asks for the new password.
func TestGoogleAloneAsksForANewPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")
		d.target(0, "enable", "google")
		d.applyPlan(0, "1")
		for _, line := range strings.Split(strings.TrimSpace(readFile(t, d.directory)), "\n")[1:] {
			if young := strings.Contains(line, "001004"); strings.HasSuffix(strings.TrimSpace(line), ",true") == young {
				t.Errorf("wrong for the student's grade: %s", line)
			}
		}
	})
}

func TestGuessablePasswordWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDistrict(t, "empty.csv")
		sleepUntil(2027, time.March, 1)
		d.receive("01-spring.csv")
		write(t, d.settings, readFile(t, d.settings)+"password: {initial: 'Welcome-{{ .StudentNumber }}'}\n")
		const warning = "Warning: password.initial is easy to guess"
		d.preview(10, "--create-db")
		if !strings.Contains(d.stderr, warning) {
			t.Errorf("preview: %s", d.stderr)
		}
		d.plan(10, "create")
		if !strings.Contains(d.stderr, warning) {
			t.Errorf("plan create: %s", d.stderr)
		}
		var stdout, stderr bytes.Buffer
		if code := run([]string{"config", "check", "--config", d.settings}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), warning) {
			t.Errorf("config check: code %d, %s", code, stderr.String())
		}
	})
}

// An account that was created turned off gets another password when it is turned
// on. If only one target can be changed that day, the other gets the same one
// later, and the first is left alone.
func TestPasswordOfPreEnrolledStudent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "create_pre_enrolled: true")
		ad := s.addAD()
		sleepUntil(2027, time.March, 1)
		const number = "000099"
		s.rows[number] = "-1,Theo,,Marsh,9,300,,"
		s.export()
		s.plan(10, "create", "--create-db")
		s.target(0, "enable", "google")
		s.target(0, "enable", "active_directory")
		s.applyPlan(0, "1")
		sheet := func(name string) (password, works string) {
			t.Helper()
			out := filepath.Join(s.folder, name)
			s.passwords(0, "--school", "300", "--out", out)
			for _, m := range slip.FindAllStringSubmatch(readFile(t, out), -1) {
				if m[1] == "s"+number {
					return m[3], m[2]
				}
			}
			return "", ""
		}

		// Later than the first password lasts.
		sleepUntil(2027, time.March, 20)
		s.rows[number] = "0,Theo,,Marsh,9,300,,"
		s.rows["000098"] = active // so that there is something to print
		s.export()
		s.plan(10, "create", "--details")
		s.wantOutput("set_password")
		s.target(0, "disable", "active_directory")
		s.applyPlan(12, "2")
		password, works := sheet("one.html")
		if works != "Google" || !signsIn(t, s.directory, "s"+number, password) || signsIn(t, ad, "s"+number, password) {
			t.Fatalf("the password works in %q", works)
		}
		sleepUntil(2027, time.March, 23)
		s.target(0, "enable", "active_directory")
		before := readFile(t, s.directory)
		s.plan(10, "create")
		s.applyPlan(0, "3")
		if readFile(t, s.directory) != before {
			t.Error("the account that was on already was changed")
		}
		again, works := sheet("two.html")
		if again != password || works != "school computers, Google" || !signsIn(t, ad, "s"+number, password) {
			t.Errorf("the same password: %v, works in %q", again == password, works)
		}
		s.plan(0, "create")
	})
}
