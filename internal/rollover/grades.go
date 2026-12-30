// SPDX-License-Identifier: AGPL-3.0-or-later

package rollover

import (
	"errors"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

var errGrades = errors.New("give grades such as 6,9-12 or K-2, or all")

// ParseGrades reads a list of grades and ranges, such as "K,6,9-12" or "all". It
// returns them in order.
func ParseGrades(text string) ([]core.Grade, error) {
	if strings.TrimSpace(text) == "all" {
		text = "PK-12"
	}
	var grades []core.Grade
	for part := range strings.SplitSeq(text, ",") {
		first, last, isRange := strings.Cut(strings.TrimSpace(part), "-")
		if !isRange {
			last = first
		}
		from, err1 := core.ParseGrade(first)
		to, err2 := core.ParseGrade(last)
		if err1 != nil || err2 != nil || from.Compare(to) > 0 {
			return nil, errGrades
		}
		for g, ok := from, true; ok && g.Compare(to) <= 0; g, ok = g.Next() {
			grades = append(grades, g)
		}
	}
	slices.SortFunc(grades, core.Grade.Compare)
	return slices.Compact(grades), nil
}

// FormatGrades is the opposite of ParseGrades. It writes every grade on its own.
func FormatGrades(grades []core.Grade) string {
	names := make([]string, len(grades))
	for i, g := range grades {
		names[i] = g.String()
	}
	return strings.Join(names, ",")
}
