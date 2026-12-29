// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	joseInGoogle = "g-2,,31jobriennune,31jobriennune@students.example.org,true,/Students/200/Grade 8,,false,"
	joseInAD     = `a-2,,31jobriennune,31jobriennune@students.example.org,true,"OU=Grade 8,OU=200,OU=Students",,false,`
)

func (d *district) adopt(wantCode int, args ...string) {
	d.t.Helper()
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return adoptCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
	// A person can send the output to someone for help.
	for _, private := range []string{"Núñez", "nunez", "jobrien", "asmith", "@students"} {
		if text := d.stdout + d.stderr; strings.Contains(strings.ToLower(text), strings.ToLower(private)) {
			d.t.Errorf("the output has %q:\n%s", private, text)
		}
	}
}

// scan returns the file that a scan wrote.
func (d *district) scan() string {
	d.t.Helper()
	path := filepath.Join(d.t.TempDir(), "accounts.csv")
	before := readFile(d.t, d.directory)
	d.adopt(0, "scan", "--out", path, "--school-year", d.schoolYear)
	if readFile(d.t, d.directory) != before {
		d.t.Fatal("a scan changed the directory")
	}
	return path
}

// matches returns "result sign" of each row by target ID and student number.
func matches(t *testing.T, path string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, r := range adoptRows(t, path)[1:] {
		found[strings.TrimPrefix(r[17], "'")+" "+strings.TrimPrefix(r[6], "'")] = strings.TrimSpace(r[3] + " " + r[5])
	}
	return found
}

func adoptRows(t *testing.T, path string) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(readFile(t, path), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// decide fills in the accept column, by target ID.
func decide(t *testing.T, path string, decisions map[string]string) {
	t.Helper()
	rows := adoptRows(t, path)
	for id, decision := range decisions {
		i := slices.IndexFunc(rows, func(r []string) bool { return strings.TrimPrefix(r[17], "'") == id })
		if i < 0 {
			t.Fatalf("no row for %s in %q", id, rows)
		}
		rows[i][0] = decision
	}
	var b bytes.Buffer
	if err := csv.NewWriter(&b).WriteAll(rows); err != nil {
		t.Fatal(err)
	}
	write(t, path, b.String())
}

// existing starts a district with José's account in both targets. No scan has
// finished yet.
func existing(t *testing.T, more ...string) (*district, string) {
	t.Helper()
	d := newDistrict(t, "google.csv")
	ad := d.addAD()
	d.unscanned = true
	write(t, d.directory, readFile(t, d.directory)+strings.Join(append(more, ""), "\n"))
	write(t, ad, readFile(t, ad)+joseInAD+"\n")
	sleepUntil(2027, time.March, 1)
	d.receive("01-spring.csv")
	d.plan(10, "create", "--create-db") // only an update of the linked account
	if strings.Contains(d.stdout, "CREATE") {
		t.Errorf("accounts would be created without a scan:\n%s", d.stdout)
	}
	d.wantOutput("scan_needed", `Run "enrollwright adopt scan"`)
	d.target(0, "enable", "google")
	d.target(0, "enable", "active_directory")
	return d, ad
}

// José has an account in both targets. They are linked, nobody gets a second one,
// and the username is José's for good.
func TestAdoptExistingAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, ad := existing(t)
		google := strings.Split(readFile(t, d.directory), "\n")

		file := d.scan()
		d.wantOutput("google (file)            1               1         0          0", "active_directory (file)  0               1         0          0", "No account was changed.")
		if got := matches(t, file); len(got) != 2 || got["g-2 001003"] != "proposed email" || got["a-2 001003"] != "proposed email" {
			t.Errorf("got %q", got)
		}
		if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("the file is %v, %v", info.Mode(), err)
		}

		// Undecided: everyone else gets an account, José doesn't.
		d.plan(10, "create")
		d.applyPlan(0, "2")
		if n := strings.Count(readFile(t, ad)+readFile(t, d.directory), "31jobriennune,"); n != 2 {
			t.Errorf("there are %d accounts with José's username", n)
		}

		decide(t, file, map[string]string{"g-2": "yes", "a-2": "YES"})
		d.adopt(0, "apply", file)
		d.wantOutput("Linked 2 accounts.")
		after := readFile(t, d.directory)
		if want := strings.Replace(joseInGoogle, "g-2,,", "g-2,001003,", 1); !strings.Contains(after, want) {
			t.Errorf("more or less than the student number changed:\n%s", after)
		}
		if !strings.Contains(after, strings.TrimSpace(google[3])) {
			t.Error("the admin's account was changed")
		}
		if !strings.Contains(readFile(t, ad), strings.Replace(joseInAD, "a-2,,", "a-2,001003,", 1)) {
			t.Errorf("AD:\n%s", readFile(t, ad))
		}
		d.adopt(0, "apply", file)
		d.wantOutput("Linked 0 accounts. Linked earlier: 2.")

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", d.db, "--format", "csv"}, &out, &out); code != 0 {
			t.Fatal(out.String())
		}
		for _, want := range []string{"adopt_scan", "A person accepted this match from scan 1."} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("the audit log doesn't have %q:\n%s", want, out.String())
			}
		}
		out.Reset()
		if code := auditCommand(t.Context(), []string{"verify", "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets")}, &out, &out); code != 0 {
			t.Errorf("audit verify: %s", out.String())
		}

		// A new student whose first choice is the same username gets another one.
		write(t, d.export, readFile(t, filepath.Join(sampleData, "powerschool", "01-spring.csv"))+
			"001020,0,Jo,,Obrien-Nunez,8,200,,\n")
		d.plan(10, "create")
		d.applyPlan(0, "3")
		for _, text := range []string{readFile(t, d.directory), readFile(t, ad)} {
			if !strings.Contains(text, ",001020,31jobriennune2,") || strings.Count(text, ",001003,") != 1 || !strings.Contains(text, "2,001003,31jobriennune,") {
				t.Errorf("got\n%s", text)
			}
		}
		d.plan(0, "create")
	})
}

