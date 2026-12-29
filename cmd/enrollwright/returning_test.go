// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

func (s *school) account(wantCode int, args ...string) {
	s.t.Helper()
	s.command(func(ctx context.Context, args []string, stdout, stderr *bytes.Buffer) int {
		return accountCommand(ctx, args, stdout, stderr)
	}, wantCode, args...)
}

// wantReview makes a preview and checks the kinds of review item for one student.
func (s *school) wantReview(number string, want ...rules.ReviewKind) {
	s.t.Helper()
	var got []rules.ReviewKind
	for _, item := range s.latest().Checked.Review() {
		if item.StudentNumber == number {
			got = append(got, item.Kind)
		}
	}
	if !slices.Equal(got, want) {
		s.t.Errorf("%s: review items %q, want %q", time.Now().Format(time.DateOnly), got, want)
	}
}

// editRow changes the student's row in the directory, as staff could. Without a new
// text, the row is deleted.
func (s *school) editRow(number, old, new string) {
	s.t.Helper()
	row := s.row(number)
	changed := strings.Replace(row, old, new, 1)
	if changed == row {
		s.t.Fatalf("%q is not in %s", old, row)
	}
	write(s.t, s.directory, strings.Replace(readFile(s.t, s.directory), row, changed, 1))
}

func (s *school) deleteRow(number string) string {
	s.t.Helper()
	row := s.row(number)
	write(s.t, s.directory, strings.Replace(readFile(s.t, s.directory), row, "", 1))
	return row
}

// newPassword prints the sheet of a school and returns the student's password.
func (s *school) newPassword(school, username string) string {
	s.t.Helper()
	out := filepath.Join(s.folder, time.Now().Format("20060102")+school+".html")
	s.passwords(0, "--school", school, "--out", out)
	for _, m := range slip.FindAllStringSubmatch(readFile(s.t, out), -1) {
		if m[1] == username {
			return m[3]
		}
	}
	s.t.Fatalf("no password for %s", username)
	return ""
}

// The student has another name, grade and school after two years, but gets the same
// account and username, with a new password.
func TestReturnAfterTwoYears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.change("s{{ .StudentNumber }}", "{{ .Last | slug }}{{ .StudentNumber | last 2 }}")
		s.setLifecycle("")
		s.start()
		before := strings.Split(s.row(pupil), ",")
		if before[2] != "li01" {
			t.Fatalf("the username is %s", before[2])
		}
		first := s.newPassword("300", "li01")
		sleepUntil(2027, time.April, 1)
		s.rows[pupil] = "2,Mei,,Li,9,300,2027-04-01,T1"
		s.export()
		s.run(pupil, leaves...)
		if row := s.row(pupil); !strings.Contains(row, ",false,/Students/Disabled,,") {
			t.Errorf("after leaving: %s", row)
		}

		sleepUntil(2029, time.April, 2)
		s.rows[pupil] = "0,Mei,,Marsh,11,400,,"
		s.export()
		s.run(pupil, append([]core.ChangeKind{core.ChangeUpdate}, returns...)...)
		after := s.row(pupil)
		if cells := strings.Split(after, ","); cells[0] != before[0] || cells[2] != before[2] || cells[3] != before[3] {
			t.Errorf("before %q, after %q", before, after)
		}
		if !strings.Contains(after, ",true,/Students/400/Grade 11,students-400,") || !strings.Contains(after, "Marsh") {
			t.Errorf("after returning: %s", after)
		}
		if strings.Count(readFile(t, s.directory), ","+pupil+",") != 1 {
			t.Error("the student has two accounts")
		}
		if signsIn(t, s.directory, "li01", first) || !signsIn(t, s.directory, "li01", s.newPassword("400", "li01")) {
			t.Error("the old password still works, or the new one doesn't")
		}
		s.run(pupil)
	})
}

// Seniors who leave at the end of the year keep their account for 60 days, however
// the export shows it. In October they are students like any other.
func TestSeniorsWhoLeave(t *testing.T) {
	const senior = "0,Mei,,Li,12,300,,"
	for name, tt := range map[string]struct {
		month    time.Month
		row      string // none if the student goes missing
		imports  int    // until the student counts as having left
		graduate bool
	}{
		"transfer in October":          {time.October, "2,Mei,,Li,12,300,2027-10-05,T1", 1, false},
		"October, no reason":           {time.October, "2,Mei,,Li,12,300,,", 1, false},
		"June, with an exit date":      {time.June, "2,Mei,,Li,12,300,2027-06-05,", 1, true},
		"June, without one":            {time.June, "2,Mei,,Li,12,300,,", 1, true},
		"June, missing":                {time.June, "", 3, true},
		"October, missing":             {time.October, "", 3, false},
		"transfer in June":             {time.June, "2,Mei,,Li,12,300,2027-06-05,T1", 1, false},
		"PowerSchool's status in June": {time.June, "3,Mei,,Li,12,300,2027-06-05,", 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSchool(t, "")
				s.rows[pupil] = senior
				s.start()
				if tt.row == "" {
					delete(s.rows, pupil)
				} else {
					s.rows[pupil] = tt.row
				}
				for i := range tt.imports {
					sleepUntil(2027, tt.month, 5+i)
					s.export()
					if i < tt.imports-1 || tt.graduate {
						s.run(pupil)
					}
				}
				if tt.graduate {
					before := s.row(pupil)
					sleepUntil(2027, time.August, 3) // day 59 after June 5
					s.run(pupil)
					if after := s.row(pupil); after != before || !strings.Contains(after, ",true,") {
						t.Errorf("on day 59: %s", after)
					}
					sleepUntil(2027, time.August, 4)
				}
				s.run(pupil, leaves...)
				if s.enabled(pupil) {
					t.Error("the account is still on")
				}
			})
		})
	}
}

func TestDeletedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.export()
		s.run(pupil)
		s.wantReview(pupil)

		row := s.deleteRow(pupil)
		for day := 9; day <= 11; day++ {
			sleepUntil(2027, time.March, day)
			s.export()
			s.run(pupil)
			s.wantReview(pupil, rules.ReviewAccountDeleted)
		}

		// Restoring it is enough.
		write(t, s.directory, readFile(t, s.directory)+row)
		s.run(pupil)
		s.wantReview(pupil)

		// Not linked any more is the same as gone.
		s.editRow(pupil, ","+pupil+",", ",,")
		s.run(pupil)
		s.wantReview(pupil, rules.ReviewAccountDeleted, "username_in_use")
		write(t, s.directory, strings.Replace(readFile(t, s.directory), strings.Replace(row, ","+pupil+",", ",,", 1), "", 1))

		for _, args := range [][]string{
			{}, {"remove", pupil}, {"allow-new"}, {"allow-new", pupil, "--reason", "x"}, {"allow-new", pupil, "--target", "google"},
			{"allow-new", pupil, "--target", "entra", "--reason", "x"}, {"allow-new", pupil, "2", "--target", "google", "--reason", "x"},
		} {
			s.account(2, args...)
		}
		s.account(1, "allow-new", "1", "--target", "google", "--reason", "x") // the zeros are missing
		s.run(pupil)

		s.account(0, "allow-new", pupil, "--target", "google", "--reason", "deleted by mistake")
		s.wantOutput(pupil, "the next plan creates it")
		s.wantReview(pupil)
		s.run(pupil, core.ChangeCreate, core.ChangeAddGroup)
		if cells := strings.Split(s.row(pupil), ","); cells[2] != "s"+pupil {
			t.Errorf("the username is %s", cells[2])
		}
		// The new account is remembered too, even before the next plan is made.
		s.deleteRow(pupil)
		s.wantReview(pupil, rules.ReviewAccountDeleted)

		var out bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", s.db, "--student-number", pupil}, &out, &out); code != 0 {
			t.Errorf("audit search: %d", code)
		}
		s.stdout = out.String()
		s.wantOutput("allow_new_account", "deleted by mistake")
	})
}

// A former student's account was deleted while they were away.
func TestReturnToADeletedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.rows[pupil] = "2,Mei,,Li,9,300,2027-03-01,T1"
		s.export()
		s.run(pupil, leaves...)
		s.deleteRow(pupil)
		s.run(pupil)
		s.wantReview(pupil) // there is nothing to decide while they are away
		sleepUntil(2028, time.March, 1)
		s.rows[pupil] = active
		s.export()
		s.run(pupil)
		s.wantReview(pupil, rules.ReviewAccountDeleted)
	})
}

// Enrollwright turns on only what it turned off itself. If staff turn the account
// on and later suspend it, it is theirs.
func TestAccountsThatStaffTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		gone, other := "2,Mei,,Li,9,300,2027-03-01,T1", "000002"
		s.editRow(pupil, ",true,", ",false,")
		s.rows[pupil], s.rows[other] = gone, gone
		s.export()
		s.run(pupil) // not moved either
		if s.enabled(other) {
			t.Fatal("the other account is still on")
		}

		sleepUntil(2027, time.March, 9)
		s.rows[pupil], s.rows[other] = active, active
		s.editRow(other, ",false,", ",true,") // staff were faster
		s.export()
		p := s.run(pupil)
		if len(p.Seen) != 11 { // with the one that export adds
			t.Errorf("%d accounts seen", len(p.Seen))
		}
		s.wantReview(pupil, "account_disabled")
		s.wantReview(other)
		s.editRow(other, ",true,", ",false,")
		sleepUntil(2027, time.March, 10)
		s.export()
		s.run(other)
		s.wantReview(other, "account_disabled")
	})
}

// Grade changes wait in summer, but not for an account that is turned on or off.
func TestReturnsAndGraduatesDuringTheRollover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const senior, back = "000002", "000003"
		s := newSchool(t, "")
		s.rows[senior] = "0,Mei,,Li,12,300,,"
		s.start()
		s.rows[back] = "2,Mei,,Li,9,300,2027-03-01,T1"
		s.export()
		s.run(back, leaves...)

		sleepUntil(2027, time.July, 6)
		s.moveUp()
		s.rows[senior] = "3,Mei,,Li,12,999999,2027-06-04,"
		s.rows[back] = "0,Mei,,Li,10,400,,"
		s.export()
		s.run(back, returns...)
		if row := s.row(back); !strings.Contains(row, ",true,/Students/400/Grade 10,students-400,") {
			t.Errorf("the student who is back: %s", row)
		}
		sleepUntil(2027, time.August, 3)
		s.export()
		s.run(senior, leaves...)
		if row := s.row(pupil); !strings.Contains(row, "/Students/300/Grade 9,students-300,") {
			t.Errorf("the others did not wait: %s", row)
		}
	})
}

// A student who was in grade 11 in spring and leaves in August is no graduate,
// although the SIS has moved them up already.
func TestJuniorWhoLeavesAfterTheRollover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.rows[pupil] = "0,Mei,,Li,11,300,,"
		s.start()
		sleepUntil(2027, time.July, 6)
		s.moveUp()
		s.rows[pupil] = "0,Mei,,Li,12,300,,"
		s.export()
		s.run(pupil)
		sleepUntil(2027, time.August, 10)
		s.rows[pupil] = "2,Mei,,Li,12,300,2027-08-09,"
		s.export()
		s.run(pupil, leaves...)
	})
}
