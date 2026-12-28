// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// ErrDecrypt means that encrypted data was changed, belongs to someone else or
// was made with another data key.
var ErrDecrypt = errors.New("can't decrypt: the data was changed, belongs to another student or was made with another data key")

const (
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
	key, err := s.ensureKey(dataKeyName)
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
	key, err := s.key(dataKeyName)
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
