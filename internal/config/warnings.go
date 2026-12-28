// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"regexp"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// Not a part of another word: "mobile" and "adobe" have "ob" in them, too.
var birthDate = regexp.MustCompile(`(?i)birth|(^|[^a-z])(dob|bday)([^a-z]|$)`)

// Warnings returns what is allowed but risky in the settings. It doesn't repeat
// any value.
func (s *Settings) Warnings() []string {
	if s.Password.Initial == PasswordPassphrase {
		return nil
	}
	t, err := tmpl.Parse(s.Password.Initial, tmpl.Scope{Username: true, Extra: s.Source.ExtraNames(), Password: true})
	if err != nil {
		return nil // Load has refused it
	}
	isBirthDate := func(name string) bool {
		return birthDate.MatchString(name) || s.Source.Mapping != nil && birthDate.MatchString(s.Source.Mapping.Extra[name])
	}
	if slices.ContainsFunc(t.ExtraUsed(), func(name string) bool { return !isBirthDate(name) }) {
		return nil
	}
	warning := "password.initial is easy to guess: it uses only things that others can know, such as a student number, name, school or birth date. " +
		"Anyone could sign in as a student who has not signed in yet. \"passphrase\" is safer"
	names := []string{"First", "Middle", "Last", "Preferred", "Username"}
	if slices.Contains(s.Targets, TargetAD) && slices.ContainsFunc(names, t.Uses) {
		warning += ". AD also refuses a password with the student's name or username in it, unless the district turned that rule off"
	}
	return []string{strings.TrimSpace(warning) + "."}
}
