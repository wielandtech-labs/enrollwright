// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
)

const redacted = "[redacted]"

// Secret holds a password. It prints as [redacted] through fmt, encoding/json
// and log/slog. Reveal is the only way to read it.
//
// Don't compare secrets with ==, which compares where they are stored.
type Secret struct {
	// A pointer, because fmt skips the methods below when a Secret is in a
	// private field of another struct. It then prints this field directly,
	// and a pointer shows only an address.
	value *string
}

// NewSecret wraps a password.
func NewSecret(value string) Secret {
	return Secret{value: &value}
}

// Reveal returns the password. Never log, audit or print the result.
func (s Secret) Reveal() string {
	if s.value == nil {
		return ""
	}
	return *s.value
}

// IsZero reports whether there is no password.
func (s Secret) IsZero() bool {
	return s.value == nil || *s.value == ""
}

// String returns [redacted].
func (s Secret) String() string { return redacted }

// Format writes [redacted] for every fmt verb.
func (s Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redacted)
}

// LogValue returns [redacted] for slog.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns [redacted]. encoding/json uses it too.
func (s Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// UnmarshalText always fails. Otherwise a saved [redacted] could be read back
// and set as someone's password.
func (s *Secret) UnmarshalText([]byte) error {
	return errors.New("a secret can't be read from text: use NewSecret")
}
