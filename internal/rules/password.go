// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// PasswordTemplate returns the template for first passwords, or nil if the
// settings ask for a passphrase.
func PasswordTemplate(settings *config.Settings) (*tmpl.Template, error) {
	if settings.Password.Initial == config.PasswordPassphrase {
		return nil, nil
	}
	t, err := tmpl.Parse(settings.Password.Initial, tmpl.Scope{Username: true, Extra: settings.Source.ExtraNames(), Password: true})
	if err != nil {
		return nil, fmt.Errorf("password.initial: %w", err)
	}
	return t, nil
}

// InitialPassword renders a password template, and fails if a target would not
// accept the result. The error doesn't repeat it.
func InitialPassword(t *tmpl.Template, data tmpl.Data, minLength int) (core.Secret, error) {
	password, err := t.RenderSecret(data)
	if err != nil {
		return core.Secret{}, err
	}
	text := password.Reveal()
	switch {
	case strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }):
		return core.Secret{}, errors.New("the password has a character that is not plain ASCII, which Google refuses")
	case strings.TrimSpace(text) != text:
		return core.Secret{}, errors.New("the password starts or ends with a space")
	case len(text) < minLength:
		return core.Secret{}, fmt.Errorf("the password is shorter than password.min_length, which is %d", minLength)
	case len(text) > config.MaxPasswordLength:
		return core.Secret{}, fmt.Errorf("the password is longer than %d characters, the most that Google allows", config.MaxPasswordLength)
	}
	return password, nil
}

// MustChangePassword reports whether a student in this grade has to choose a new
// password at the first sign-in to a target. Only one target asks for it: AD, or
// else Entra, or else Google. A change that Google forced would never reach the
// others.
func MustChangePassword(settings *config.Settings, target config.Target, grade core.Grade) bool {
	from := settings.Password.ForceChangeFromGrade
	if !from.Valid() || !grade.Valid() || grade.Compare(from) < 0 {
		return false
	}
	for _, first := range []config.Target{config.TargetAD, config.TargetEntra, config.TargetGoogle} {
		if slices.Contains(settings.Targets, first) {
			return target == first
		}
	}
	return false
}

// MustChangeAfterReset is MustChangePassword for a password that staff reset. In a
// district with Entra and Google, nobody is asked for a new one: a change in Entra
// doesn't reach Google, and the two passwords would differ again.
func MustChangeAfterReset(settings *config.Settings, target config.Target, grade core.Grade) bool {
	has := func(t config.Target) bool { return slices.Contains(settings.Targets, t) }
	if has(config.TargetEntra) && has(config.TargetGoogle) && !has(config.TargetAD) {
		return false
	}
	return MustChangePassword(settings, target, grade)
}
