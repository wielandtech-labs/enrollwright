// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
)

func TestConfigInit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollwright.yaml")
	try := func(wantCode int, wantOut, wantErr string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(append([]string{"config"}, args...), &stdout, &stderr); code != wantCode ||
			!strings.Contains(stdout.String(), wantOut) || !strings.Contains(stderr.String(), wantErr) {
			t.Errorf("%q: code = %d, stdout = %q, stderr = %q", args, code, stdout.String(), stderr.String())
		}
	}
	try(2, "", usage, "init", "--sis", "powerschool")
	try(2, "", usage, "init", "--sis", "powerschool", "--config", path, "extra")
	try(2, "", "--sis must be powerschool", "init", "--config", path)
	try(2, "", "--sis must be powerschool", "init", "--sis", "skyward", "--config", path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a wrong command wrote a file (%v)", err)
	}
	try(0, "experimental", "", "init", "--sis", "powerschool", "--config", path)
	try(2, "", "district.timezone: has no value", "check", "--config", path)

	write(t, path, "mine")
	try(1, "", "already exists", "init", "--sis", "powerschool", "--config", path)
	if text, err := os.ReadFile(path); err != nil || string(text) != "mine" {
		t.Errorf("the file was replaced: %q (%v)", text, err)
	}
}

func TestPowerSchoolCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := t.TempDir()
		in, settings := filepath.Join(folder, "in"), filepath.Join(folder, "e.yaml")
		write(t, settings, `district: {timezone: America/Detroit}
source: {type: mapped-csv, preset: powerschool, path: '`+in+`', file: students.csv, settle_for: 10s, after_import: delete}
targets: [google]
google: {customer_id: C0test, group_domain: students.example.org}
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: /Students, managed_ous: [/Students]}
`)
		write(t, filepath.Join(in, "students.csv"), `STUDENTS.Student_Number,STUDENTS.Enroll_Status,STUDENTS.First_Name,STUDENTS.Middle_Name,STUDENTS.Last_Name,STUDENTS.Grade_Level,STUDENTS.SchoolID,STUDENTS.ExitDate,STUDENTS.ExitCode
0012,0,Alex,,Smith,9,300,,
0013,2,Mei,,Li,5,100,2027-02-12,T1
0014,4,Old,,Record,,,,
`)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"config", "check", "--config", settings}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "experimental") {
			t.Errorf("config check: code = %d, stderr = %q", code, stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		code := importCommand(t.Context(), []string{"--config", settings, "--db", filepath.Join(folder, "e.db"), "--create-db"}, &stdout, &stderr)
		const want = "Imported students.csv: 2 students, 1 active. Left out 1 historical (Enroll_Status 4).\n"
		if code != 0 || stdout.String() != want || !strings.Contains(stderr.String(), "experimental") {
			t.Errorf("import: code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
		}
	})
}
