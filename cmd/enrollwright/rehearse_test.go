// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// rehearse runs the command, and checks that it changes neither the directory nor the
// database.
func (d *district) rehearse(wantCode int, args ...string) {
	d.t.Helper()
	directory, database := readFile(d.t, d.directory), readFile(d.t, d.db)
	d.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return rehearseCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
	if readFile(d.t, d.directory) != directory || readFile(d.t, d.db) != database {
		d.t.Fatal("a rehearsal changed the directory or the database")
	}
}

// addRow adds an account to the directory, as staff could.
func (s *school) addRow(cells map[string]string) {
	s.t.Helper()
	text := readFile(s.t, s.directory)
	header, _, _ := strings.Cut(text, "\n")
	var row []string
	for _, column := range strings.Split(strings.TrimSpace(header), ",") {
		row = append(row, cells[column])
		delete(cells, column)
	}
	if len(cells) > 0 {
		s.t.Fatalf("the directory has no columns for %v", cells)
	}
	write(s.t, s.directory, strings.TrimSuffix(text, "\n")+"\n"+strings.Join(row, ",")+"\n")
}

// rehearsed takes a school to a rollover plan in July and returns the plan's ID.
func rehearsed(t *testing.T) (*school, string) {
	t.Helper()
	s := newSchool(t, "")
	s.setLifecycle("")
	s.start()
	s.target(0, "disable", "google")
	s.moveUp()
	s.rows["000005"] = "2,Mei,,Li,9,300,2027-05-03,T1" // left
	s.rows["000020"] = "0,Ana,,Cruz,9,300,,"
	s.rows["000021"] = "0,Bo,,Dahl,9,300,,"
	s.rows["000022"] = "0,Cy,,Egan,9,300,,"
	s.rows["000023"] = "0,Di,,Frost,9,300,,"
	s.settle(time.July, 6)
	s.roll(11, []string{"preview", "--reset-passwords", "10"})
	return s, s.lastPlan()
}

const (
	oldPlace, newPlace = "/Students/300/Grade 9,students-300", "/Students/400/Grade 10,students-400"
)

func TestRehearsal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, id := rehearsed(t)

		// Nobody has done anything.
		s.rehearse(10, "--plan", id)
		s.wantOutput("Staff did something extra, not in the plan:    0\n", "New passwords in the plan: 9.")

		s.editRow("000001", oldPlace, newPlace)
		s.editRow("000002", oldPlace, "/Students/400/Grade 10,students-300")
		s.editRow("000003", oldPlace, "/Students/400/Mei Li,students-400")
		s.editRow("000005", ",true,", ",false,")
		s.editRow("000006", oldPlace, newPlace+";Mei Li fan club")
		gone := s.deleteRow("000007")
		s.editRow("000008", oldPlace, newPlace)
		s.editRow("000008", ",true,", ",false,")
		account := func(id, number, username, first, last string) {
			s.addRow(map[string]string{
				"target_id": id, "student_number": number, "username": username, "email": username + "@students.example.org", "enabled": "true",
				"placement": "/Students/300/Grade 9", "groups": "students-300", "privileged": "false",
				"field.first_name": first, "field.last_name": last, "field.display_name": first + " " + last,
			})
		}
		account("new-20", "000020", "anacruz", "Ana", "Cruz")
		account("new-21", "", "bodahl", "Bo", "Dahl")
		account("new-22", "", "s000022", "Cy", "Egan")
		account("new-99", "", "visitor", "Vera", "Visitor")

		// The plan has expired, and can still be compared.
		sleepUntil(2027, time.July, 12)
		out := filepath.Join(s.folder, "differences.csv")
		s.rehearse(10, "--plan", id, "--out", out)
		s.wantOutput("The plan can't be applied any more: it is more than 24 hours old.", "Wrote "+out)
		rows, err := csv.NewReader(strings.NewReader(readFile(t, out))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows[1:] {
			if r[3] != "000004" && r[3] != "000009" && r[3] != "000010" { // untouched
				got = append(got, strings.Join([]string{r[0], r[3], r[4], r[5], r[7], r[8]}, "|"))
			}
		}
		id2 := func(number string) string {
			if number == "000007" {
				return strings.Split(gone, ",")[0]
			}
			return strings.Split(s.row(number), ",")[0]
		}
		want := []string{
			"differs|000003|" + id2("000003") + "|move|placement: /Students/400/Grade 10|placement: (hidden)",
			"differs|000007|" + id2("000007") + "|move|placement: /Students/400/Grade 10|",
			"differs|000007|" + id2("000007") + "|add_group|group: students-400|",
			"differs|000007|" + id2("000007") + "|remove_group||",
			"differs|000020|new-20|username|email: (hidden); username: (hidden)|email: (hidden); username: (hidden)",
			"differs|000021|new-21|link||",
			"differs|000021|new-21|username|email: (hidden); username: (hidden)|email: (hidden); username: (hidden)",
			"differs|000022|new-22|link||",
			"extra||new-99|create||placement: /Students/300/Grade 9; username: (hidden)",
			"extra|000006|" + id2("000006") + "|add_group||group: (hidden)",
			"extra|000008|" + id2("000008") + "|disable||enabled: false",
			"not_done|000002|" + id2("000002") + "|add_group|group: students-400|",
			"not_done|000002|" + id2("000002") + "|remove_group||group: students-300",
			"not_done|000005|" + id2("000005") + "|remove_group||group: students-300",
			"not_done|000005|" + id2("000005") + "|move|placement: /Students/Disabled|placement: /Students/300/Grade 9",
			"not_done|000023||create|username: (hidden)|",
			"not_done|000023||add_group|group: students-300|",
		}
		if !slices.Equal(got, want) {
			t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		// Every name, username and address in the district.
		private := []string{"Mei", "Ana", "Cruz", "Dahl", "Egan", "Frost", "Haddad", "Omar", "Stone", "Vera", "visitor", "s0000", "@"}
		for _, text := range private {
			if all := readFile(t, out) + s.stdout + s.stderr; strings.Contains(strings.ToLower(all), strings.ToLower(text)) {
				t.Errorf("%q is in the output without --show-names:\n%s", text, all)
			}
		}

		named := filepath.Join(s.folder, "named.csv")
		s.rehearse(10, "--plan", id, "--out", named, "--show-names")
		for _, text := range []string{"username: s000020", "username: anacruz", "Ana Cruz", "Mei Li fan club", "/Students/400/Mei Li"} {
			if !strings.Contains(readFile(t, named), text) {
				t.Errorf("no %q with --show-names", text)
			}
		}
		if !strings.Contains(s.stderr, "Privacy reminder") {
			t.Error("no privacy reminder")
		}
		s.rehearse(2, "--plan", id, "--out", out) // the file is there already

		// But it can't be applied.
		s.roll(1, []string{"approve", id, "--reason", "x"}, "the plan has expired")
		s.roll(1, []string{"apply", id}, "the plan has expired")
	})
}

