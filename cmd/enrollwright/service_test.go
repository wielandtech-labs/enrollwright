// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func TestServiceArguments(t *testing.T) {
	for _, args := range [][]string{
		{}, {"other"}, {"install"}, {"install", "--config", "x", "y"}, {"install", "--config", "x", "--db", ""}, {"start", "--config", "x"}, {"stop", "now"},
	} {
		var stderr bytes.Buffer
		if _, ok := parseService(args, &stderr); ok || !strings.Contains(stderr.String(), "Usage: enrollwright service") {
			t.Errorf("%q: accepted, or without help: %s", args, &stderr)
		}
	}
	opts, ok := parseService([]string{"install", "--config", "x", "--account", `EXAMPLE\gmsa$`}, t.Output())
	if !ok || opts.files.database != defaultDatabase || opts.files.secrets != defaultSecrets || opts.account != `EXAMPLE\gmsa$` {
		t.Errorf("got %+v", opts)
	}
}

func TestCheckInstall(t *testing.T) {
	d := newDistrict(t, "empty.csv")
	db, err := store.Open(t.Context(), d.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	good := readFile(t, d.settings) + "\nschedule: {times: ['05:30']}\n"
	write(t, d.settings, good)
	files := serviceFiles{d.settings, d.db, filepath.Join(d.folder, "secrets")}
	program := filepath.Join(t.TempDir(), "enrollwright.exe")

	t.Chdir(d.folder)
	got, _, err := checkInstall(serviceFiles{"e.yaml", "e.db", "secrets"}, "", program)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{got.settings, got.database, got.secrets} {
		if !filepath.IsAbs(path) {
			t.Errorf("%s is not a full path", path)
		}
	}

	check := func(name, settings, account, program, want string) {
		t.Helper()
		write(t, d.settings, settings)
		if _, _, err := checkInstall(files, account, program); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	check("a normal account", good, `EXAMPLE\admin`, program, "managed service account")
	check("the program beside the database", good, "", filepath.Join(d.folder, "bin", "enrollwright.exe"), "program can't be in it")
	check("nothing to do", strings.Replace(good, "schedule:", "#", 1), "", program, "neither a schedule nor a dashboard")
	relative := strings.ReplaceAll(good, "'"+filepath.Join(d.folder, "in")+"'", "in")
	if relative == good {
		t.Fatal("the settings have no such path")
	}
	check("a relative path", relative, "", program, "These are not: source.path")
	files.database += "x"
	check("no database", good, "", program, "import --create-db")
}

func TestInside(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "data")
	for path, want := range map[string]bool{
		filepath.Join(folder, "a.exe"): true, filepath.Join(folder, "b", "a.exe"): true, filepath.Join(folder, "..", "a.exe"): false,
		folder + "2": false, filepath.Join(folder, "..a"): true,
	} {
		if inside(path, folder) != want {
			t.Errorf("inside(%s) is %t", path, !want)
		}
	}
}
