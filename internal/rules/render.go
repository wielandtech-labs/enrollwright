// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// StudentInput is what RenderStudent works from.
type StudentInput struct {
	Settings *config.Settings
	Student  core.Student
	// SchoolYearEnd is the year the student's grade belongs to, such as 2027.
	// Zero means it is not known.
	SchoolYearEnd int
	// SavedUsernames are the usernames saved for this student.
	SavedUsernames []string
}

// TemplateResult is what one template gives for a student.
type TemplateResult struct {
	Key   string // as in config.Problem, such as groups[0].name
	Value string // never a password; empty if Err is set
	Note  string // what the value means, if that is not plain
	Err   error
}

// StudentResult is what every template gives for a student.
type StudentResult struct {
	Results []TemplateResult // in the order of docs/SPEC.md
	// Username is the one the other templates used, and UsernameKey is the
	// template it came from. The key is empty if the username was already
	// saved. Both are empty if there is no username.
	Username, UsernameKey string
}

// Complete reports whether the student has a username and every other template
// works. A username template may fail if another gives a username.
func (r StudentResult) Complete() bool {
	return r.Username != "" && !slices.ContainsFunc(r.Results, func(t TemplateResult) bool {
		return t.Err != nil && !strings.HasPrefix(t.Key, usernameKey)
	})
}

const usernameKey = "username.templates"

// RenderStudent shows what the templates in the settings give for one student.
// It knows nothing about accounts, so it can't tell whether a username is free.
//
// It fails only if the settings are wrong, or if a template needs a graduation
// year that can't be worked out, as with ErrSchoolYearUnknown.
func RenderStudent(in StudentInput) (StudentResult, error) {
	templates, err := ParseTemplates(in.Settings)
	if err != nil {
		return StudentResult{}, err
	}
	extra := in.Settings.Source.ExtraNames()
	var usernames []*tmpl.Template
	for i, text := range in.Settings.Username.Templates {
		t, err := tmpl.Parse(text, tmpl.Scope{Extra: extra})
		if err != nil {
			return StudentResult{}, fmt.Errorf("%s[%d]: %w", usernameKey, i, err)
		}
		usernames = append(usernames, t)
	}
	var password *tmpl.Template // nil for a passphrase
	if in.Settings.Password.Initial != config.PasswordPassphrase {
		password, err = tmpl.Parse(in.Settings.Password.Initial, tmpl.Scope{Username: true, Extra: extra, Password: true})
		if err != nil {
			return StudentResult{}, fmt.Errorf("password.initial: %w", err)
		}
	}

	student := in.Student
	year, err := GraduationYear(student, in.SchoolYearEnd)
	if err == nil {
		student.GradYear = year
	} else {
		const field = "GradYear"
		all := slices.Concat(templates.Groups, slices.Collect(maps.Values(templates.Fields)), []*tmpl.Template{templates.Email})
		if password != nil {
			all = append(all, password)
		}
		if len(in.SavedUsernames) == 0 {
			// With a saved username, a run doesn't need these. They are still
			// listed, and say what is missing.
			all = append(all, usernames...)
		}
		if templates.OU.Uses(field) || slices.ContainsFunc(all, func(t *tmpl.Template) bool { return t.Uses(field) }) {
			return StudentResult{}, err
		}
	}

	var r StudentResult
	add := func(key, value, note string, err error) {
		if err != nil {
			value, note = "", ""
		}
		r.Results = append(r.Results, TemplateResult{key, value, note, err})
	}

	for i, t := range usernames {
		key := fmt.Sprintf("%s[%d]", usernameKey, i)
		name, err := renderUsername(t, student)
		if err == nil {
			name = withSuffix(name, "")
			if r.Username == "" && len(in.SavedUsernames) == 0 {
				r.Username, r.UsernameKey = name, key
			}
		}
		add(key, name, "", err)
	}
	// Only the student's accounts could show which of several is right.
	if len(in.SavedUsernames) == 1 {
		r.Username = in.SavedUsernames[0]
	}
	data := tmpl.Data{Student: student, Username: r.Username}

	email, err := renderChecked(templates.Email, data, checkEmail)
	add("email", email, "", err)

	if password == nil {
		add("password.initial", core.Secret{}.String(), "a passphrase is generated when the account is created", nil)
	} else {
		secret, err := password.RenderSecret(data)
		add("password.initial", secret.String(), "", err)
	}

	ou, note, err := renderOU(templates.OU, data, in.Settings.Targets)
	add("placement.ou", ou, note, err)

	for i, t := range templates.Groups {
		name, err := renderChecked(t, data, checkText)
		note := ""
		if name == "" {
			note = "blank, so the student is not in this group"
		}
		add(fmt.Sprintf("groups[%d].name", i), name, note, err)
	}
	for _, name := range slices.Sorted(maps.Keys(templates.Fields)) {
		text, err := renderChecked(templates.Fields[name], data, checkText)
		note := ""
		if text == "" {
			note = "blank, so the field is cleared"
		}
		add("fields."+name, text, note, err)
	}
	return r, nil
}

// renderOU returns the path without escaping, but fails if a target can't have
// such an OU. If the district writes to both AD and Entra, a new student gets no
// account in Entra, so a problem there is only a note.
func renderOU(t *tmpl.PathTemplate, data tmpl.Data, targets []config.Target) (ou, note string, err error) {
	names, err := t.Render(data)
	if err != nil {
		return "", "", err
	}
	var problems []string
	for _, target := range targets {
		_, err := Placement(target, names)
		switch {
		case err == nil:
		case target == config.TargetEntra && slices.Contains(targets, config.TargetAD):
			note = fmt.Sprintf("a student with an account in %s would be held back there: %v", target, err)
		default:
			problems = append(problems, fmt.Sprintf("in %s: %v", target, err))
		}
	}
	if len(problems) > 0 {
		return "", "", errors.New(strings.Join(problems, "; "))
	}
	return "/" + strings.Join(names, "/"), note, nil
}
