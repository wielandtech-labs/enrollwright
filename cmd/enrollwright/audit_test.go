// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func TestAuditCommands(t *testing.T) {
	dir := t.TempDir()
	database, folder := filepath.Join(dir, "test.db"), filepath.Join(dir, "secrets")
	check := func(args []string, wantCode int, wantOut, wantErr string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := auditCommand(t.Context(), args, &stdout, &stderr)
		if code != wantCode || !strings.Contains(stdout.String(), wantOut) || !strings.Contains(stderr.String(), wantErr) ||
			(wantOut == "") != (stdout.Len() == 0) || (wantErr == "") != (stderr.Len() == 0) {
			t.Errorf("audit %q: code = %d, want %d\nstdout: %s\nstderr: %s", args, code, wantCode, &stdout, &stderr)
		}
	}
	search := func(args ...string) []string { return append([]string{"search", "--db", database}, args...) }
	verify := []string{"verify", "--db", database, "--secrets", folder}
	newKey := []string{"new-key", "--db", database, "--secrets", folder, "--reason", "moved servers"}

	check(verify, 1, "", "open the database")
	check(newKey, 1, "", "open the secrets folder")
	if _, err := os.Stat(database); err == nil {
		t.Fatal("a database was created")
	}
	db, err := store.Open(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	check(verify, 0, "empty", "")

	keys, err := secrets.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 7, 1, 23, 59, 59, 0, time.UTC)
	log, err := audit.Open(t.Context(), db, keys, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, student := range []string{"001", "002", "1"} {
		if err := log.Record(context.Background(), audit.Event{
			Kind: "password_sheet", StudentNumber: student, Person: "tech-" + student, Result: audit.ResultOK,
		}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	check(verify, 0, "Checked 3 events and found no edits", "")
	check(newKey, 1, "", "the audit key works")
	check(append(verify, "--expect", "4:00112233445566778899aabbccddeeff"), 1, "", "event 4 was removed")
	check(append(verify, "--expect", "4"), 2, "", "--expect: not an event number")
	check(search("--student-number", "001"), 0, "tech-001", "")
	check(search("--student-number", "01"), 0, "EVENT", "No events found")
	check(search("--since", "2027-07-02", "--format", "csv"), 0, "tech-002", "")

	var stdout, stderr bytes.Buffer
	auditCommand(t.Context(), search("--student-number", "1", "--since", "2027-07-02", "--format", "csv"), &stdout, &stderr)
	if want := "id,time,run,plan,change_id,target,student_number,type,fields,old_ou,new_ou,old_enabled,new_enabled," +
		"old_group,new_group,reason,person,approver,result\n" +
		"3,2027-07-02T00:00:01.000Z,,,,,1,password_sheet,,,,,,,,,tech-1,,ok\n"; stdout.String() != want {
		t.Errorf("CSV:\n%s\nwant:\n%s", &stdout, want)
	}

	check(nil, 2, "", auditUsage)
	check([]string{"delete"}, 2, "", auditUsage)
	check([]string{"verify", "extra"}, 2, "", auditUsage)
	check([]string{"verify", "--reason", "x"}, 2, "", auditUsage)
	check([]string{"new-key", "--db", database}, 2, "", "--reason is required")
	check(search("--student-number", ""), 2, "", "--student-number is empty")
	check(search("--since", "07/01/2027"), 2, "", "--since must be")
	check(search("--format", "xml"), 2, "", "--format must be")

	if err := os.Remove(filepath.Join(folder, "audit-key")); err != nil {
		t.Fatal(err)
	}
	check(verify, 1, "", "secret not found")
	check([]string{"new-key", "--db", database, "--secrets", folder + "x", "--reason", "x"}, 1, "", "Check --secrets")
	check(newKey, 0, "Started a new audit key", "")
	check(verify, 0, "Events 1 to 3 can't be checked", "")

	raw, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), "DROP TRIGGER audit_events_no_update; UPDATE audit_events SET reason = 'x' WHERE id = 4"); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	check(verify, 1, "", "the audit log was edited: event 4 was changed")
}
