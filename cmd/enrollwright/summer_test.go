// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const newPupil = "000099"

// newSummer is a school whose usernames need a graduation year that the SIS doesn't
// give. On June 8, one student has left and another has enrolled.
func newSummer(t *testing.T) *school {
	t.Helper()
	s := newSchool(t, "")
	s.schoolYear = ""
	s.change("s{{ .StudentNumber }}", "{{ .GradYear }}{{ .StudentNumber }}")
	s.setLifecycle("")
	s.start()
	sleepUntil(2027, time.June, 8)
	s.rows[pupil] = "2,Mei,,Li,9,300,2027-06-07,T1"
	s.rows[newPupil] = "0,Theo,,Marsh,9,300,,"
	s.export()
	return s
}

// wantWaiting checks that the new student has nothing that would be permanent.
func (s *school) wantWaiting() {
	s.t.Helper()
	if strings.Contains(readFile(s.t, s.directory), newPupil) {
		s.t.Error("the new student has an account")
	}
	if name, year := s.saved(newPupil); name != "" || year != 0 {
		s.t.Errorf("the username %q and the year %d are saved for the new student", name, year)
	}
}

// saved returns the username and the graduation year in the database.
func (s *school) saved(number string) (username string, year int) {
	s.t.Helper()
	view, err := store.OpenReadOnly(s.t.Context(), s.db)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	years, err := view.GradYears(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	names, err := view.ReservedUsernames(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	for _, n := range names {
		if n.StudentNumber == number {
			username = n.Username
		}
	}
	return username, years[number].Year
}

func (s *school) wantSaved(username string, year int) {
	s.t.Helper()
	if gotName, gotYear := s.saved(newPupil); gotName != username || gotYear != year {
		s.t.Errorf("saved: %q and %d, want %q and %d", gotName, gotYear, username, year)
	}
}

// One student who enrolls in June must not keep the accounts of those who leave on.
func TestSummerRunGoesOn(t *testing.T) {
	june := func(t *testing.T) *school {
		s := newSummer(t)
		p := s.run(pupil, leaves...)
		if s.enabled(pupil) {
			t.Error("the account of the student who left is on")
		}
		if review := p.Checked.Review(); len(review) != 1 || review[0].StudentNumber != newPupil || review[0].Kind != "grad_year_unknown" {
			t.Errorf("review items: %+v", review)
		}
		s.wantWaiting()
		s.run(newPupil) // nothing to change, and still nothing saved
		if !strings.Contains(s.stderr, "Warning: 1 student waits") || strings.Contains(s.stderr, newPupil) {
			t.Errorf("stderr: %s", s.stderr)
		}
		s.wantWaiting()
		return s
	}
	for name, then := range map[string]func(t *testing.T, s *school){
		"until the SIS has moved": func(t *testing.T, s *school) {
			s.moveUp()
			sleepUntil(2027, time.July, 6)
			s.export()
			s.run(newPupil)
			s.wantWaiting()
			sleepUntil(2027, time.July, 7)
			s.export()
			s.run(newPupil, core.ChangeCreate, core.ChangeAddGroup)
			s.wantSaved("2030"+newPupil, 2030)
		},
		"until a person gives the school year": func(t *testing.T, s *school) {
			s.plan(10, "create", "--school-year", "2027")
			s.applyPlan(0, s.lastPlan())
			if !s.enabled(newPupil) {
				t.Error("the new account is off")
			}
			s.wantSaved("2030"+newPupil, 2030)
		},
		"until a person gives the graduation year": func(t *testing.T, s *school) {
			s.account(0, "grad-year", newPupil, "--set", "2031", "--reason", "asked the school")
			s.run(newPupil, core.ChangeCreate, core.ChangeAddGroup)
			s.wantSaved("2031"+newPupil, 2031)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { then(t, june(t)) })
		})
	}
}

// Nobody can give the service a school year.
func TestServiceInSummer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSummer(t)
		d := &scheduled{district: s.district, log: &syncBuffer{}}
		at := time.Now().Add(30 * time.Minute).In(time.FixedZone("EDT", -4*60*60))
		d.schedule("{times: ['" + at.Format("15:04") + "'], auto_apply: true}")
		d.serve()
		d.wait(time.Hour)
		d.wantRuns(at.Format("2006-01-02 15:04") + " applied")
		if s.enabled(pupil) {
			t.Error("the account of the student who left is on")
		}
		s.wantWaiting()

		s.moveUp()
		sleepUntil(2027, time.July, 6)
		s.export()
		d.wait(24 * time.Hour)
		s.wantWaiting()
		s.export()
		d.wait(24 * time.Hour)
		d.stop()
		if !s.enabled(newPupil) {
			t.Error("the new account is off")
		}
		s.wantSaved("2030"+newPupil, 2030)
		if text := d.log.String(); !strings.Contains(text, "Warning: 1 student waits") || strings.Contains(text, newPupil) || strings.Contains(text, "Marsh") {
			t.Errorf("log:\n%s", text)
		}
	})
}
