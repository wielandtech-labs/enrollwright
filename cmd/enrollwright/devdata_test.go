// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func devdataRun(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(append([]string{"devdata"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// readTree returns the content of every file under dir, by relative path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		files[filepath.ToSlash(name)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestDevdataWritesTheSameFilesTwice(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		files int
		has   string
	}{
		{"defaults", nil, 1, "students.csv"},
		{"powerschool", []string{"--format", "powerschool"}, 1, "students.csv"},
		{"oneroster 1.1", []string{"--format", "oneroster"}, 3, "users.csv"},
		{"oneroster 1.2", []string{"--format", "oneroster", "--oneroster-version", "1.2"}, 4, "roles.csv"},
		{"fault", []string{"--fault", "truncated"}, 1, "students.csv"},
		{"timeline", []string{"--timeline", "--students", "50"}, 365, "2027-07-08/students.csv"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var trees [2]map[string]string
			for i := range trees {
				dir := filepath.Join(t.TempDir(), "new", "folder")
				args := append([]string{"--seed", "9", "--out", dir}, tt.args...)
				if code, _, stderr := devdataRun(args...); code != 0 {
					t.Fatalf("exit code %d: %s", code, stderr)
				}
				trees[i] = readTree(t, dir)
			}
			if !reflect.DeepEqual(trees[0], trees[1]) {
				t.Error("two runs with one seed differ")
			}
			if len(trees[0]) != tt.files || trees[0][tt.has] == "" {
				t.Errorf("got %d files, want %d including %s", len(trees[0]), tt.files, tt.has)
			}
		})
	}
}

func TestDevdataRefusesAFolderInUse(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "students.csv")
	if err := os.WriteFile(existing, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := devdataRun("--out", dir)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "not empty") {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if tree := readTree(t, dir); len(tree) != 1 || tree["students.csv"] != "keep me" {
		t.Error("the folder was changed")
	}
}

func TestDevdataRefusesBadFlags(t *testing.T) {
	tests := []struct {
		want string
		args []string
	}{
		{"--out is required", nil},
		{"unexpected argument", []string{"--out", "x", "extra"}},
		{"--students must be", []string{"--out", "x", "--students", "49"}},
		{"--format must be", []string{"--out", "x", "--format", "excel"}},
		{"--oneroster-version must be", []string{"--out", "x", "--format", "oneroster", "--oneroster-version", "2"}},
		{"--oneroster-version needs", []string{"--out", "x", "--oneroster-version", "1.2"}},
		{"--fault must be", []string{"--out", "x", "--fault", "fire"}},
		{"--fault must be", []string{"--out", "x", "--fault", ""}},
		{"--fault can't be used", []string{"--out", "x", "--fault", "empty", "--timeline"}},
		{"not defined", []string{"--nonsense"}},
	}
	for _, tt := range tests {
		t.Chdir(t.TempDir())
		code, stdout, stderr := devdataRun(tt.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tt.want) {
			t.Errorf("%q: code %d, stdout %q, stderr %q", tt.args, code, stdout, stderr)
		}
		if _, err := os.Stat("x"); err == nil {
			t.Errorf("%q: wrote files", tt.args)
		}
	}
}
