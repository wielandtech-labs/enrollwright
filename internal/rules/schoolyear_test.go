// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestKeptGradYear(t *testing.T) {
	grade := func(name string) core.Grade {
		g, err := core.ParseGrade(name)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	kept := KeptGradYear{Year: 2030, Grade: grade("9"), SchoolYear: 2027}
	for name, tt := range map[string]struct {
		from       KeptGradYear
		grade      core.Grade
		schoolYear int
		settled    bool
		want       KeptGradYear
	}{
		"nothing changed":              {kept, grade("9"), 2027, true, kept},
		"corrected":                    {kept, grade("10"), 2027, true, KeptGradYear{2029, grade("10"), 2027}},
		"corrected down":               {kept, grade("8"), 2027, true, KeptGradYear{2031, grade("8"), 2027}},
		"moved up":                     {kept, grade("10"), 2028, true, KeptGradYear{2030, grade("10"), 2028}},
		"retained":                     {kept, grade("9"), 2028, true, KeptGradYear{2030, grade("9"), 2028}},
		"in the middle of the summer":  {kept, grade("9"), 2028, false, kept},
		"school year not known":        {kept, grade("10"), 0, true, kept},
		"an older school year":         {kept, grade("10"), 2026, true, kept},
		"no grade":                     {kept, core.Grade{}, 2028, true, kept},
		"set by a person, then a year": {KeptGradYear{Year: 2031}, grade("9"), 2028, true, KeptGradYear{2031, grade("9"), 2028}},
	} {
		if got := tt.from.Compare(tt.grade, tt.schoolYear, tt.settled); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tt.want)
		}
	}
}
