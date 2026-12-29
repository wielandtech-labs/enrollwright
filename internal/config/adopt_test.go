// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"strings"
	"testing"
)

func TestStudentNumberFrom(t *testing.T) {
	const all = "allow_ad_and_entra: true\ntargets: [active_directory, entra, google]\n" + entraIDs + "adopt:\n  student_number_from: "
	s, err := Parse("test.yaml", []byte(replaceSections(all+"{active_directory: employeeNumber, entra: extensionAttribute15, google: employee_id}")))
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[Target]NumberField{TargetAD: "employeeNumber", TargetEntra: "extensionAttribute15", TargetGoogle: "employee_id"}); !maps.Equal(s.NumberFields, want) {
		t.Errorf("got %v", s.NumberFields)
	}
	for name, tt := range map[string]struct{ text, key, want string }{
		"any attribute":     {all + "{active_directory: description}", "adopt.student_number_from.active_directory", "extensionAttribute15"},
		"no such number":    {all + "{entra: extensionAttribute16}", "adopt.student_number_from.entra", "one of: username, extensionAttribute1"},
		"of another target": {all + "{google: employeeNumber}", "adopt.student_number_from.google", "one of: username, employee_id"},
		"not a target":      {"targets: [google]\nadopt: {student_number_from: {entra: username}}", "adopt.student_number_from.entra", "not listed under targets"},
		"a file": {"targets: [google]\nfile_targets: {google: g.csv}\nadopt: {student_number_from: {google: employee_id}}",
			"adopt.student_number_from.google", "one of: username"},
	} {
		t.Run(name, func(t *testing.T) {
			problems := problemsOf(t, replaceSections(tt.text))
			if len(problems) != 1 || problems[0].Key != tt.key || !strings.Contains(problems[0].Message, tt.want) {
				t.Errorf("got %v", problems)
			}
		})
	}
}