// If staff did just what the plan has, there is nothing to report.
func TestRehearsalWithoutDifferences(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, id := rehearsed(t)
		before := readFile(t, s.directory)
		s.target(0, "enable", "google")
		s.roll(0, []string{"approve", id, "--reason", "x"})
		database := readFile(t, s.db)
		s.roll(0, []string{"apply", id})
		s.rehearse(2, "--plan", id)
		if !strings.Contains(s.stderr, "has started to apply plan "+id) {
			t.Errorf("got %s", s.stderr)
		}

		// The same directory, but the database doesn't know who did it.
		write(t, s.db, database)
		for _, suffix := range []string{"-wal", "-shm"} {
			write(t, s.db+suffix, "")
		}
		s.rehearse(0, "--plan", id)
		s.wantOutput("Enrollwright differs from what staff did:      0\n", "Not done by staff:                             0\n")
		if !strings.Contains(s.stderr, "google (file) is turned on") {
			t.Errorf("no warning that the target is on: %s", s.stderr)
		}
		write(t, s.directory, before)
		s.rehearse(10, "--plan", id)
	})
}

func TestRehearsalOfAnotherPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		sleepUntil(2027, time.March, 1)
		s.export()
		s.plan(10, "create", "--create-db")
		s.rehearse(10, "--plan", "1")
		s.wantOutput("Work that is not in the plan can't be found in google (file)")

		for _, args := range [][]string{{}, {"--plan", "0"}, {"--plan", "7"}, {"--plan", "1", "more"}, {"--plan", "1", "--out", ""}, {"--plan", "1", "--out", filepath.Join(s.folder, "none", "x.csv")}} {
			s.rehearse(2, args...)
		}
		text := readFile(t, s.settings)
		write(t, s.settings, strings.Replace(text, "targets: [google]", "targets: [entra]", 1))
		write(t, s.settings, strings.Replace(readFile(t, s.settings), "  google: ", "  entra: ", 1))
		s.rehearse(2, "--plan", "1")
		if !strings.Contains(s.stderr, "don't name that directory") {
			t.Errorf("another directory: %s", s.stderr)
		}
	})
}

// docs/pilot-rehearsal.md says how to practice before the summer.
func TestRehearsalInSpring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.change("groups:\n", "rollover: {opens: '01-02'}\ngroups:\n")
		s.setLifecycle("")
		s.start()
		s.target(0, "disable", "google")
		s.moveUp()
		s.export()
		s.roll(11, []string{"preview", "--school-year", "2028"})
		s.editRow(pupil, oldPlace, newPlace)
		s.rehearse(10, "--plan", s.lastPlan())
		s.wantOutput("Same, as the plan has it:                      3\n")
	})
}
