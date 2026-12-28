// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const rulesSettings = `district: {timezone: America/Detroit}
source: {type: oneroster-csv, path: in, after_import: delete, student_key: identifier}
targets: [google]
google: {customer_id: C0test, group_domain: students.example.org}
username:
  templates:
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}'
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}'
email: '{{ .Username }}@students.example.org'
password: {initial: 'Hunter-{{ .StudentNumber }}'}
placement: {mode: grade, ou: '/Students/{{ .School }}/Grade {{ .Grade }}', managed_ous: [/Students]}
groups: [{name: 'students-{{ .School }}'}]
`

func saveStudents(t *testing.T, path string, at time.Time, students ...core.Student) {
	t.Helper()
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if len(students) == 0 {
		return
	}
	if _, err := db.SaveImport(t.Context(), store.Import{Source: "a.csv", FileHash: at.String(), ImportedAt: at}, students); err != nil {
		t.Fatal(err)
	}
}

func TestRulesTest(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "e.yaml", rulesSettings)
	grade, err := core.ParseGrade("9")
	if err != nil {
		t.Fatal(err)
	}
	student := func(number, first, last string, status core.Status) core.Student {
		return core.Student{StudentNumber: number, Status: status, First: first, Middle: "Jordan", Last: last, Grade: grade, School: "300"}
	}
	alex := student("001002", "Alex", "Smith", core.StatusActive)
	december := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)

	saveStudents(t, "empty.db", december)
	// April is in the school year before, so the same grade gives another year.
	saveStudents(t, "e.db", december.AddDate(0, -8, 0), student("9", "Gone", "Away", core.StatusActive))
	saveStudents(t, "e.db", december.AddDate(0, -5, 0), student("5", "Summer", "Uncertain", core.StatusActive))
	saveStudents(t, "e.db", december, alex, student("2", "明", "李", core.StatusActive),
		student("3", "Riley", "Stone", core.StatusInactive), student("4", "Theo", "Marsh", core.StatusPreEnrolled))
	saveStudents(t, "summer.db", december.AddDate(0, -5, 0), alex, student("2", "Mei", "Li", core.StatusActive))

	db, err := store.OpenExisting(context.Background(), "summer.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReserveUsernames(t.Context(), []store.Reservation{
		{Username: "wrong", StudentNumber: "2", First: "Mei", Last: "Li", ReservedAt: december},
		{Username: "several", StudentNumber: "2", First: "Mei", Last: "Li", ReservedAt: december},
		{Username: "30asmith2", StudentNumber: "001002", First: "Alex", Last: "Smith", ReservedAt: december},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	const want = `Student 001002 (active)

username.templates[0]  30asmith
username.templates[1]  30ajsmith
email                  30asmith@students.example.org
password.initial       [redacted]
placement.ou           /Students/300/Grade 9
groups[0].name         students-300

The other templates use the username 30asmith, from username.templates[0].
It has not been checked against other accounts.
`
	for _, tt := range []struct {
		args            string
		code            int
		wantOut, stderr string
	}{
		{"--student-number 001002 --db e.db", 0, want, ""},
		{"--student-number 2 --db e.db", 2, "username.templates[0]  FAILED: ", ""},
		{"--student-number 2 --db e.db", 2, "No username template works", ""},
		{"--student-number 3 --db e.db", 0, "the student is inactive", ""},
		{"--student-number 4 --db e.db", 0, "pre-enrolled, so a run would not create an account yet", ""},
		{"--student-number 9 --db e.db", 0, "not in the latest import", ""},
		{"--student-number 9 --db e.db", 0, "username.templates[0]  29gaway\n", ""},
		{"--student-number 1002 --db e.db", 2, "", `no imported student has the number "1002". Include any zeros`},
		{"--student-number 001002 --db empty.db", 2, "", "no students have been imported"},
		{"--student-number 001002 --db missing.db", 1, "", "open the database"},
		{"--student-number 001002 --db summer.db", 0, "FAILED: the student has no value for .GradYear", ""},
		{"--student-number 5 --db e.db", 2, "", "add --school-year"},
		{"--student-number 5 --db e.db --school-year 2027", 0, "30suncertain", ""},
		{"--student-number 2 --db summer.db --school-year 2027", 2, "several saved usernames", ""},
		{"--student-number 001002 --db summer.db --school-year 2027", 0, "saved username, 30asmith2", ""},
		{"--student-number 001002 --db summer.db --school-year 27", 2, "", "four-digit year"},
		{"--student-number 001002 --db e.db --school-year 0", 2, "", "four-digit year"},
		{"--student-number 001002 --db e.db --school-year 20270", 2, "", "four-digit year"},
		{"--db e.db", 2, "", rulesUsage},
		{"--student-number 001002 extra", 2, "", rulesUsage},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"rules", "test", "--config", "e.yaml"}, strings.Fields(tt.args)...)
		code := run(args, &stdout, &stderr)
		if code != tt.code || !strings.Contains(stdout.String(), tt.wantOut) || !strings.Contains(stderr.String(), tt.stderr) ||
			(tt.wantOut == "") != (stdout.Len() == 0) || (tt.stderr == "") != (stderr.Len() == 0) {
			t.Errorf("%s: code = %d, want %d; stdout = %q; stderr = %q", tt.args, code, tt.code, stdout.String(), stderr.String())
		}
		if strings.Contains(stdout.String()+stderr.String(), "Hunter") {
			t.Errorf("%s: the output has the password in it", tt.args)
		}
	}
}

func TestRulesTestSettings(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "bad.yaml", "colour: blue")
	for _, tt := range []struct {
		args string
		code int
		want string
	}{
		{"rules", 2, rulesUsage},
		{"rules nonsense", 2, rulesUsage},
		{"rules test --student-number 1", 2, rulesUsage},
		{"rules test --student-number 1 --config bad.yaml", 2, "unknown key"},
		{"rules test --student-number 1 --config missing.yaml", 1, "can't read the settings file"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(strings.Fields(tt.args), &stdout, &stderr); code != tt.code || !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
			t.Errorf("%s: code = %d, want %d; stdout = %q; stderr = %q", tt.args, code, tt.code, stdout.String(), stderr.String())
		}
	}
}
