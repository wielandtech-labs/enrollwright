// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"encoding"
	"reflect"
	"strings"
	"testing"
	"time"
)

const hashSettings = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [google]
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}', managed_ous: [/Students]}
password: {force_change_from_grade: 3}
google: {customer_id: C0test}
`

func hashOf(t *testing.T, text string) string {
	t.Helper()
	s, err := Parse("test.yaml", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	hash, err := s.Hash()
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestHash(t *testing.T) {
	want := hashOf(t, hashSettings)
	if hashOf(t, "# a comment\n"+strings.Replace(hashSettings, "targets: [google]", "targets:\n  - google", 1)) != want {
		t.Error("another layout gives another hash")
	}
	for _, change := range [][2]string{
		{"America/Detroit", "America/Chicago"},
		{"force_change_from_grade: 3", "force_change_from_grade: 4"},
		{"file: a.csv", "file: b.csv"},
		{"C0test", "C0other"},
		{"[/Students]", "[/Students, /Other]"},
		{"s{{ .StudentNumber }}", "t{{ .StudentNumber }}"},
		{"targets: [google]", "targets: [google]\nlimits: {max_disable_percent: 3}"},
		{"targets: [google]", "targets: [google]\nrollover: {closes: 08-30}"},
		{"targets: [google]", "targets: [google]\nlifecycle: {graduates_from: 05-02}"},
		{"targets: [google]", "targets: [google]\nlifecycle: {holding_ou: /Students/Off}"},
		{"targets: [google]", "targets: [google]\nadopt: {student_number_from: {google: employee_id}}"},
		{"targets: [google]", "targets: [google]\nfile_targets: {google: g.csv}"},
		{"targets: [google]", "targets: [google, entra]\n" + strings.TrimSpace(entraIDs)},
		{"targets: [google]", "targets: [active_directory]"},
	} {
		if hashOf(t, strings.Replace(hashSettings, change[0], change[1], 1)) == want {
			t.Errorf("%q instead of %q gives the same hash", change[1], change[0])
		}
	}

	reached := strings.Replace(hashSettings, "targets: [google]",
		"targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org}", 1)
	if hashOf(t, reached) == hashOf(t, strings.Replace(reached, "domain: ad.", "domain: ad2.", 1)) {
		t.Error("another domain gives the same hash")
	}

	s, err := Parse("test.yaml", []byte(hashSettings))
	if err != nil {
		t.Fatal(err)
	}
	s.Dashboard = &Dashboard{}
	if got, err := s.Hash(); err != nil || got != want {
		t.Errorf("the dashboard section counts (%v)", err)
	}
}

// A private field is left out of JSON, so a change to it would go unnoticed.
func TestHashCoversEveryField(t *testing.T) {
	seen := map[reflect.Type]bool{reflect.TypeFor[time.Location](): true, reflect.TypeFor[Dashboard](): true}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		if typ.Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
			return
		}
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(typ.Elem())
		case reflect.Map:
			walk(typ.Key())
			walk(typ.Elem())
		case reflect.Struct:
			for field := range typ.Fields() {
				if !field.IsExported() || field.Tag.Get("json") == "-" {
					t.Errorf("%s.%s is not in the hash", typ, field.Name)
				}
				walk(field.Type)
			}
		}
	}
	walk(reflect.TypeFor[Settings]())
}
