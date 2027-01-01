// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func TestOpenSheet(t *testing.T) {
	f := newFixture(t, "")
	f.plans(1)
	var students []core.Student
	for number, school := range map[string]string{"1": "300", "2": "300", "3": "200", "4": "300", "5": "100"} {
		students = append(students, core.Student{StudentNumber: number, First: "A", Last: "B", Grade: grade(t, "9"), School: school, Status: core.StatusActive})
	}
	_, err := f.db.SaveImport(t.Context(), store.Import{Source: "a", FileHash: "x", ImportedAt: f.now}, students)
	f.must(err)
	for _, s := range students {
		if s.StudentNumber == "5" {
			continue
		}
		_, id, err := f.ask(Request{PlanID: 1, Student: s, Username: "u" + s.StudentNumber})
		f.must(err)
		if s.StudentNumber != "3" {
			f.exec("INSERT INTO password_uses VALUES (?, 'google (file)', ?, '')", id, "u"+s.StudentNumber)
		}
	}
	list := func() string {
		t.Helper()
		schools, err := Schools(t.Context(), &f.db.View, f.now)
		f.must(err)
		var text []string
		for _, s := range schools {
			text = append(text, fmt.Sprint(s.School, ":", s.Students, s.Unclear, s.Expires.Equal(f.now.Add(Lifetime))))
		}
		return strings.Join(text, " ")
	}
	if got := list(); got != "300:3 [] true" {
		t.Errorf("schools %s", got)
	}

	now := func() time.Time { return f.now }
	open := func(school, dashboard string) (*OpenedSheet, error) {
		t.Helper()
		return OpenSheet(t.Context(), f.db, f.keys(), Opening{Person: "desk", School: school, Dashboard: dashboard}, now)
	}
	sheet, err := open("300", "Google 1")
	f.must(err)
	want := audit.Event{Kind: KindPrint, Person: "desk", Result: audit.ResultOK, Reason: "First passwords of school 300, 3 in all. Opened on the dashboard, Google 1"}
	if got := sheet.Result(true); got != want || sheet.Result(false).Result != audit.ResultFailed {
		t.Errorf("event %+v", got)
	}
	if !strings.Contains(string(sheet.Page), "<style>"+SheetStyle+"</style>") || !strings.Contains(string(sheet.Page), "close this tab") {
		t.Errorf("the page:\n%s", sheet.Page)
	}
	sheet, err = open("300", "")
	f.must(err)
	if !strings.Contains(string(sheet.Page), "delete the file") {
		t.Errorf("the file:\n%s", sheet.Page)
	}
	for school, want := range map[string]error{"200": ErrNothing, "100": ErrNothing, "9": ErrUnknownSchool} {
		if _, err := open(school, ""); !errors.Is(err, want) {
			t.Errorf("school %s: %v", school, err)
		}
	}
	opened, err := OpenedSince(t.Context(), &f.db.View, f.now.Add(-time.Hour))
	f.must(err)
	if len(opened) != 2 || opened[1].What != want.Reason || opened[0].Person != "desk" || !opened[0].At.Equal(f.now) {
		t.Errorf("opened %+v", opened)
	}

	f.loseKey()
	if sheet, err := open("300", ""); !errors.Is(err, ErrNothing) || sheet.Page != nil || len(sheet.Unreadable) != 3 || !strings.Contains(sheet.LeftOut()[0].Why, "data key") {
		t.Errorf("without the data key: %+v, %v", sheet, err)
	}
	f.now = f.now.Add(Lifetime)
	if got := list(); got != "" {
		t.Errorf("schools after the passwords expired: %s", got)
	}
}
