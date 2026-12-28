// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// ExitGraduated is the exit reason of every graduate, whatever the SIS calls it.
const ExitGraduated = "graduated"

// Only students in this grade can graduate.
var lastGrade = func() core.Grade {
	grade, err := core.ParseGrade("12")
	if err != nil {
		panic(err) // can't happen
	}
	return grade
}()

// Drop says how the number of active students changes with an import.
type Drop struct {
	Before, After int // active students
	// Graduates is how many of the active students in grade 12 are now inactive
	// with the exit reason "graduated".
	Graduates int
	// Counted is how many students count toward the limit.
	Counted int
	// TooMany means the import must be rejected unless a person accepts it.
	TooMany bool

	limit limit
}

// CheckImport compares an export with the students of the latest import, of any
// status. Without a latest import, nothing can drop.
//
// If it is the time of year for graduation, graduates don't count, because a
// whole grade leaves on one day. New students make up for graduates first. Only
// new students beyond that number make up for other losses.
func CheckImport(latest, export []core.Student, maxDropPercent float64, graduation bool) (Drop, error) {
	l, err := newLimit(maxDropPercent, 0)
	if err != nil {
		return Drop{}, fmt.Errorf("check the import: %w", err)
	}
	d := Drop{limit: l}
	now := make(map[string]core.Student, len(export))
	for _, s := range export {
		now[s.StudentNumber] = s
		if s.Status == core.StatusActive {
			d.After++
		}
	}
	left := 0
	for _, s := range latest {
		if s.Status != core.StatusActive {
			continue
		}
		d.Before++
		switch today := now[s.StudentNumber]; {
		case today.Status == core.StatusActive:
		case graduation && today.Status == core.StatusInactive && today.ExitReason == ExitGraduated && s.Grade == lastGrade:
			d.Graduates++
		default:
			left++
		}
	}
	d.Counted = max(0, min(d.Before-d.After, left))
	d.TooMany = l.over(d.Counted, d.Before)
	return d, nil
}

// String describes the drop without naming a student.
func (d Drop) String() string {
	text := fmt.Sprintf("active students would go from %d to %d", d.Before, d.After)
	if d.Graduates > 0 {
		text += fmt.Sprintf(", and %d of those who left graduated", d.Graduates)
	}
	if d.TooMany {
		text += fmt.Sprintf(". %d count toward the limit, which is %s%% of %d", d.Counted, d.limit, d.Before)
	}
	return text
}
