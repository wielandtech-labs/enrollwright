// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const importSettings = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: students.csv
  settle_for: 10s
  after_import: delete
  columns:
    student_number: ID
    status: Status
    first_name: First
    last_name: Last
    grade: Grade
    school_code: School
targets: [google]
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students}
`

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The clock in synctest jumps ahead, so the wait for the file takes no time.
func TestImportCommand(t *testing.T) {
	synctest.Test(t, testImportCommand)
}

func testImportCommand(t *testing.T) {
	folder := t.TempDir()
	settings, export, db := filepath.Join(folder, "e.yaml"), filepath.Join(folder, "in", "students.csv"), filepath.Join(folder, "e.db")
	write(t, settings, strings.Replace(importSettings, "path: in", "path: '"+filepath.Dir(export)+"'", 1))
	const good = "ID,Status,First,Last,Grade,School\n0012,active,Alex,Smith,9,300\n0013,inactive,Mei,Li,,300\n"

	try := func(wantCode int, wantOut, wantErr string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := importCommand(t.Context(), append([]string{"--config", settings, "--db", db}, args...), &stdout, &stderr)
		if code != wantCode || !strings.Contains(stdout.String(), wantOut) || !strings.Contains(stderr.String(), wantErr) {
			t.Fatalf("code = %d, want %d; stdout = %q, want %q; stderr = %q, want %q",
				code, wantCode, stdout.String(), wantOut, stderr.String(), wantErr)
		}
		if strings.Contains(stderr.String(), "Alex") || strings.Contains(stderr.String(), "0012") {
			t.Errorf("stderr repeats a cell: %s", stderr.String())
		}
	}

	write(t, export, good)
	try(1, "", "add --create-db if this is the first import")
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("a database was created at a missing path (%v)", err)
	}
	try(2, "", "row 3, column Grade: is blank", "--create-db")
	write(t, export, strings.Replace(good, "Li,,", "Li,K,", 1))
	try(0, "Imported students.csv: 2 students, 1 active.", "Waiting")

	view, err := store.OpenReadOnly(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	students, err := view.Students(t.Context())
	if err != nil || len(students) != 2 || students[0].StudentNumber != "0012" {
		t.Errorf("saved %+v (%v)", students, err)
	}
	if err := view.Close(); err != nil {
		t.Error(err)
	}
}

func TestRunImportErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "bad.yaml", "colour: blue")
	write(t, "oneroster.yaml", `district: {timezone: America/Detroit}
source: {type: oneroster-csv, path: in, after_import: delete}
targets: [google]
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students}
`)
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"import"}, 2, importUsage},
		{[]string{"import", "--config", "bad.yaml", "extra"}, 2, importUsage},
		{[]string{"import", "--config", "bad.yaml"}, 2, "unknown key"},
		{[]string{"import", "--config", "missing.yaml"}, 1, "can't read the settings file"},
		{[]string{"import", "--config", "oneroster.yaml", "--create-db"}, 1, "not supported yet"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(tt.args, &stdout, &stderr); code != tt.code || !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
			t.Errorf("run(%q) = %d, want %d; stdout = %q, stderr = %q", tt.args, code, tt.code, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(defaultDatabase); !os.IsNotExist(err) {
		t.Errorf("a database was created (%v)", err)
	}
}
