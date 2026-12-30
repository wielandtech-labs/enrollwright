// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

func TestWaiting(t *testing.T) {
	folder := t.TempDir()
	write := func(name, text string, at time.Time) {
		t.Helper()
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	mapped := config.Source{Type: config.SourceMapped, Path: folder, File: "students*.csv"}
	roster := config.Source{Type: config.SourceOneRoster, Path: folder}
	last := map[config.SourceType]string{}
	check := func(what string, src config.Source, changed bool) {
		t.Helper()
		got, err := Waiting(src)
		if err != nil {
			t.Fatal(err)
		}
		if (got != last[src.Type]) != changed {
			t.Errorf("%s: %q, before %q", what, got, last[src.Type])
		}
		last[src.Type] = got
	}
	at := time.Date(2027, 3, 1, 5, 0, 0, 0, time.UTC)
	check("empty", mapped, false)
	check("empty", roster, false)
	write("other.txt", "x", at)
	check("another file", mapped, false)
	check("another file", roster, false)
	write("students.csv", "x", at)
	check("a new export", mapped, true)
	check("a new export", mapped, false)
	write("students.csv", "y", at.Add(time.Second))
	check("a newer one", mapped, true)
	write("students2.csv", "x", at)
	check("two exports", mapped, true) // Run says what is wrong
	check("two exports", mapped, false)
	write("users.csv", "x", at)
	check("one file", roster, true)
	write("orgs.csv", "x", at)
	check("two files", roster, true)
	check("two files", roster, false)

	mapped.Path = filepath.Join(folder, "missing")
	if _, err := Waiting(mapped); err == nil {
		t.Error("a missing folder looks empty")
	}
}