// "no" is remembered. If it leaves one account of several, that one is proposed.
func TestAdoptConflicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, ad := existing(t,
			"g-4,,jose,jose@students.example.org,true,/Students,,false,",
			"g-5,,31jobriennune.old,31jobriennune@old.example.org,true,/Students,,false,",
			"g-6,,31jobriennune-x,other@example.org,true,/Students,,false,")
		// Two accounts that fit: one by its email, and one by its username.
		write(t, d.directory, strings.Replace(readFile(t, d.directory), joseInGoogle, "g-2,,jose1,31jobriennune@students.example.org,true,/Students,,false,", 1))
		write(t, d.directory, strings.Replace(readFile(t, d.directory), "31jobriennune.old,", "31jobriennune,", 1))
		file := d.scan()
		got := matches(t, file)
		if got["g-2 001003"] != "conflict email" || got["g-5 001003"] != "conflict username" || got["g-4 "] != "no match" || got["a-2 001003"] != "proposed email" {
			t.Fatalf("got %q", got)
		}
		d.wantOutput("Conflicts:", "001003")

		before := readFile(t, d.directory) + readFile(t, ad)
		decide(t, file, map[string]string{"g-5": "yes", "a-2": "yes"})
		d.adopt(2, "apply", file)
		if !strings.Contains(d.stderr, "a conflict can't be accepted") || readFile(t, d.directory)+readFile(t, ad) != before {
			t.Errorf("%s", d.stderr)
		}

		decide(t, file, map[string]string{"g-5": "no", "a-2": ""})
		d.adopt(0, "apply", file)
		d.wantOutput("Linked 0 accounts. Remembered 1 account as not the student's. Not decided yet: 2.")
		if readFile(t, d.directory)+readFile(t, ad) != before {
			t.Error("a directory changed")
		}

		second := d.scan()
		if got := matches(t, second); got["g-2 001003"] != "proposed email" || got["g-5 "] != "no match" {
			t.Errorf("after the no: %q", got)
		}
		d.adopt(2, "apply", file)
		if !strings.Contains(d.stderr, "it is from scan 1, but the last scan is number 2") {
			t.Errorf("an older file: %s", d.stderr)
		}

		// With a no to every account, a new one is made, under another username.
		decide(t, second, map[string]string{"g-2": "no", "a-2": "no"})
		d.adopt(0, "apply", second)
		d.plan(10, "create")
		d.applyPlan(0, "2")
		for _, text := range []string{readFile(t, d.directory), readFile(t, ad)} {
			if strings.Count(text, ",001003,") != 1 || !strings.Contains(text, ",001003,31jobriennune2,") {
				t.Errorf("José has no new account:\n%s", text)
			}
		}
	})
}

// What changed after the scan is left out, and the rest goes on.
func TestAdoptAfterChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, ad := existing(t)
		file := d.scan()
		decide(t, file, map[string]string{"g-2": "yes", "a-2": "yes"})

		d.target(0, "disable", "google")
		write(t, ad, strings.Replace(readFile(t, ad), "a-2,,31jobriennune,", "a-2,,renamed,", 1))
		before := readFile(t, d.directory) + readFile(t, ad)
		d.adopt(12, "apply", file)
		d.wantOutput("Linked 0 accounts.", "Not done:", "the target is turned off", "the account changed after the scan. Scan again")
		if readFile(t, d.directory)+readFile(t, ad) != before {
			t.Error("a directory changed")
		}

		d.target(0, "enable", "google")
		d.adopt(12, "apply", file)
		d.wantOutput("Linked 1 account.", "the account changed after the scan")
		if !strings.Contains(readFile(t, d.directory), "g-2,001003,") || strings.Contains(readFile(t, ad), "001003") {
			t.Errorf("got\n%s\n%s", readFile(t, d.directory), readFile(t, ad))
		}

		// Someone else linked the account.
		write(t, ad, strings.Replace(readFile(t, ad), "a-2,,renamed,", "a-2,001999,31jobriennune,", 1))
		d.adopt(12, "apply", file)
		d.wantOutput("Linked 0 accounts. Linked earlier: 1.", "it is a conflict now: the account has a student number that was never imported")
	})
}

func TestAdoptArguments(t *testing.T) {
	d := newDistrict(t, "google.csv")
	for _, args := range [][]string{{"other"}, {"scan"}, {"scan", "x", "--out", "y"}, {"apply"}, {"apply", "a", "b"}, {"apply", "a", "--out", "b"}, {"scan", "--out", "y", "--school-year", "27"}} {
		d.adopt(2, args...)
	}
	out := filepath.Join(d.folder, "out.csv")
	d.adopt(1, "scan", "--out", out) // no database
	synctest.Test(t, func(t *testing.T) {
		sleepUntil(2027, time.March, 1)
		d := newDistrict(t, "google.csv")
		d.receive("01-spring.csv")
		d.plan(10, "create", "--create-db")
		write(t, out, "mine")
		d.adopt(2, "scan", "--out", out)
		if readFile(t, out) != "mine" {
			t.Error("a file was replaced")
		}
		d.adopt(2, "scan", "--out", filepath.Join(d.folder, "missing", "out.csv"))
		if !strings.Contains(d.stderr, "the folder for --out does not exist") {
			t.Error(d.stderr)
		}
	})
}
