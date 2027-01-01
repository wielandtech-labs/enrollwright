// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

// newSheets is the school of newDesk with new students in two schools. Of school 300,
// one student was reset, one has left and one has an unclear result.
func newSheets(t *testing.T) (s *school, work deskWork, output *bytes.Buffer) {
	t.Helper()
	s, _, work, output = newDesk(t)
	for _, number := range []string{"000060", "000061", "000062"} {
		s.rows[number] = active
	}
	s.rows["000070"] = strings.Replace(active, ",300,", ",400,", 1)
	s.export()
	s.plan(10, "create")
	s.applyPlan(0, "2")
	who := helpdesk.Person{Name: "desk@example.org", ID: "Google 1", Scope: helpdesk.Scope{All: true}}
	if _, err := work.Reset(t.Context(), who, "000060"); err != nil {
		t.Fatal(err)
	}
	s.rows["000061"] = leftLongAgo
	s.export()
	s.plan(10, "create")
	// As a run leaves it that died after it sent the change.
	s.edit("DELETE FROM password_uses WHERE password_id IN (SELECT id FROM one_time_secrets WHERE student_number = '000062')")
	s.edit("DELETE FROM plan_progress WHERE change_id IN (SELECT change_id FROM audit_events WHERE student_number = '000062' AND kind = 'create')")
	return s, work, output
}

// The dashboard and the command give the same slips, and nothing else has a password.
func TestSheetOnTheDashboard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, work, output := newSheets(t)
		out := filepath.Join(s.folder, "sheet.html")
		s.passwords(0, "--school", "300", "--out", out)
		if !strings.Contains(s.stderr, "Left out student 000062: the result of the change is not known") {
			t.Errorf("the command says %q", s.stderr)
		}
		want := slip.FindAllStringSubmatch(readFile(t, out), -1)
		for _, left := range []string{"000060", "000061", "000062"} {
			if slices.ContainsFunc(want, func(m []string) bool { return m[1] == "s"+left }) {
				t.Errorf("the command's sheet has %s", left)
			}
		}

		send := signedIn(t, work.files)
		status, list := send("GET", "/sheets", nil)
		if status != http.StatusOK || !strings.Contains(list, `value="300"`) || !strings.Contains(list, `value="400"`) || !strings.Contains(list, "<td>000062</td>") {
			t.Errorf("status %d:\n%s", status, list)
		}
		status, page := send("POST", "/sheets/open", url.Values{"school": {"300"}})
		got := slip.FindAllStringSubmatch(page, -1)
		if status != http.StatusOK || len(got) == 0 || len(got) != len(want) {
			t.Fatalf("status %d, %d slips, want %d:\n%s", status, len(got), len(want), page)
		}
		// The note above the slips differs, and nothing else.
		_, file, _ := strings.Cut(readFile(t, out), "<section>")
		if _, shown, _ := strings.Cut(page, "<section>"); shown != file {
			t.Errorf("the slips differ from the command's:\n%s\nwant\n%s", shown, file)
		}
		if !strings.Contains(page, "Left out: student 000062, because the result") {
			t.Error("the sheet does not say who was left out")
		}

		_, missing := send("POST", "/sheets/open", url.Values{"school": {"999"}})
		_, home := send("GET", "/", nil)
		if !strings.Contains(home, "Opened password sheets") || !strings.Contains(home, "Opened on the dashboard") {
			t.Errorf("the home page:\n%s", home)
		}
		events := s.auditLog()
		rows, err := csv.NewReader(strings.NewReader(events)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		var mine []string
		for _, row := range rows {
			if line := strings.Join(row, " "); strings.Contains(line, "print_passwords") && strings.Contains(line, "emergency link from ") {
				mine = append(mine, line)
			}
		}
		if len(mine) != 2 || !strings.Contains(mine[0], "started") || !strings.Contains(mine[1], "ok") || !strings.Contains(mine[1], "First passwords of school 300, ") {
			t.Errorf("events %q", mine)
		}
		for _, m := range got {
			if strings.Contains(events+output.String()+list+missing+home, m[3]) {
				t.Errorf("the password of %s is somewhere else", m[1])
			}
		}
	})
}

func TestNoSheetWithoutARecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, work, _ := newSheets(t)
		var output bytes.Buffer
		work.log = log.New(&output, "", 0)
		send := signedIn(t, work.files)
		s.edit("CREATE TRIGGER full BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'Mei Li'); END")
		status, text := send("POST", "/sheets/open", url.Values{"school": {"300"}})
		if status != http.StatusServiceUnavailable || slip.MatchString(text) || strings.Contains(text, `class="password"`) || !strings.Contains(text, "can't be opened now") {
			t.Errorf("status %d:\n%s", status, text)
		}
		who := helpdesk.Person{Name: "desk@example.org", ID: "Google 1", Scope: helpdesk.Scope{All: true}}
		if sheet, err := work.OpenSheet(t.Context(), who, "300"); sheet != nil || err != passwords.ErrNotRecorded { //nolint:errorlint // nothing may be joined to it
			t.Errorf("%v, %v", sheet, err)
		}
		out := filepath.Join(s.folder, "sheet.html")
		s.passwords(1, "--school", "300", "--out", out)
		if files, _ := filepath.Glob(out); len(files) > 0 || !strings.Contains(s.stderr, "audit log could not be written") {
			t.Errorf("the command wrote a file, or says %q", s.stderr)
		}
	})
}

func TestSheetWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, work, _ := newSheets(t)
		who := helpdesk.Person{Name: "desk@example.org", ID: "Google 1", Scope: helpdesk.Scope{Schools: []string{"400"}}}
		list, err := work.SheetSchools(t.Context(), who.Scope)
		if err != nil || len(list) != 1 || list[0].School != "400" || list[0].Students != 1 || list[0].Expires.Location().String() == "UTC" {
			t.Errorf("schools %+v, %v", list, err)
		}
		for school, want := range map[string]error{"300": helpdesk.ErrOtherSchool, "999": passwords.ErrUnknownSchool, "": passwords.ErrUnknownSchool} {
			if sheet, err := work.OpenSheet(t.Context(), who, school); sheet != nil || !errors.Is(err, want) {
				t.Errorf("school %q: %v, %v", school, sheet, err)
			}
		}

		// A run has the database.
		run, err := store.Open(t.Context(), s.db)
		if err != nil {
			t.Fatal(err)
		}
		if sheet, err := work.OpenSheet(t.Context(), who, "400"); sheet != nil || !errors.Is(err, web.ErrBusy) {
			t.Errorf("during a run: %v, %v", sheet, err)
		}
		if err := run.Close(); err != nil {
			t.Fatal(err)
		}
		if opened, err := work.SheetsOpened(t.Context(), time.Now().Add(-time.Hour)); err != nil || len(opened) != 0 {
			t.Errorf("opened %+v, %v", opened, err)
		}
		if sheet, err := work.OpenSheet(t.Context(), who, "400"); err != nil || sheet.Count() != 1 {
			t.Errorf("%v, %v", sheet, err)
		}
		if opened, err := work.SheetsOpened(t.Context(), time.Now().Add(-time.Hour)); err != nil || len(opened) != 1 || opened[0].Person != who.Name {
			t.Errorf("opened %+v, %v", opened, err)
		}

		time.Sleep(passwords.Lifetime + time.Hour)
		if list, err := work.SheetSchools(t.Context(), helpdesk.Scope{All: true}); err != nil || len(list) != 0 {
			t.Errorf("after 14 days: %+v, %v", list, err)
		}
		if sheet, err := work.OpenSheet(t.Context(), who, "400"); !errors.Is(err, passwords.ErrNothing) || sheet.Page != nil {
			t.Errorf("after 14 days: %v, %v", sheet, err)
		}
	})
}
