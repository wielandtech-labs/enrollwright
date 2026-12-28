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
google: {customer_id: C0test, group_domain: students.example.org}
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students, managed_ous: [/Students]}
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

func TestImportAcceptCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := t.TempDir()
		settings, export, db := filepath.Join(folder, "e.yaml"), filepath.Join(folder, "in", "students.csv"), filepath.Join(folder, "e.db")
		write(t, settings, strings.Replace(importSettings, "path: in", "path: '"+filepath.Dir(export)+"'", 1))
		try := func(wantCode int, want string, args ...string) string {
			t.Helper()
			var stdout, stderr bytes.Buffer
			code := importCommand(t.Context(), append(args, "--config", settings, "--db", db), &stdout, &stderr)
			if out := stdout.String() + stderr.String(); code != wantCode || !strings.Contains(out, want) {
				t.Fatalf("%q: code = %d, want %d; output %q, want %q", args, code, wantCode, out, want)
			}
			return stderr.String()
		}
		const one = "ID,Status,First,Last,Grade,School\n0012,active,Alex,Smith,9,300\n"
		write(t, export, one+"0013,active,Mei,Li,9,300\n")
		try(0, "2 active", "--create-db")

		write(t, export, one)
		out := try(2, "active students would go from 2 to 1")
		_, rest, _ := strings.Cut(out, "enrollwright import accept ")
		id, _, _ := strings.Cut(rest, " ")
		if id == "" {
			t.Fatalf("no ID in %q", out)
		}
		keys := filepath.Join(folder, "secrets")
		try(2, importUsage, "accept", id)
		try(2, importUsage, "accept", id, "--reason", " ")
		try(2, importUsage, "accept", "--reason", "x")
		try(2, importUsage, "accept", id, "more", "--reason", "x")
		try(2, "This export is "+id, "accept", "123", "--reason", "x", "--secrets", keys)
		if _, err := os.Stat(keys); !os.IsNotExist(err) {
			t.Errorf("a wrong ID created a key (%v)", err)
		}
		try(0, "1 students, 1 active", "accept", "--reason", "Mei moved", id, "--secrets", keys)

		var stdout, stderr bytes.Buffer
		if code := auditCommand(t.Context(), []string{"search", "--db", db}, &stdout, &stderr); code != 0 ||
			strings.Count(stdout.String(), "accept_import") != 2 || !strings.Contains(stdout.String(), "Accepted because: Mei moved") {
			t.Errorf("audit log: %d, %s%s", code, &stdout, &stderr)
		}
	})
}

func TestRunImportErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "bad.yaml", "colour: blue")
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"import"}, 2, importUsage},
		{[]string{"import", "--config", "bad.yaml", "extra"}, 2, importUsage},
		{[]string{"import", "--config", "bad.yaml"}, 2, "unknown key"},
		{[]string{"import", "--config", "missing.yaml"}, 1, "can't read the settings file"},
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

func TestImportOneRosterCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := t.TempDir()
		in, settings := filepath.Join(folder, "in"), filepath.Join(folder, "e.yaml")
		write(t, settings, `district: {timezone: America/Detroit}
source: {type: oneroster-csv, path: '`+in+`', student_key: identifier, settle_for: 10s, after_import: delete}
targets: [google]
google: {customer_id: C0test, group_domain: students.example.org}
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students, managed_ous: [/Students]}
`)
		write(t, filepath.Join(in, "manifest.csv"), "propertyName,value\noneroster.version,1.1\nfile.orgs,bulk\nfile.users,bulk\n")
		write(t, filepath.Join(in, "orgs.csv"), "sourcedId,status,dateLastModified,type,identifier\na,,,school,100\nb,,,school,200\n")
		write(t, filepath.Join(in, "users.csv"), "sourcedId,status,dateLastModified,orgSourcedIds,role,identifier,givenName,familyName,middleName,grades\n"+
			"u1,,,\"b,a\",student,0012,Alex,Smith,,09\n")

		var stdout, stderr bytes.Buffer
		code := importCommand(t.Context(), []string{"--config", settings, "--db", filepath.Join(folder, "e.db"), "--create-db"}, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "Imported OneRoster files: 1 students, 1 active.") ||
			!strings.Contains(stderr.String(), "users.csv, row 2: the student has 2 schools") {
			t.Errorf("code = %d; stdout = %q; stderr = %q", code, stdout.String(), stderr.String())
		}
		if strings.Contains(stderr.String(), "Alex") || strings.Contains(stderr.String(), "0012") {
			t.Errorf("stderr repeats a cell: %s", stderr.String())
		}
	})
}
