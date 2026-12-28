// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package secrets

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestExposed(t *testing.T) {
	tests := []struct {
		mode                fs.FileMode
		ownedByUser, byRoot bool
	}{
		{0o600, false, false},
		{0o400, false, false},
		{0o440, true, false}, // how Kubernetes mounts a secret
		{0o640, true, false},
		{0o660, true, true},
		{0o604, true, true},
		{0o602, true, true},
		{0o601, true, true},
		{0o444, true, true}, // Docker's default
	}
	for _, tt := range tests {
		if got := exposed(tt.mode, 1000); got != tt.ownedByUser {
			t.Errorf("%04o owned by a user: %t", tt.mode, got)
		}
		if got := exposed(tt.mode, 0); got != tt.byRoot {
			t.Errorf("%04o owned by root: %t", tt.mode, got)
		}
	}
}

func TestOpenRefusesExposedFiles(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	s := open(t, folder)
	set(t, s, "google", "made-up value")
	if _, err := s.Encrypt(core.NewSecret("x"), "1"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{"": 0o700, "google": 0o600, dataKeyName: 0o600} {
		info, err := os.Stat(filepath.Join(folder, path))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%q: mode = %v, %v, want %v", path, info.Mode().Perm(), err, want)
		}
	}

	for _, name := range []string{"google", dataKeyName, ""} {
		path := filepath.Join(folder, name)
		if err := os.Chmod(path, 0o707); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(folder); !errors.Is(err, ErrExposed) {
			t.Errorf("Open with %q open to everyone: %v", name, err)
		}
		mode := fs.FileMode(0o600)
		if name == "" {
			mode = 0o700
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		open(t, folder)
	}

	// A file can also be exposed after the store was opened.
	if err := os.Chmod(filepath.Join(folder, "google"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("google"); !errors.Is(err, ErrExposed) {
		t.Errorf("Get: %v", err)
	}
}

// Kubernetes mounts each secret as a link into a hidden folder.
func TestMountedFolder(t *testing.T) {
	folder := t.TempDir()
	data := filepath.Join(folder, "..data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(data, "google")
	if err := os.WriteFile(file, []byte("made-up value\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/google", filepath.Join(folder, "google")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o777|fs.ModeSticky); err != nil {
		t.Fatal(err)
	}
	s := open(t, folder)
	if got, err := s.Get("google"); err != nil || got.Reveal() != "made-up value" {
		t.Errorf("Get: err = %v, right value = %t", err, got.Reveal() == "made-up value")
	}
	if err := os.Chmod(file, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(folder); !errors.Is(err, ErrExposed) {
		t.Errorf("Open with an exposed linked file: %v", err)
	}
}

func TestGrantReadIsForWindows(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "secrets"))
	if err := s.GrantRead("svc"); !errors.Is(err, errWindowsOnly) {
		t.Error(err)
	}
	if _, err := os.Stat(s.folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it created the folder: %v", err)
	}
}
