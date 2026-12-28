// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// fieldNames are the fields every template may use. Username and Extra have
// rules of their own.
var fieldNames = map[string]bool{
	"First": true, "Middle": true, "Last": true, "Preferred": true,
	"Grade": true, "GradYear": true, "School": true, "StudentNumber": true,
}

// value is a field's value. Using one that is missing is an error, except in
// if and default.
type value struct {
	text    string
	field   string // for the error message
	missing bool
	used    map[string]string // where to note the field once its text is used
}

// fields builds the data that text/template sees. If used is not nil, the name
// fields that end up in the result are noted there with their text.
func (t *Template) fields(d Data, used map[string]string) map[string]any {
	s := d.Student
	gradYear := ""
	if s.GradYear > 0 {
		gradYear = strconv.Itoa(s.GradYear)
	}
	extra := make(map[string]value, len(t.extra))
	for _, name := range t.extra {
		text, ok := s.Extra[name]
		v := optional("Extra."+name, text)
		v.missing = !ok
		extra[name] = v
	}
	name := func(v value) value {
		v.used = used
		return v
	}
	return map[string]any{
		"First":         name(required("First", s.First)),
		"Middle":        optional("Middle", s.Middle),
		"Last":          name(required("Last", s.Last)),
		"Preferred":     name(optional("Preferred", s.Preferred)),
		"Grade":         required("Grade", s.Grade.String()),
		"GradYear":      required("GradYear", gradYear),
		"School":        required("School", s.School),
		"StudentNumber": required("StudentNumber", s.StudentNumber),
		"Username":      required("Username", d.Username),
		"Extra":         extra,
	}
}

func required(field, text string) value {
	v := optional(field, text)
	v.missing = v.text == ""
	return v
}

// optional treats spaces alone as blank. It also composes accents, so that
// "é" is one character however the export spelled it.
func optional(field, text string) value {
	if strings.TrimSpace(text) == "" {
		text = ""
	}
	return value{text: norm.NFC.String(text), field: field}
}
