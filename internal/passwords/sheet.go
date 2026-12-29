// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"bytes"
	"cmp"
	"context"
	_ "embed" // for the page
	"errors"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ErrUnknownSchool means that no student is in the school.
var ErrUnknownSchool = errors.New("no student has this school code")

//go:embed sheet.html
var sheetText string

var sheetPage = template.Must(template.New("sheet").Parse(sheetText))

// homeroomField is the extra field that sorts the slips, if the district maps it.
const homeroomField = "homeroom"

// Sheet has the first passwords of one school, to print and cut into slips.
type Sheet struct {
	School string
	Groups []Group
	// Expires is when the first of the passwords is erased.
	Expires time.Time

	// These students are left out. They are given by student number.
	Unclear    []string // it isn't known if an account has the password
	Unreadable []string // the data key was lost
}

// Group is the slips of one homeroom, or of one grade without homerooms.
type Group struct {
	Title string
	Slips []Slip
}

// Slip is for one student.
type Slip struct {
	Name, Grade string
	Password    core.Secret
	Accounts    []SlipAccount

	student core.Student
}

// SlipAccount is a username and where it has the password.
type SlipAccount struct {
	Username, Email string
	Works           []string
}

// Count returns the number of students on the sheet.
func (s *Sheet) Count() int {
	n := 0
	for _, g := range s.Groups {
		n += len(g.Slips)
	}
	return n
}

// ReadSheet collects the passwords that were given to the accounts of a school's
// active students, and have not expired.
func ReadSheet(ctx context.Context, db *store.View, keys *secrets.Store, school string, now time.Time) (*Sheet, error) {
	saved, err := db.Students(ctx)
	if err != nil {
		return nil, err
	}
	students, known := map[string]core.Student{}, false
	for _, s := range saved {
		if s.School != school {
			continue
		}
		known = true
		if s.Status == core.StatusActive {
			students[s.StudentNumber] = s.Student
		}
	}
	if !known {
		return nil, ErrUnknownSchool
	}
	handOuts, err := db.HandOuts(ctx, now)
	if err != nil {
		return nil, err
	}

	sheet := &Sheet{School: school}
	var slips []Slip
	for _, h := range handOuts {
		student, found := students[h.StudentNumber]
		if !found {
			continue
		}
		if len(h.Uses) == 0 {
			sheet.Unclear = append(sheet.Unclear, h.StudentNumber)
			continue
		}
		password, err := keys.Decrypt(h.Ciphertext, h.StudentNumber)
		if Unreadable(err) {
			sheet.Unreadable = append(sheet.Unreadable, h.StudentNumber)
			continue
		}
		if err != nil {
			return nil, err
		}
		if sheet.Expires.IsZero() || h.ExpiresAt.Before(sheet.Expires) {
			sheet.Expires = h.ExpiresAt
		}
		slips = append(slips, Slip{
			Name: fullName(student), Grade: student.Grade.String(), Password: password, Accounts: slipAccounts(h.Uses), student: student,
		})
	}
	sheet.Groups = grouped(slips)
	return sheet, nil
}

// HTML returns the sheet as one file that needs nothing else. It shows the
// passwords.
func (s *Sheet) HTML() ([]byte, error) {
	var b bytes.Buffer
	if err := sheetPage.Execute(&b, s); err != nil {
		return nil, errors.New("the sheet could not be written") // the cause could repeat a value
	}
	return b.Bytes(), nil
}

func grouped(slips []Slip) []Group {
	homeroom := func(s Slip) string { return strings.TrimSpace(s.student.Extra[homeroomField]) }
	slices.SortFunc(slips, func(a, b Slip) int {
		return cmp.Or(
			strings.Compare(homeroom(a), homeroom(b)),
			a.student.Grade.Compare(b.student.Grade),
			strings.Compare(core.FoldCase(a.student.Last), core.FoldCase(b.student.Last)),
			strings.Compare(core.FoldCase(a.student.First), core.FoldCase(b.student.First)),
			strings.Compare(a.student.StudentNumber, b.student.StudentNumber),
		)
	})
	var groups []Group
	for _, s := range slips {
		title := "Grade " + s.Grade
		if room := homeroom(s); room != "" {
			title = "Homeroom " + room
		}
		if len(groups) == 0 || groups[len(groups)-1].Title != title {
			groups = append(groups, Group{Title: title})
		}
		last := &groups[len(groups)-1]
		last.Slips = append(last.Slips, s)
	}
	return groups
}

// fullName has the name that the student goes by, and the one on the class list
// if it is another.
func fullName(s core.Student) string {
	first, preferred := strings.TrimSpace(s.First), strings.TrimSpace(s.Preferred)
	if preferred != "" && preferred != first {
		first = preferred + " (" + first + ")"
	}
	return first + " " + strings.TrimSpace(s.Last)
}

// slipAccounts puts targets with the same username and email address together.
func slipAccounts(uses []store.PasswordUse) []SlipAccount {
	var accounts []SlipAccount
	for _, u := range uses {
		i := slices.IndexFunc(accounts, func(a SlipAccount) bool { return a.Username == u.Username && a.Email == u.Email })
		if i < 0 {
			i = len(accounts)
			accounts = append(accounts, SlipAccount{Username: u.Username, Email: u.Email})
		}
		accounts[i].Works = append(accounts[i].Works, targetLabel(u.Connector))
	}
	return accounts
}

// targetLabel turns the name of a connector, such as "google (file)", into words
// that a student knows.
func targetLabel(connector string) string {
	end := strings.IndexFunc(connector, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') })
	if end < 0 {
		end = len(connector)
	}
	switch connector[:end] {
	case "active_directory":
		return "school computers"
	case "entra":
		return "Microsoft"
	case "google":
		return "Google"
	}
	return connector
}
