// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// An account that exists on every Windows machine and stands for one service.
const oneService = `NT SERVICE\TrustedInstaller`

func setAccess(t *testing.T, path, sddl string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func access(t *testing.T, path string) string {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.String()
}

func TestFileIsEncrypted(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	s := open(t, folder)
	set(t, s, "google", "made-up value")
	path := filepath.Join(folder, "google")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("made-up value")) {
		t.Error("the file holds the value as plain text")
	}
	for i := range data {
		changed := bytes.Clone(data)
		changed[i] ^= 1
		if _, err := unprotect("google", changed); err == nil {
			t.Errorf("byte %d of %d changed: still decrypts", i, len(data))
		}
	}
	if _, err := unprotect("entra", data); err == nil {
		t.Error("a renamed file still decrypts")
	}
}

func TestFolderAccess(t *testing.T) {
	// A parent that everyone can read, as a folder in C:\ is.
	parent := t.TempDir()
	setAccess(t, parent, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;OW)(A;OICI;FR;;;BU)")
	folder := filepath.Join(parent, "secrets")
	s := open(t, folder)
	set(t, s, "before", "made-up value")
	if err := s.GrantRead(oneService); err != nil {
		t.Fatal(err)
	}
	set(t, s, "after", "made-up value")

	service, _, _, err := windows.LookupSID("", oneService)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "before", "after", dataKeyName, auditKeyName} {
		got := access(t, filepath.Join(folder, name))
		if strings.Contains(got, ";;;BU)") {
			t.Errorf("%q: ordinary users have access: %s", name, got)
		}
		if !strings.Contains(got, ";0x1200a9;;;"+service.String()+")") {
			t.Errorf("%q: the service can't read it: %s", name, got)
		}
	}
	open(t, folder)

	if err := s.GrantRead(`BUILTIN\Users`); err == nil {
		t.Error("gave access to a group")
	}
	if err := s.GrantRead("no-such-account-here"); err == nil {
		t.Error("gave access to an account that doesn't exist")
	}
}

func TestOpenRefusesExposedFiles(t *testing.T) {
	const private = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	folder := filepath.Join(t.TempDir(), "secrets")
	set(t, open(t, folder), "google", "made-up value")
	for _, path := range []string{filepath.Join(folder, "google"), folder} {
		for who, rule := range map[string]string{
			"users":               "(A;;FR;;;BU)",
			"everyone":            "(A;;FR;;;WD)",
			"authenticated users": "(A;;FR;;;AU)",
			"all services":        "(A;;FR;;;S-1-5-80-0)",
			"network service":     "(A;;FR;;;NS)",
			"an unknown account":  "(A;;FR;;;S-1-5-21-1-2-3-1001)",
		} {
			setAccess(t, path, private+rule)
			if _, err := Open(folder); !errors.Is(err, ErrExposed) {
				t.Errorf("%s open to %s: %v", path, who, err)
			}
		}
		setAccess(t, path, private)
		open(t, folder)
	}
}
