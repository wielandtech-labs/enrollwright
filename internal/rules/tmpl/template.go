// SPDX-License-Identifier: AGPL-3.0-or-later

// Package tmpl renders the short templates in a district's settings, such as
// usernames, emails and OUs.
//
// It uses text/template, but accepts only a fixed set of fields and functions.
// Parse checks the whole template, including branches that a given student
// would never reach, so a mistake is found when the settings load. Rendering
// can then fail only because of the student's data.
//
// Errors never include student data or the template's fixed text, which may be
// part of a password.
package tmpl

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/template"
	"text/template/parse"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// MaxOutput is the most characters that a template, or any function in it, may
// produce. Longer output is an error. It is never cut short, because a
// shortened OU or email would be a different, valid-looking one.
const MaxOutput = 1024

// Scope says which fields a template may use beyond the ones every student
// record has.
type Scope struct {
	// Username allows .Username. Leave it false for username templates.
	Username bool
	// Extra lists the names allowed after .Extra, as in .Extra.homeroom.
	Extra []string
	// Password refuses a template that could give students a fixed password,
	// such as {{ "word" }} or {{ .Middle | default "word" }}.
	Password bool
}

// Data is what a template is rendered from.
type Data struct {
	Student  core.Student
	Username string // empty until the student has one
}

// Template is a checked template. It is safe for concurrent use.
type Template struct {
	tmpl      *template.Template
	extra     []string
	used      map[string]bool
	usedExtra map[string]bool
}

// Uses reports whether a field, such as "GradYear", is anywhere in the
// template, including after if.
func (t *Template) Uses(field string) bool { return t.used[field] }

// ExtraUsed returns the names after .Extra anywhere in the template, sorted.
func (t *Template) ExtraUsed() []string { return slices.Sorted(maps.Keys(t.usedExtra)) }

// Parse checks a template and prepares it for use. If there are several
// problems it reports them all, joined with errors.Join.
func Parse(text string, scope Scope) (*Template, error) {
	return parseWith(text, newChecker(scope), scope, functions)
}

func parseWith(text string, c *checker, scope Scope, funcs template.FuncMap) (*Template, error) {
	const name = "template"
	tree := parse.New(name)
	tree.Mode = parse.SkipFuncCheck // the checker reports unknown functions
	trees := map[string]*parse.Tree{}
	if _, err := tree.Parse(text, "", "", trees); err != nil {
		return nil, syntaxError(err)
	}
	if len(trees) != 1 || trees[name] != tree {
		return nil, errors.New("define and block are not allowed")
	}

	c.list(tree.Root)
	if len(c.problems) > 0 {
		return nil, errors.Join(c.problems...)
	}
	if scope.Password && listVariety(tree.Root) != varies {
		return nil, errors.New("a password template must always include a field that every student has, such as .StudentNumber, so that no password is fixed text")
	}

	t, err := template.New(name).Funcs(funcs).AddParseTree(name, tree)
	if err != nil {
		return nil, syntaxError(err)
	}
	return &Template{tmpl: t, extra: append([]string(nil), scope.Extra...), used: c.used, usedExtra: c.usedExtra}, nil
}

// syntaxError keeps the reason text/template gives, unless it quotes the
// template.
func syntaxError(err error) error {
	const general = "the template is not valid: check the {{ }} pairs, quotes and brackets"
	reason := err.Error()
	// The message starts with "template: template:LINE: ".
	if parts := strings.SplitN(reason, ": ", 3); len(parts) == 3 {
		reason = parts[2]
	}
	if strings.ContainsAny(reason, "\"'`<") {
		return errors.New(general)
	}
	return fmt.Errorf("%s (%s)", general, reason)
}

// Render fills in the template for one student. It fails if the template uses
// a value the student does not have, other than a middle or preferred name,
// which may be blank.
func (t *Template) Render(d Data) (string, error) {
	return t.render(d, nil)
}

func (t *Template) render(d Data, used map[string]string) (string, error) {
	var out limitedBuilder
	if err := t.tmpl.Execute(&out, t.fields(d, used)); err != nil {
		var known renderError
		if errors.As(err, &known) {
			return "", known
		}
		// Not expected after Parse. The original may quote the template.
		return "", errors.New("the template could not be rendered")
	}
	return out.String(), nil
}

// RenderSecret is Render for password templates. An empty password is an error.
func (t *Template) RenderSecret(d Data) (core.Secret, error) {
	s, err := t.Render(d)
	if err != nil {
		return core.Secret{}, err
	}
	if s == "" {
		return core.Secret{}, renderError("the password is empty")
	}
	return core.NewSecret(s), nil
}

// RenderUsername is Render for username templates. It also fails if the template
// uses a first, last or preferred name that has no letter from a to z and no
// digit. Without this check, slug would leave such a name out, and a student
// could get a username such as 30.
func (t *Template) RenderUsername(d Data) (string, error) {
	used := map[string]string{}
	s, err := t.render(d, used)
	if err != nil {
		return "", err
	}
	for _, field := range []string{"First", "Last", "Preferred"} {
		if name := used[field]; name != "" && slug(name) == "" {
			return "", renderError("." + field + " has no letter from a to z and no digit")
		}
	}
	return s, nil
}

// renderError is an error whose text is safe to show.
type renderError string

func (e renderError) Error() string { return string(e) }

const errTooLong = renderError("the result is longer than 1,024 characters")

// limitedBuilder collects output and fails once there is too much of it.
type limitedBuilder struct {
	strings.Builder
	count int
}

func (b *limitedBuilder) Write(p []byte) (int, error) {
	b.count += len([]rune(string(p)))
	if b.count > MaxOutput {
		return 0, errTooLong
	}
	return b.Builder.Write(p)
}
