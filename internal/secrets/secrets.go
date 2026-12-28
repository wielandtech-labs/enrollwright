// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// These errors never contain a secret value.
var (
	ErrNotFound = errors.New("secret not found")
	ErrExposed  = errors.New("other accounts can use this secret")
	ErrName     = errors.New("not a usable secret name: use 1 to 64 lowercase letters, digits, '-' and '_', starting with a letter")
	ErrReserved = errors.New("the names " + dataKeyName + " and " + auditKeyName + " are reserved: Enrollwright manages those keys itself")
	// ErrUnusable means a secret is there but is damaged, empty or, on Windows,
	// was stored on another machine.
	ErrUnusable = errors.New("this secret can't be used")

	errWindowsOnly = errors.New("a service account can only be given access on Windows. Here, run this command as the service's user")
)

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	// Windows treats these as devices, whatever folder they are in.
	devicePattern = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)
)

// Store is a folder of secrets.
type Store struct {
	folder string
}

// Open checks a folder of secrets. It fails with ErrExposed if other accounts
// can use any of them. A folder that doesn't exist yet holds no secrets; Set
// creates it.
func Open(folder string) (*Store, error) {
	// An absolute path keeps errors clear about which folder was used.
	folder, err := filepath.Abs(folder)
	if err != nil {
		return nil, err
	}
	s := &Store{folder: folder}
	files, err := s.files()
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}

	problems := []error{checkFolder(folder)}
	for _, name := range files {
		f, err := s.open(name)
		if err == nil {
			err = f.Close()
		}
		problems = append(problems, err)
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return s, nil
}

// Get returns a secret, without any line breaks at its end.
func (s *Store) Get(name string) (core.Secret, error) {
	if err := CheckName(name); err != nil {
		return core.Secret{}, err
	}
	return s.read(name)
}

// Set saves a secret, replacing any earlier value. It drops line breaks at the
// end, which are easy to add by accident.
func (s *Store) Set(name string, value core.Secret) error {
	if err := CheckName(name); err != nil {
		return err
	}
	return s.write(name, value, os.Rename)
}

// Delete removes a secret.
func (s *Store) Delete(name string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.folder, name))
	if errors.Is(err, fs.ErrNotExist) {
		return s.notFound(name)
	}
	return err
}

// List returns the names of the secrets in order, without Enrollwright's own keys.
func (s *Store) List() ([]string, error) {
	files, err := s.files()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range files {
		if CheckName(name) == nil {
			names = append(names, name)
		}
	}
	return names, nil
}

// GrantRead lets a Windows service account read every secret in the folder,
// including ones added later. It creates Enrollwright's own keys if they are
// missing, since the account can't.
func (s *Store) GrantRead(account string) error {
	if runtime.GOOS != "windows" {
		return errWindowsOnly
	}
	if err := s.createFolder(); err != nil {
		return err
	}
	if err := grantRead(s.folder, account); err != nil {
		return err
	}
	for _, name := range []string{dataKeyName, auditKeyName} {
		if _, err := s.ensureKey(name); err != nil {
			return err
		}
	}
	return nil
}

// CheckName returns an error if a secret can't have this name. The error never
// repeats the name, which could be a credential typed in the wrong place.
func CheckName(name string) error {
	if !namePattern.MatchString(name) || devicePattern.MatchString(name) {
		return ErrName
	}
	if name == dataKeyName || name == auditKeyName {
		return ErrReserved
	}
	return nil
}

// files returns every file in the folder. Names that start with a dot are left
// out: they are unfinished writes, and the links Kubernetes keeps in a mounted
// folder.
func (s *Store) files() ([]string, error) {
	entries, err := os.ReadDir(s.folder)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// Stat follows links, which mounted secrets often are.
		info, err := os.Stat(filepath.Join(s.folder, entry.Name()))
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// open opens a secret's file after checking who else can use it.
func (s *Store) open(name string) (*os.File, error) {
	f, err := os.Open(filepath.Join(s.folder, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, s.notFound(name)
	}
	if err != nil {
		return nil, err
	}
	if err := checkFile(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func (s *Store) read(name string) (core.Secret, error) {
	f, err := s.open(name)
	if err != nil {
		return core.Secret{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return core.Secret{}, err
	}
	data := make([]byte, info.Size())
	if _, err := f.ReadAt(data, 0); err != nil && len(data) > 0 {
		return core.Secret{}, fmt.Errorf("read %s: %w", f.Name(), err)
	}
	plain, err := unprotect(name, data)
	if err != nil {
		return core.Secret{}, fmt.Errorf("%w: %s: %w", ErrUnusable, f.Name(), err)
	}
	value := trim(string(plain))
	if value.IsZero() {
		return core.Secret{}, fmt.Errorf("%w: %s is empty", ErrUnusable, f.Name())
	}
	return value, nil
}

// write saves a value under a temporary name and then moves it into place, so
// that a crash never leaves half a secret.
func (s *Store) write(name string, value core.Secret, place func(from, to string) error) error {
	value = trim(value.Reveal())
	if value.IsZero() {
		return errors.New("the value is empty")
	}
	data, err := protect(name, []byte(value.Reveal()))
	if err != nil {
		return err
	}
	if err := s.createFolder(); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.folder, ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return place(f.Name(), filepath.Join(s.folder, name))
}

// createFolder creates the folder if needed and checks it either way.
func (s *Store) createFolder() error {
	if err := makeFolder(s.folder); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create the secrets folder: %w", err)
	}
	return checkFolder(s.folder)
}

func (s *Store) notFound(name string) error {
	return fmt.Errorf("%w: %s in %s", ErrNotFound, name, s.folder)
}

func trim(value string) core.Secret {
	return core.NewSecret(strings.TrimRight(value, "\r\n"))
}
