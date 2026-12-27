// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func TestRunDBBackup(t *testing.T) {
	folder := t.TempDir()
	t.Chdir(folder) // the default database is in the current folder
	s, err := store.Open(t.Context(), defaultDatabase)
	if err != nil {
		t.Fatal(err)
	}
	// Leave it open, to show that a backup works while it is in use.
	defer func() { _ = s.Close() }()

	for i, args := range [][]string{
		{"db", "backup", "0.db"},
		{"db", "backup", "--db", defaultDatabase, "1.db"},
		{"db", "backup", "2.db", "--db", filepath.Join(folder, defaultDatabase)},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("run(%q) = %d: %s", args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "First passwords are not included") {
			t.Errorf("stdout = %q", stdout.String())
		}
		view, err := store.OpenReadOnly(t.Context(), string(rune('0'+i))+".db")
		if err != nil {
			t.Fatal(err)
		}
		if err := view.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestRunDBErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	tests := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"db"}, 2, dbUsage},
		{[]string{"db", "delete"}, 2, dbUsage},
		{[]string{"db", "backup"}, 2, dbUsage},
		{[]string{"db", "backup", "a", "b"}, 2, dbUsage},
		{[]string{"db", "backup", "a", "--unknown"}, 2, dbUsage},
		{[]string{"db", "backup", "a"}, 1, "enrollwright: open the database"},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(tt.args, &stdout, &stderr); code != tt.code {
			t.Errorf("run(%q) = %d, want %d", tt.args, code, tt.code)
		}
		if !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
			t.Errorf("run(%q) stdout = %q, stderr = %q", tt.args, stdout.String(), stderr.String())
		}
	}
}
