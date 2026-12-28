// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// ErrDecrypt means that encrypted data was changed, belongs to someone else or
// was made with another data key.
var ErrDecrypt = errors.New("can't decrypt: the data was changed, belongs to another student or was made with another data key")

const (
	dataKeySize = 32 // AES-256
	// formatV1 is the first byte of encrypted data. A random nonce, the
	// ciphertext and the tag follow it.
	formatV1 = 1
)

// Encrypt encrypts a student's first password with AES-256-GCM. Only Decrypt
// with the same student number can read it. The first call creates the data key.
func (s *Store) Encrypt(password core.Secret, studentNumber string) ([]byte, error) {
	if password.IsZero() || studentNumber == "" {
		return nil, errors.New("encrypt: a password and a student number are required")
	}
	key, err := s.ensureDataKey()
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return aead.Seal([]byte{formatV1}, nil, []byte(password.Reveal()), boundTo(studentNumber)), nil
}

// Decrypt reverses Encrypt. It never creates a data key, so a lost key is an
// error.
func (s *Store) Decrypt(data []byte, studentNumber string) (core.Secret, error) {
	if len(data) == 0 || data[0] != formatV1 {
		return core.Secret{}, ErrDecrypt
	}
	key, err := s.dataKey()
	if err != nil {
		return core.Secret{}, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return core.Secret{}, err
	}
	plain, err := aead.Open(nil, nil, data[1:], boundTo(studentNumber))
	if err != nil {
		return core.Secret{}, ErrDecrypt
	}
	return core.NewSecret(string(plain)), nil
}

// newAEAD returns AES-GCM that puts a random nonce in front of its output.
func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func boundTo(studentNumber string) []byte {
	return []byte("enrollwright first password\x00" + studentNumber)
}

func (s *Store) dataKey() ([]byte, error) {
	value, err := s.read(dataKeyName)
	if err != nil {
		return nil, fmt.Errorf("data key: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(value.Reveal())
	if err != nil || len(key) != dataKeySize {
		return nil, fmt.Errorf("data key: %s in %s must be %d random bytes in base64", dataKeyName, s.folder, dataKeySize)
	}
	return key, nil
}

// ensureDataKey returns the data key, creating it if there is none.
func (s *Store) ensureDataKey() ([]byte, error) {
	key, err := s.dataKey()
	if !errors.Is(err, ErrNotFound) {
		return key, err
	}
	key = make([]byte, dataKeySize)
	_, _ = rand.Read(key) // never fails
	// Link, unlike Rename, never replaces a key that another process just made.
	err = s.write(dataKeyName, core.NewSecret(base64.StdEncoding.EncodeToString(key)), os.Link)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create the data key: %w", err)
	}
	return s.dataKey()
}
