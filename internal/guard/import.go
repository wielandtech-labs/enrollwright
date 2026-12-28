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

// The limit on students who left has this minimum: 2 never trip it, 3 can. In a
// small district, one student is already a large share.
const minLeft = 2

// Drop says how the active students change with an import.
type Drop struct {
	Before, After int // active students
	// Graduates is how many of the active students in grade 12 are now inactive
	// with the exit reason "graduated".
	Graduates int
	// Counted is how many students count toward the limit on the total. New
	// students make up for students who left.
	Counted int
	// Left is how many students count toward the limit on students who left. New
	// students make no difference to it. It leaves out Graduates.
	Left int
	// TooMany means the import must be rejected unless a person accepts it,
	// because it is over at least one of the two limits.
	TooMany bool

	overTotal, overLeft bool
	percent             string // of both limits
}

// CheckImport compares an export with the students of the latest import, of any
// status. Without a latest import, nothing can drop.
//
// There are two limits with the same percentage. One is on the drop in the total.
// The other is on the students who left, because an export that swaps many
// students for others, such as one with the wrong student numbers, can keep the
// total the same.
//
// If it is the time of year for graduation, graduates count toward neither,
// because a whole grade leaves on one day. In the total, new students make up for
// graduates first. Only new students beyond that number make up for other losses.
func CheckImport(latest, export []core.Student, maxDropPercent float64, graduation bool) (Drop, error) {
	total, err := newLimit(maxDropPercent, 0)
	if err != nil {
		return Drop{}, fmt.Errorf("check the import: %w", err)
	}
	left := limit{maxDropPercent, minLeft}
	d := Drop{percent: total.String()}
	now := make(map[string]core.Student, len(export))
	for _, s := range export {
		now[s.StudentNumber] = s
		if s.Status == core.StatusActive {
			d.After++
		}
	}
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
			d.Left++
		}
	}
	d.Counted = max(0, min(d.Before-d.After, d.Left))
	d.overTotal = total.over(d.Counted, d.Before)
	d.overLeft = left.over(d.Left, d.Before)
	d.TooMany = d.overTotal || d.overLeft
	return d, nil
}

// String describes the drop and every limit it is over, without naming a student.
func (d Drop) String() string {
	text := fmt.Sprintf("active students would go from %d to %d", d.Before, d.After)
	if d.Graduates > 0 {
		text += fmt.Sprintf(", and %d of those who left graduated", d.Graduates)
	}
	if d.overTotal {
		text += fmt.Sprintf(". %d count toward the limit on the total, which is %s%% of %d", d.Counted, d.percent, d.Before)
	}
	if d.overLeft {
		text += fmt.Sprintf(". %d count toward the limit on students who left, which is %s%% of %d", d.Left, d.percent, d.Before)
	}
	return text
}
