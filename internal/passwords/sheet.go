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

// Git can write the file with Windows line ends. A browser reads them as plain ones
// before it compares SheetStyle's checksum.
var sheetPage = template.Must(template.New("sheet").Parse(strings.ReplaceAll(sheetText, "\r\n", "\n")))

// SheetStyle is the text of the page's style element, for a content policy that
// allows only this one.
var SheetStyle = func() string {
	page, err := new(Sheet).HTML()
	_, style, found := strings.Cut(string(page), "<style>")
	style, _, closed := strings.Cut(style, "</style>")
	if err != nil || !found || !closed {
		panic("the password sheet has no style")
	}
	return style
}()

// homeroomField is the extra field that sorts the slips, if the district maps it.
const homeroomField = "homeroom"

// Sheet has the first passwords of one school, to print and cut into slips.
type Sheet struct {
	School string
	Groups []Group
	// Expires is when the first of the passwords is erased.
	Expires time.Time

	// InBrowser means that a person sees the page on the dashboard, and not as a file.
	InBrowser bool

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

// LeftOut is why some students are not on the sheet.
type LeftOut struct {
	Numbers []string
	Why     string
}

// LeftOut returns the students who are left out, by reason.
func (s *Sheet) LeftOut() []LeftOut {
	var list []LeftOut
	for _, l := range []LeftOut{
		{s.Unclear, "the result of the change is not known. Go on with the plan to finish it"},
		{s.Unreadable, "the data key was lost or changed, so it can't be read. Reset the password"},
	} {
		if len(l.Numbers) > 0 {
			list = append(list, l)
		}
	}
	return list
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
	students, handOuts, err := given(ctx, db, now)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(students, func(s store.SavedStudent) bool { return s.School == school }) {
		return nil, ErrUnknownSchool
	}

	sheet := &Sheet{School: school}
	var slips []Slip
	for _, h := range handOuts {
		if h.student.School != school {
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
			Name: fullName(h.student), Grade: h.student.Grade.String(), Password: password, Accounts: slipAccounts(h.Uses), student: h.student,
		})
	}
	sheet.Groups = grouped(slips)
	return sheet, nil
}

// handOut is a password with the active student whom it is for.
type handOut struct {
	store.HandOut
	student core.Student
}

// given returns every student, and the passwords that active ones got and that have
// not expired.
func given(ctx context.Context, db *store.View, now time.Time) ([]store.SavedStudent, []handOut, error) {
	students, err := db.Students(ctx)
	if err != nil {
		return nil, nil, err
	}
	active := map[string]core.Student{}
	for _, s := range students {
		if s.Status == core.StatusActive {
			active[s.StudentNumber] = s.Student
		}
	}
	saved, err := db.HandOuts(ctx, now)
	if err != nil {
		return nil, nil, err
	}
	var list []handOut
	for _, h := range saved {
		if student, found := active[h.StudentNumber]; found {
			list = append(list, handOut{h, student})
		}
	}
	return students, list, nil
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
