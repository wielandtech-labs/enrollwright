// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"errors"
	"maps"
	"strings"
	"text/template"
	"unicode"
)

// PathTemplate is a template for an OU path, such as
// /Students/{{ .School }}/Grade {{ .Grade }}. Only the slashes written between
// the {{ }} pairs separate OUs. One that comes out of a pair, such as in a
// school's name, is part of the OU's name.
type PathTemplate struct {
	t *Template
}

// heldSlash stands for a slash inside a value until the path has been split.
// Values can't contain it, because pathValue refuses control characters.
const heldSlash = "\x00"

var pathFunctions = func() template.FuncMap {
	funcs := maps.Clone(functions)
	funcs[outputFunc] = pathValue
	return funcs
}()

func pathValue(v any) (string, error) {
	s, err := textOf(v)
	if err != nil {
		return "", err
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return "", renderError("a value has a control character in it")
	}
	return strings.ReplaceAll(s, "/", heldSlash), nil
}

// ParsePath is Parse for an OU path.
func ParsePath(text string, scope Scope) (*PathTemplate, error) {
	c := newChecker(scope)
	c.path = true
	t, err := parseWith(text, c, scope, pathFunctions)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(text, "/") || strings.HasSuffix(text, "/") {
		return nil, errors.New("an OU path must start with a slash and not end with one, such as /Students/{{ .School }}")
	}
	return &PathTemplate{t}, nil
}

// Uses is Template.Uses.
func (p *PathTemplate) Uses(field string) bool { return p.t.Uses(field) }

// Render returns the name of each OU for one student, from the top down. The
// names are not escaped for any directory. An OU without a name is an error.
func (p *PathTemplate) Render(d Data) ([]string, error) {
	s, err := p.t.Render(d)
	if err != nil {
		return nil, err
	}
	names := strings.Split(strings.TrimPrefix(s, "/"), "/")
	for i, name := range names {
		names[i] = strings.ReplaceAll(name, heldSlash, "/")
		if strings.TrimSpace(name) == "" {
			return nil, renderError("an OU in the path has no name")
		}
	}
	return names, nil
}
