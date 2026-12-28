// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// The files that hold Enrollwright's own keys. Set, Get and Delete refuse them.
const (
	dataKeyName  = "data-key"  // see Encrypt
	auditKeyName = "audit-key" // see AuditKey

	keySize = 32
)

// AuditKey returns the key that protects the audit log against edits. It never
// creates one: the error matches ErrNotFound if there is none, and ErrUnusable
// if there is one that can't be used here.
func (s *Store) AuditKey() ([]byte, error) { return s.key(auditKeyName) }

// EnsureAuditKey is like AuditKey, but creates the key if there is none.
func (s *Store) EnsureAuditKey() ([]byte, error) { return s.ensureKey(auditKeyName) }

// ReplaceAuditKey saves and returns a new audit key. Events that were made with
// an earlier key can't be checked without it.
func (s *Store) ReplaceAuditKey() ([]byte, error) {
	if err := s.write(auditKeyName, newKey(), os.Rename); err != nil {
		return nil, fmt.Errorf("replace %s: %w", auditKeyName, err)
	}
	return s.key(auditKeyName)
}

func newKey() core.Secret {
	key := make([]byte, keySize)
	_, _ = rand.Read(key) // never fails
	return core.NewSecret(base64.StdEncoding.EncodeToString(key))
}

func (s *Store) key(name string) ([]byte, error) {
	value, err := s.read(name)
	if err != nil {
		return nil, fmt.Errorf("read the key: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(value.Reveal())
	if err != nil || len(key) != keySize {
		return nil, fmt.Errorf("%w: %s in %s must be %d random bytes in base64", ErrUnusable, name, s.folder, keySize)
	}
	return key, nil
}

// ensureKey returns a key, creating it if there is none.
func (s *Store) ensureKey(name string) ([]byte, error) {
	key, err := s.key(name)
	if !errors.Is(err, ErrNotFound) {
		return key, err
	}
	// Link, unlike Rename, never replaces a key that another process just made.
	err = s.write(name, newKey(), os.Link)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create %s: %w", name, err)
	}
	return s.key(name)
}
