// SPDX-License-Identifier: AGPL-3.0-or-later

package file

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	hashScheme = "pbkdf2-sha256"
	saltLength = 16
	// Low for a real password store. This one only holds made-up students, and
	// a test may set thousands of passwords.
	hashIterations    = 10_000
	maxHashIterations = 10_000_000
)

// hashPassword returns scheme$iterations$salt$key.
func hashPassword(password core.Secret) (string, error) {
	salt := make([]byte, saltLength)
	_, _ = rand.Read(salt) // never fails
	key, err := pbkdf2.Key(sha256.New, password.Reveal(), salt, hashIterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, hashIterations,
		enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// passwordMatches is false for a missing or unreadable hash.
func passwordMatches(hash string, password core.Secret) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1 || iterations > maxHashIterations {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) != sha256.Size {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password.Reveal(), salt, iterations, sha256.Size)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}
