// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func open(t *testing.T, folder string) *Store {
	t.Helper()
	s, err := Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func set(t *testing.T, s *Store, name, value string) {
	t.Helper()
	if err := s.Set(name, core.NewSecret(value)); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	s := open(t, folder)
	if names, err := s.List(); err != nil || names != nil {
		t.Fatalf("List before anything is stored = %q, %v", names, err)
	}
	values := map[string]struct{ in, want string }{
		"plain":   {"made-up value", "made-up value"},
		"key":     {"-----BEGIN-----\r\nabc\n-----END-----\n", "-----BEGIN-----\r\nabc\n-----END-----"},
		"unicode": {" pä ss\x00\xff ", " pä ss\x00\xff "},
		"windows": {"value\r\n", "value"},
		"large":   {strings.Repeat("x", 60_000), strings.Repeat("x", 60_000)},
	}
	for name, v := range values {
		set(t, s, name, "earlier value")
		set(t, s, name, v.in)
	}

	s = open(t, folder) // as after a restart
	for name, v := range values {
		got, err := s.Get(name)
		if err != nil || got.Reveal() != v.want {
			t.Errorf("Get(%s): err = %v, right value = %t", name, err, got.Reveal() == v.want)
		}
	}
	names, err := s.List()
	if want := []string{"key", "large", "plain", "unicode", "windows"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("List = %q, %v, want %q", names, err, want)
	}
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) != len(values) {
		t.Errorf("the folder has %d files, want %d: %v", len(entries), len(values), err)
	}

	if err := s.Delete("plain"); err != nil {
		t.Error(err)
	}
	if _, err := s.Get("plain"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: %v", err)
	}
	if err := s.Delete("plain"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
	}
}

func TestRefusedNamesAndValues(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "secrets"))
	for _, name := range []string{"", "Hunter2!", "../up", "a/b", `a\b`, ".hidden", "2fa", "nul", "com1", strings.Repeat("a", 65), dataKeyName} {
		want := ErrName
		if name == dataKeyName {
			want = ErrReserved
		}
		_, getErr := s.Get(name)
		for _, err := range []error{getErr, s.Set(name, core.NewSecret("x")), s.Delete(name)} {
			if !errors.Is(err, want) {
				t.Errorf("%q: %v, want %v", name, err, want)
			} else if name == "Hunter2!" && strings.Contains(err.Error(), name) {
				t.Errorf("the error repeats the name: %v", err)
			}
		}
	}
	for _, value := range []string{"", "\r\n\n"} {
		if err := s.Set("name", core.NewSecret(value)); err == nil {
			t.Errorf("Set accepted the empty value %q", value)
		}
	}
	if _, err := os.Stat(s.folder); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused Set created the folder: %v", err)
	}
}

func TestEncrypt(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	s := open(t, folder)
	password := core.NewSecret("made-up-passphrase-42")
	const student = "001234"

	if _, err := s.Decrypt([]byte{formatV1, 0}, student); !errors.Is(err, ErrNotFound) {
		t.Errorf("Decrypt without a data key: %v", err)
	}
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Error("Decrypt created something")
	}

	data, err := s.Encrypt(password, student)
	if err != nil {
		t.Fatal(err)
	}
	s = open(t, folder) // as after a restart
	if got, err := s.Decrypt(data, student); err != nil || got.Reveal() != password.Reveal() {
		t.Errorf("Decrypt: err = %v, right value = %t", err, got.Reveal() == password.Reveal())
	}
	again, err := s.Encrypt(password, student)
	if err != nil || bytes.Equal(again, data) {
		t.Errorf("encrypting twice gave the same bytes, or failed: %v", err)
	}
	if bytes.Contains(data, []byte(password.Reveal())) {
		t.Error("the encrypted data contains the password")
	}

	for i := range data {
		changed := bytes.Clone(data)
		changed[i] ^= 1
		if _, err := s.Decrypt(changed, student); !errors.Is(err, ErrDecrypt) {
			t.Errorf("byte %d changed: %v", i, err)
		}
		if _, err := s.Decrypt(data[:i], student); !errors.Is(err, ErrDecrypt) {
			t.Errorf("cut to %d bytes: %v", i, err)
		}
	}
	if _, err := s.Decrypt(data, "1234"); !errors.Is(err, ErrDecrypt) {
		t.Errorf("another student: %v", err)
	}
	if names, err := s.List(); err != nil || names != nil {
		t.Errorf("List = %q, %v, want no data key in it", names, err)
	}

	if err := os.Remove(filepath.Join(folder, dataKeyName)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Encrypt(password, student); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decrypt(data, student); !errors.Is(err, ErrDecrypt) {
		t.Errorf("another data key: %v", err)
	}
}

func TestEncryptNeedsPasswordAndStudent(t *testing.T) {
	s := open(t, t.TempDir())
	if _, err := s.Encrypt(core.Secret{}, "1"); err == nil {
		t.Error("accepted an empty password")
	}
	if _, err := s.Encrypt(core.NewSecret("x"), ""); err == nil {
		t.Error("accepted no student number")
	}
}

// A damaged data key must stop everything, not be replaced.
func TestDamagedDataKey(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "secrets"))
	if err := s.write(dataKeyName, core.NewSecret("c2hvcnQ="), os.Rename); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Encrypt(core.NewSecret("x"), "1"); err == nil || strings.Contains(err.Error(), "c2hvcnQ=") {
		t.Errorf("Encrypt with a short data key: %v", err)
	}
}

// Several processes may need the first data key at once. All must use one.
func TestDataKeyRace(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	encrypted := make([][]byte, 8)
	var wg sync.WaitGroup
	for i := range encrypted {
		wg.Go(func() {
			s, err := Open(folder)
			if err == nil {
				encrypted[i], err = s.Encrypt(core.NewSecret("x"), "1")
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s := open(t, folder)
	for i, data := range encrypted {
		if _, err := s.Decrypt(data, "1"); err != nil {
			t.Errorf("password %d: %v", i, err)
		}
	}
}
