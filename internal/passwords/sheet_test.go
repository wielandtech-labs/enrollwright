// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func TestReadSheet(t *testing.T) {
	f := newFixture(t, "")
	f.plans(1)
	var students []core.Student
	for _, s := range []struct{ number, first, preferred, last, grade, school, homeroom, status string }{
		{"1", "Alexandra", "Alex", "Smith", "10", "300", "", "active"},
		{"2", "Mei", "", "Li", "9", "300", "", "active"},
		{"3", "Sam", "", "<b>Adams", "9", "300", "", "active"},
		{"4", "Priya", "", "Rao", "9", "300", "B2", "active"},
		{"5", "Other", "", "School", "9", "200", "", "active"},
		{"6", "Has", "", "Left", "9", "300", "", "inactive"},
		{"7", "Not", "", "Given", "9", "300", "", "active"},
		{"8", "Lost", "", "Result", "9", "300", "", "active"},
	} {
		students = append(students, core.Student{
			StudentNumber: s.number, First: s.first, Preferred: s.preferred, Last: s.last, Grade: grade(t, s.grade), School: s.school,
			Status: core.Status(s.status), Extra: map[string]string{"homeroom": s.homeroom},
		})
	}
	_, err := f.db.SaveImport(t.Context(), store.Import{Source: "a", FileHash: "x", ImportedAt: f.now}, students)
	f.must(err)
	passwords := map[string]string{}
	for _, s := range students {
		text, id, err := f.ask(Request{PlanID: 1, Student: s, Username: "u" + s.StudentNumber})
		f.must(err)
		passwords[s.StudentNumber] = text
		if s.StudentNumber != "7" && s.StudentNumber != "8" {
			f.exec("INSERT INTO password_uses VALUES (?, 'google (file)', ?, ?)", id, "u"+s.StudentNumber, "u"+s.StudentNumber+"@example.org")
		}
		if s.StudentNumber == "1" {
			f.exec("INSERT INTO password_uses VALUES (?, 'active_directory', 'u1', 'u1@example.org')", id)
		}
	}
	f.lostResponse("8")

	read := func(school string) *Sheet {
		t.Helper()
		sheet, err := ReadSheet(t.Context(), &f.db.View, f.keys(), school, f.now)
		f.must(err)
		return sheet
	}
	sheet := read("300")
	var got []string
	for _, g := range sheet.Groups {
		for _, s := range g.Slips {
			got = append(got, g.Title+": "+s.Name)
		}
	}
	if want := []string{"Grade 9: Sam <b>Adams", "Grade 9: Mei Li", "Grade 10: Alex (Alexandra) Smith", "Homeroom B2: Priya Rao"}; !slices.Equal(got, want) {
		t.Errorf("slips %q, want %q", got, want)
	}
	if !slices.Equal(sheet.Unclear, []string{"8"}) || sheet.Unreadable != nil || !sheet.Expires.Equal(f.now.Add(Lifetime)) {
		t.Errorf("unclear %q, unreadable %q, erased %s", sheet.Unclear, sheet.Unreadable, sheet.Expires)
	}
	html, err := sheet.HTML()
	f.must(err)
	page := string(html)
	for number, password := range passwords {
		if shown := strings.Contains(page, ">"+password+"<"); shown != (number < "5") {
			t.Errorf("the password of student %s is shown: %v", number, shown)
		}
	}
	for _, text := range []string{"u1@example.org", "school computers, Google", "Sam &lt;b&gt;Adams"} {
		if !strings.Contains(page, text) {
			t.Errorf("the page doesn't have %q", text)
		}
	}
	for _, text := range []string{"<script", "http", "src="} { // it must work without a network, and tell nobody
		if strings.Contains(page, text) {
			t.Errorf("the page has %q in it", text)
		}
	}

	if _, err := ReadSheet(t.Context(), &f.db.View, f.keys(), "3", f.now); !errors.Is(err, ErrUnknownSchool) {
		t.Errorf("an unknown school: %v", err)
	}
	f.loseKey()
	if sheet := read("300"); sheet.Count() != 0 || !slices.Equal(sheet.Unreadable, []string{"1", "2", "3", "4"}) {
		t.Errorf("without the data key: %d slips, unreadable %q", sheet.Count(), sheet.Unreadable)
	}
	f.now = f.now.Add(Lifetime + time.Second)
	if sheet := read("300"); sheet.Count() != 0 || sheet.Unreadable != nil {
		t.Errorf("expired passwords: %+v", sheet)
	}
}
