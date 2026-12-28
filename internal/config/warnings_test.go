// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

func TestWarnings(t *testing.T) {
	for template, want := range map[string]string{
		"passphrase":                                "",
		"Go-{{ .StudentNumber }}":                   "easy to guess",
		"{{ .First }}.{{ .Last }}":                  "AD also refuses",
		"{{ .Username }}2027":                       "AD also refuses",
		"{{ .StudentNumber }}-{{ .School }}":        "easy to guess",
		"{{ .Extra.dob }}-{{ .StudentNumber }}":     "easy to guess",
		"{{ .Extra.start }}-{{ .StudentNumber }}":   "easy to guess", // the column is a birth date
		"{{ .Extra.locker }}-{{ .StudentNumber }}":  "",
		"{{ .Extra.mobile }}-{{ .Last | initial }}": "",
	} {
		settings, err := Parse(file, []byte(`district: {timezone: UTC}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
  extra: {dob: g, start: Birth Date, locker: h, mobile: i}
targets: [active_directory]
username: {templates: ['{{ .StudentNumber }}']}
email: '{{ .Username }}@example.org'
password: {initial: '`+template+`'}
placement: {mode: grade, ou: /Students, managed_ous: [/Students]}
`))
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(settings.Warnings(), "\n")
		if (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", template, got, want)
		}
		if want == "easy to guess" && strings.Contains(got, "AD also") {
			t.Errorf("%s: a warning about AD: %q", template, got)
		}
	}
}
