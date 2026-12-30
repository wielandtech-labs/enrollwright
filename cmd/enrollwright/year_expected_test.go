// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
)

// expectedAccounts works out what each account should look like from the students
// that the SIS really has. It uses none of Enrollwright's own rules, so that a
// mistake in those is noticed.
type expectedAccounts struct {
	yearDistrict
	sisMoved   bool // clearly, as "rollover status" says
	rolledOver bool
	want       map[string]*wantedAccount // by student number
	gradYears  map[string]int            // what a student's class was at first
	usernames  map[string]string         // the first one seen, by student number
	wasOn      [2]map[string]bool
}

type wantedAccount struct {
	on          bool
	ous         []string
	group       string
	first, last string
}

func newExpectedAccounts(d yearDistrict) *expectedAccounts {
	return &expectedAccounts{
		yearDistrict: d, want: map[string]*wantedAccount{}, gradYears: map[string]int{}, usernames: map[string]string{},
		wasOn: [2]map[string]bool{{}, {}},
	}
}

var (
	holdFrom      = time.Date(2027, time.June, 1, 0, 0, 0, 0, time.UTC)
	graduatesDate = time.Date(2027, time.August, 3, 0, 0, 0, 0, time.UTC) // 60 days after June 4
)

// waits reports whether changes of grade and school wait for the rollover.
func (e *expectedAccounts) waits(today time.Time) bool {
	return !e.rolledOver && !today.Before(holdFrom)
}

// check returns what is wrong with the accounts, or nothing. If the run was not
// upToDate, it checks only what must hold on any day.
func (e *expectedAccounts) check(today time.Time, students []core.Student, accounts [2][]core.Account, upToDate bool) string {
	if upToDate {
		e.update(today, students)
	}
	for i, target := range e.targets {
		byNumber, problem := e.checkNames(target, accounts[i])
		if problem != "" {
			return problem
		}
		var off, wrong []string
		for _, s := range students {
			account, exists := byNumber[s.StudentNumber]
			if s.Status == core.StatusActive && e.wasOn[i][s.StudentNumber] && !account.Enabled {
				off = append(off, s.StudentNumber)
			}
			e.wasOn[i][s.StudentNumber] = account.Enabled
			if upToDate {
				if problem := e.compare(target, e.want[s.StudentNumber], account, exists); problem != "" {
					wrong = append(wrong, s.StudentNumber+" "+problem)
				}
			}
		}
		if len(off) > 0 {
			return fmt.Sprintf("active students were turned off in %s: %s", target, someOf(off, ", "))
		}
		if len(wrong) > 0 {
			return fmt.Sprintf("%d wrong accounts in %s:\n%s", len(wrong), target, someOf(wrong, "\n"))
		}
	}
	return ""
}

// checkNames looks for shared usernames, second accounts and renamed ones.
func (e *expectedAccounts) checkNames(target config.Target, accounts []core.Account) (map[string]core.Account, string) {
	byNumber, byName := map[string]core.Account{}, map[string]string{}
	for _, a := range accounts {
		name := strings.ToLower(a.Username)
		if other, taken := byName[name]; taken {
			return nil, fmt.Sprintf("students %q and %q share a username in %s", other, a.StudentNumber, target)
		}
		byName[name] = a.StudentNumber
		if a.StudentNumber == "" {
			if a.Username != staffUsername || !a.Enabled || a.Version != "0" {
				return nil, fmt.Sprintf("the account of staff in %s was changed", target)
			}
			continue
		}
		if _, second := byNumber[a.StudentNumber]; second {
			return nil, fmt.Sprintf("student %s has two accounts in %s", a.StudentNumber, target)
		}
		byNumber[a.StudentNumber] = a
		if first, seen := e.usernames[a.StudentNumber]; seen && first != a.Username {
			return nil, fmt.Sprintf("student %s has another username in %s than before or elsewhere", a.StudentNumber, target)
		}
		e.usernames[a.StudentNumber] = a.Username
	}
	return byNumber, ""
}

// update follows the students to today.
func (e *expectedAccounts) update(today time.Time, students []core.Student) {
	for _, s := range students {
		if _, seen := e.gradYears[s.StudentNumber]; !seen && s.Status == core.StatusActive {
			if e.format == devdata.FormatPowerSchool && e.waits(today) && !e.sisMoved {
				continue // nobody knows the class yet, so there must be no account
			}
			e.gradYears[s.StudentNumber] = s.GradYear
		}
		want := e.want[s.StudentNumber]
		graduated := s.ExitReason == "graduated"
		switch {
		case s.Status == core.StatusActive && (want == nil || !want.on || !e.waits(today)):
			e.want[s.StudentNumber] = e.current(s)
		case s.Status == core.StatusInactive && want != nil && (!graduated || !today.Before(graduatesDate)):
			want.on = false
		}
	}
}

// current is the account of an active student whose grade doesn't wait.
func (e *expectedAccounts) current(s core.Student) *wantedAccount {
	want := &wantedAccount{on: true, group: "students-" + s.School, first: s.First, last: s.Last}
	year := s.GradYear
	if e.format == devdata.FormatPowerSchool {
		year = e.gradYears[s.StudentNumber] // a retained student stays with the class
	} else if s.Preferred != "" {
		want.first = s.Preferred
	}
	if e.cohort {
		want.ous = []string{"Students", fmt.Sprintf("Class of %d", year)}
	} else {
		want.ous = []string{"Students", s.School, "Grade " + s.Grade.String()}
	}
	return want
}

func (e *expectedAccounts) compare(target config.Target, want *wantedAccount, got core.Account, exists bool) string {
	if want == nil {
		if got.Enabled {
			return "has an account that is on, but should have none"
		}
		return ""
	}
	if !exists {
		return "has no account"
	}
	ou, groups := spellOU(target, want.ous...), []string{want.group}
	if !want.on {
		ou, groups = spellOU(target, "Students", "Disabled"), []string{}
	}
	switch {
	case got.Enabled != want.on:
		return fmt.Sprintf("is on: %t, want %t", got.Enabled, want.on)
	case got.Placement != ou:
		return fmt.Sprintf("is in %q, want %q", got.Placement, ou)
	case !slices.Equal(got.Groups, groups) && len(got.Groups)+len(groups) > 0:
		return fmt.Sprintf("is in the groups %q, want %q", got.Groups, groups)
	case got.Email != got.Username+"@students.example.org":
		return "has an email address that is not the username's"
	case got.Fields[core.FieldFirstName] != want.first || got.Fields[core.FieldLastName] != want.last:
		return "has another name"
	}
	return ""
}

// spellOU writes a path as the target does.
func spellOU(target config.Target, names ...string) string {
	if target != config.TargetAD {
		return "/" + strings.Join(names, "/")
	}
	names = slices.Clone(names)
	slices.Reverse(names)
	return "OU=" + strings.Join(names, ",OU=")
}

// someOf joins the first few.
func someOf(list []string, separator string) string {
	const most = 10
	if len(list) > most {
		return strings.Join(list[:most], separator) + fmt.Sprintf("%sand %d more", separator, len(list)-most)
	}
	return strings.Join(list, separator)
}
