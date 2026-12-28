// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestPathRender(t *testing.T) {
	tests := []struct {
		text, school string
		want         []string // nil for an error
	}{
		{"/Students/{{ .School }}", "300", []string{"Students", "300"}},
		{"/Students/{{ .School }}/All", "A/B", []string{"Students", "A/B", "All"}},
		{"/Students/{{ .School }}", "/", []string{"Students", "/"}},
		{`/Students/{{ .School | replace "/" "-" }}`, "A/B", []string{"Students", "A-B"}},
		{`/Students/{{ .School | replace "-" "/" }}`, "A-B", []string{"Students", "A/B"}},
		{"/Students{{ if .Preferred }}/P{{ else }}/{{ .School }}{{ end }}", "300", []string{"Students", "300"}},
		{"/Students/{{ .Middle }}", "300", nil},
		{"/Students/{{ .School }}", "A\x00B", nil},
		{"/Students/{{ .School }}", "A\nB", nil},
		{"/Students/{{ .School }}", "", nil},
	}
	for _, tt := range tests {
		p, err := ParsePath(tt.text, Scope{})
		if err != nil {
			t.Fatalf("ParsePath(%q): %v", tt.text, err)
		}
		got, err := p.Render(Data{Student: core.Student{School: tt.school}})
		if (err != nil) != (tt.want == nil) || !slices.Equal(got, tt.want) {
			t.Errorf("Render(%q, %q) = %q, %v; want %q", tt.text, tt.school, got, err, tt.want)
		}
	}
}

func TestParsePathRefuses(t *testing.T) {
	for _, text := range []string{"", "/", "Students", "/Students/", "/Students//A", "{{ .School }}", "/{{ .Nope }}"} {
		if _, err := ParsePath(text, Scope{}); err == nil {
			t.Errorf("ParsePath(%q) succeeded", text)
		}
	}
}

func TestUses(t *testing.T) {
	tm, err := Parse(`{{ if .Preferred }}a{{ else }}{{ .Middle | default .Last }}{{ end }}`, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range strings.Fields("Preferred Middle Last") {
		if !tm.Uses(field) {
			t.Errorf("Uses(%s) = false", field)
		}
	}
	if tm.Uses("First") {
		t.Error("Uses(First) = true")
	}
}
