// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
	"testing"
)

const entraIDs = `entra:
  tenant: 11111111-2222-3333-4444-555555555555
  client_id: 66666666-7777-8888-9999-000000000000
  administrative_unit: AAAAAAAA-0000-4000-8000-000000000001
`

func TestEntraSettings(t *testing.T) {
	const placement = "placement: {mode: grade, ou: '/Students/{{ .School }}/{{ .Grade }}', managed_ous: [/Students, /Holding]}\n"
	s, err := Parse("test.yaml", []byte(replaceSections("targets: [entra]\n"+placement+entraIDs+
		"  placement_groups: {/Students/High: high, /Students/High/9: high-9}")))
	if err != nil {
		t.Fatal(err)
	}
	if s.Entra.AdministrativeUnit != "aaaaaaaa-0000-4000-8000-000000000001" {
		t.Errorf("administrative unit %q", s.Entra.AdministrativeUnit)
	}
	for path, want := range map[string]string{
		"/Students/High/9":  "/Students/High/9",
		"/students/HIGH/9":  "/Students/High/9",
		"/Students/High/10": "/Students/High",
		"/Students/Low/9":   "/Students",
		"/Holding":          "/Students", // the unit can't tell them apart
		"/Staff/High":       "/Staff/High",
	} {
		names, _ := parseOU(path)
		if got := "/" + strings.Join(s.EntraPlacement(names), "/"); got != want {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
	}
	s.Entra = nil
	if got := s.EntraPlacement([]string{"Students", "High"}); !slices.Equal(got, []string{"Students", "High"}) {
		t.Errorf("without the section: %q", got)
	}
}

func TestEntraProblems(t *testing.T) {
	for name, tt := range map[string]struct{ text, key, want string }{
		"no section":       {"targets: [entra]", "entra", "required but missing"},
		"not a target":     {"targets: [google]\n" + entraIDs, "entra", "not listed under targets"},
		"personal tenant":  {"targets: [entra]\n" + strings.Replace(entraIDs, "11111111-2222-3333-4444-555555555555", personalTenant, 1), "entra.tenant", "tenant ID"},
		"no unit":          {"targets: [entra]\n" + entraIDs[:strings.Index(entraIDs, "  administrative_unit")], "entra.administrative_unit", "required"},
		"name of a unit":   {"targets: [entra]\n" + strings.Replace(entraIDs, "AAAAAAAA-0000-4000-8000-000000000001", "Students", 1), "entra.administrative_unit", "object ID"},
		"outside":          {"targets: [entra]\n" + entraIDs + "  placement_groups: {/Staff: a}", `entra.placement_groups."/Staff"`, "managed_ous"},
		"template path":    {"targets: [entra]\n" + entraIDs + "  placement_groups: {'/Students/{{ .School }}': a}", `entra.placement_groups."/Students/{{ .School }}"`, "can't be a template"},
		"template group":   {"targets: [entra]\n" + entraIDs + "  placement_groups: {/Students/A: '{{ .School }}'}", `entra.placement_groups."/Students/A"`, "can't be a template"},
		"same OU":          {"targets: [entra]\n" + entraIDs + "  placement_groups: {/Students/A: a, /students/a: b}", `entra.placement_groups."/students/a"`, "listed twice"},
		"same group":       {"targets: [entra]\n" + entraIDs + "  placement_groups: {/Students/A: a, /Students/B: A}", `entra.placement_groups."/Students/B"`, "same group"},
		"group in groups":  {"targets: [entra]\ngroups: [{name: a}]\n" + entraIDs + "  placement_groups: {/Students/A: a}", `entra.placement_groups."/Students/A"`, "groups[0]"},
		"private key here": {"targets: [entra]\n" + entraIDs + "  private_key: x", "entra.private_key", "credentials are not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("test.yaml", []byte(replaceSections(tt.text)))
			problems, ok := err.(Problems)
			if !ok || len(problems) != 1 || problems[0].Key != tt.key || !strings.Contains(problems[0].Message, tt.want) {
				t.Errorf("got %v, want one problem for %s with %q", err, tt.key, tt.want)
			}
		})
	}

	// A file that stands in for Entra needs no tenant.
	if _, err := Parse("test.yaml", []byte(replaceSections("targets: [entra]\nfile_targets: {entra: a.csv}"))); err != nil {
		t.Error(err)
	}
}
