// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

func (d *district) reset(wantCode int, args ...string) {
	d.t.Helper()
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		if args[0] == "status" { // it needs no secrets
			args = args[:len(args)-2]
		}
		return passwordsCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
}

var newPassword = regexp.MustCompile(`New password: (\S+)`)

// leaveReset changes the reset of pupil as if Google had been down, and as if it
// had given another password.
func (d *district) leaveReset(password string) {
	d.t.Helper()
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	if err != nil {
		d.t.Fatal(err)
	}
	ciphertext, err := keys.Encrypt(core.NewSecret(password), pupil)
	if err != nil {
		d.t.Fatal(err)
	}
	db, err := sql.Open("sqlite", d.db)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(d.t.Context(), "UPDATE password_resets SET ciphertext = ?; UPDATE password_reset_accounts SET done = 0 WHERE target = 'google'", ciphertext); err != nil {
		d.t.Fatal(err)
	}
}

func TestPasswordsReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		ad := s.addAD()
		sleepUntil(2027, time.March, 1)
		s.export()
		s.plan(10, "create", "--create-db")
		s.target(0, "enable", "active_directory")
		s.target(0, "enable", "google")
		s.applyPlan(0, "1")
		username := strings.Split(s.row(pupil), ",")[2]
		first := s.newPassword("300", username)
		time.Sleep(time.Hour)

		s.reset(0, "reset", "--student-number", pupil)
		found := newPassword.FindAllStringSubmatch(s.stdout, -1)
		if len(found) != 1 || strings.Contains(s.stdout+s.stderr, "Mei") {
			t.Fatalf("stdout %q, stderr %q", s.stdout, s.stderr)
		}
		s.wantOutput("Student "+pupil+", grade 9, school 300.", "It is not shown again. The student has to choose another one",
			"active_directory (file): "+username+" has the new password.", "google (file): "+username+" has the new password.")
		password := found[0][1]
		for _, path := range []string{ad, s.directory} {
			if !signsIn(t, path, username, password) || signsIn(t, path, username, first) {
				t.Errorf("%s has the wrong password", filepath.Base(path))
			}
		}
		out := filepath.Join(s.folder, "after.html")
		s.passwords(0, "--school", "300", "--out", out)
		if strings.Contains(readFile(t, out), first) || strings.Contains(readFile(t, out), password) {
			t.Error("the printed sheet has a password of the student")
		}
		s.reset(0, "status")
		s.wantOutput("Every password reset has reached")
		s.reset(0, "retry")
		s.plan(0, "create") // nothing for a plan to change

		const late = "Quiet-Maple-Lantern-42"
		s.leaveReset(late)
		s.reset(12, "status")
		s.wantOutput(pupil, "passwords retry", "March 15, 2027")
		s.reset(0, "retry")
		s.wantOutput("Student "+pupil+": google (file): "+username+" has the new password.", "Every password reset has reached")
		if strings.Contains(s.stdout+s.stderr, late) {
			t.Error("the retry showed the password")
		}
		if !signsIn(t, s.directory, username, late) {
			t.Error("the retry did not set the password")
		}

		before := readFile(t, ad) + readFile(t, s.directory)
		s.reset(1, "reset", "--student-number", "777")
		if !strings.Contains(s.stderr, "Nothing was changed") {
			t.Errorf("stderr %q", s.stderr)
		}
		s.target(0, "disable", "google")
		s.reset(1, "reset", "--student-number", pupil)
		s.reset(2, "reset")
		s.reset(2, "retry", "--student-number", pupil)
		if readFile(t, ad)+readFile(t, s.directory) != before {
			t.Error("a refused reset changed something")
		}
	})
}

// An older plan must not replace the password that staff gave the student.
func TestOlderPlanKeepsTheResetPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		username := strings.Split(s.row(pupil), ",")[2]
		sleepUntil(2027, time.April, 1)
		s.rows[pupil] = "2,Mei,,Li,9,300,2027-04-01,T1"
		s.export()
		s.run(pupil, leaves...)
		sleepUntil(2027, time.April, 5)
		s.rows[pupil] = "0,Mei,,Li,9,300,,"
		s.export()
		s.plan(10, "create", "--details")
		s.wantOutput("set_password")
		s.reset(1, "reset", "--student-number", pupil) // the account is still off

		time.Sleep(time.Minute)
		s.editRow(pupil, ",false,", ",true,") // someone couldn't wait
		s.reset(0, "reset", "--student-number", pupil)
		password := newPassword.FindStringSubmatch(s.stdout)[1]
		s.applyPlan(12, "3")
		if !strings.Contains(s.stdout, "changed after the plan") && !strings.Contains(s.stdout, "staff reset") {
			t.Errorf("stdout %q", s.stdout)
		}
		if !signsIn(t, s.directory, username, password) {
			t.Error("the plan replaced the password")
		}
	})
}

func TestPrintReset(t *testing.T) {
	const password = "Quiet-Maple-Lantern-42"
	student := core.Student{StudentNumber: "0001", First: "Mei", School: "300"}
	worked := reset.Account{Name: "AD", Username: "s1", Done: true}
	failed := reset.Account{Name: "Google", Username: "s1", Why: "it was busy", Detail: "Mei Li is busy"}
	for name, tt := range map[string]struct {
		result reset.Result
		names  bool
		want   string
	}{
		"partly": {reset.Result{Student: student, Password: core.NewSecret(password), Accounts: []reset.Account{worked, failed}}, false,
			"does not have the new password for certain, because it was busy.\n\nThe passwords differ until"},
		"names":   {reset.Result{Student: student, Password: core.NewSecret(password), Accounts: []reset.Account{worked, failed}}, true, `("Mei Li is busy")`},
		"unclear": {reset.Result{Student: student, Unclear: true, Accounts: []reset.Account{failed}}, false, "Reset it again."},
		"refused": {reset.Result{Student: student, Accounts: []reset.Account{failed}}, false, "The old one still works."},
		"missing": {reset.Result{Student: student, Password: core.NewSecret(password), Accounts: []reset.Account{worked}, Missing: []string{"Google"}}, false,
			"Google: no account is linked"},
	} {
		var stdout, stderr bytes.Buffer
		if err := printReset(&tt.result, resetOptions{showNames: tt.names}, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}
		text := stdout.String()
		if !strings.Contains(text, tt.want) || strings.Contains(text, "Mei") != tt.names || strings.Contains(stderr.String(), privacyReminder) != tt.names {
			t.Errorf("%s: %q, %q", name, text, stderr.String())
		}
		if strings.Contains(text, password) == tt.result.Password.IsZero() {
			t.Errorf("%s: the password is shown: %q", name, text)
		}
	}
}
