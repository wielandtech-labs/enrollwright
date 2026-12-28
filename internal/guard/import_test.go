// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
)

func grade(t *testing.T, s string) core.Grade {
	t.Helper()
	g, err := core.ParseGrade(s)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// actives returns n active students in grade 5, numbered from first.
func actives(t *testing.T, first, n int) []core.Student {
	t.Helper()
	list := make([]core.Student, n)
	for i := range list {
		list[i] = core.Student{StudentNumber: fmt.Sprintf("%05d", first+i), Status: core.StatusActive, Grade: grade(t, "5")}
	}
	return list
}

func checkImport(t *testing.T, latest, export []core.Student, percent float64) Drop {
	t.Helper()
	d, err := CheckImport(latest, export, percent, true)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestImportLimit(t *testing.T) {
	for _, tt := range []struct {
		before, after int
		percent       float64
		tooMany       bool
	}{
		{1000, 951, 5, false},
		{1000, 950, 5, false}, // exactly at the limit
		{1000, 949, 5, true},
		{2000, 1914, 4.35, false},
		{2000, 1913, 4.35, false}, // floating point makes this 86.99999999999999
		{2000, 1912, 4.35, true},
		{20, 19, 5, false},
		{20, 18, 5, true},
		{19, 18, 5, true}, // there is no minimum for a small district
		{1, 0, 25, true},
		{100, 100, 0, false},
		{100, 99, 0, true},
		{100, 0, 5, true},
		{100, 300, 5, false},
		{0, 0, 5, false}, // the first import, or none active before
		{0, 100, 0, false},
	} {
		d := checkImport(t, actives(t, 0, tt.before), actives(t, 0, tt.after), tt.percent)
		if d.TooMany != tt.tooMany || d.Before != tt.before || d.After != tt.after || d.Counted != max(0, tt.before-tt.after) {
			t.Errorf("from %d to %d at %v%%: %+v, want TooMany %v", tt.before, tt.after, tt.percent, d, tt.tooMany)
		}
	}
}

// The limit on students who left, with a total that never drops.
func TestImportLimitOnStudentsWhoLeft(t *testing.T) {
	for _, tt := range []struct {
		before, left int
		percent      float64
		tooMany      bool
	}{
		{1000, 49, 5, false},
		{1000, 50, 5, false}, // exactly at the limit
		{1000, 51, 5, true},
		{2000, 87, 4.35, false}, // floating point makes this 86.99999999999999
		{2000, 88, 4.35, true},
		{10, 1, 5, false}, // over the percentage, but not the minimum
		{10, 2, 5, false},
		{10, 3, 5, true},
		{59, 3, 5, true}, // over the minimum, on both sides of the percentage
		{60, 3, 5, false},
		{100, 2, 0, false},
		{100, 3, 0, true},
		{2, 2, 5, false},
		{1000, 500, 25, true},
		{1000, 1000, 5, true}, // every number is different
		{0, 0, 5, false},      // the first import, or none active before
	} {
		for _, more := range []int{0, 7} { // the total stays the same, or grows
			export := append(actives(t, tt.left, tt.before-tt.left), actives(t, 50_000, tt.left+more)...)
			d := checkImport(t, actives(t, 0, tt.before), export, tt.percent)
			if d.TooMany != tt.tooMany || d.Left != tt.left || d.Counted != 0 || d.After != tt.before+more {
				t.Errorf("%d of %d left at %v%%, %d more joined: %+v, want TooMany %v", tt.left, tt.before, tt.percent, more, d, tt.tooMany)
			}
		}
	}
}

func TestLimitsOutOfRangeAreErrors(t *testing.T) {
	for _, percent := range []float64{-1, 25.01, 100, math.Inf(1), math.NaN()} {
		if _, err := CheckImport(nil, nil, percent, true); err == nil {
			t.Errorf("%v%% was accepted for an import", percent)
		}
		in := input(t, 1)
		in.MaxDisablePercent = percent
		if _, err := Check(in); err == nil {
			t.Errorf("%v%% was accepted for a plan", percent)
		}
	}
}

// A student counts as gone if they are missing or have any other status.
func TestImportCountsEveryWayOfLeaving(t *testing.T) {
	latest, export := actives(t, 0, 10), actives(t, 0, 9)
	export[0].Status = core.StatusInactive
	export[1].Status = core.StatusPreEnrolled
	if d := checkImport(t, latest, export, 25); d.Counted != 3 || !d.TooMany {
		t.Errorf("%+v, want 3 counted", d)
	}
	// Students who were not active before make no difference.
	latest[5].Status = core.StatusInactive
	if d := checkImport(t, latest, export[:5], 25); d.Before != 9 || d.Counted != 6 {
		t.Errorf("%+v, want 6 of 9", d)
	}
}

func TestGraduatesDoNotCount(t *testing.T) {
	// 100 students, of whom the first 10 are seniors.
	latest := actives(t, 0, 100)
	for i := range 10 {
		latest[i].Grade = grade(t, "12")
	}
	graduate := func(list []core.Student, n int) []core.Student {
		for i := range n {
			list[i].Status, list[i].ExitReason, list[i].Grade = core.StatusInactive, "graduated", grade(t, "12")
		}
		return list
	}
	for _, tt := range []struct {
		name    string
		export  []core.Student
		counted int
		left    int
		tooMany bool
	}{
		{"the class graduates", graduate(actives(t, 0, 100), 10), 0, 0, false},
		{"and 5 others are missing", graduate(actives(t, 0, 95), 10), 5, 5, false},
		{"and 6 others are missing", graduate(actives(t, 0, 94), 10), 6, 6, true},
		// New students make up for the graduates, so they can't hide the others.
		{"and 6 are missing but 9 are new", append(graduate(actives(t, 0, 94), 10), actives(t, 500, 9)...), 6, 6, true},
		// Enough new students make up for the others in the total, but the others
		// still left.
		{"and 6 are missing but 11 are new", append(graduate(actives(t, 0, 94), 10), actives(t, 500, 11)...), 5, 6, true},
		{"and 5 are missing but 15 are new", append(graduate(actives(t, 0, 95), 10), actives(t, 500, 15)...), 0, 5, false},
		{"and 40 are missing but 10 are new", append(graduate(actives(t, 0, 60), 10), actives(t, 500, 10)...), 40, 40, true},
		// Only seniors can graduate.
		{"20 students are marked as graduates", graduate(actives(t, 0, 100), 20), 10, 10, true},
		{"the class is missing", actives(t, 10, 90), 10, 10, true},
	} {
		d := checkImport(t, latest, tt.export, 5)
		if d.Counted != tt.counted || d.Left != tt.left || d.TooMany != tt.tooMany {
			t.Errorf("%s: %+v, want %d counted, %d left, TooMany %v", tt.name, d, tt.counted, tt.left, tt.tooMany)
		}
	}

	if d, err := CheckImport(latest, graduate(actives(t, 0, 100), 10), 5, false); err != nil || !d.TooMany || d.Counted != 10 {
		t.Errorf("a class that graduates at another time of year: %+v, %v", d, err)
	}

	transferred := graduate(actives(t, 0, 100), 10)
	for i := range 10 {
		transferred[i].ExitReason = "transferred"
	}
	if d := checkImport(t, latest, transferred, 5); !d.TooMany {
		t.Errorf("seniors who left for another reason don't count: %+v", d)
	}
}

func TestDropText(t *testing.T) {
	const total, left = " count toward the limit on the total, which is 2.5% of 10", " count toward the limit on students who left, which is 2.5% of 10"
	swapped := append(actives(t, 3, 7), actives(t, 500, 3)...)
	for _, tt := range []struct {
		export []core.Student
		want   string
	}{
		{actives(t, 0, 10), "active students would go from 10 to 10"},
		{actives(t, 0, 9), "active students would go from 10 to 9. 1" + total},
		{swapped, "active students would go from 10 to 10. 3" + left},
		{actives(t, 0, 4), "active students would go from 10 to 4. 6" + total + ". 6" + left},
	} {
		if got := checkImport(t, actives(t, 0, 10), tt.export, 2.5).String(); got != tt.want {
			t.Errorf("got  %q\nwant %q", got, tt.want)
		}
	}
}

// A normal year never trips a limit, not even when a class graduates. The same
// year with one broken export always does, also if the total stays the same.
func TestYearOfImports(t *testing.T) {
	for _, size := range []int{devdata.MinStudents, 2000} {
		timeline, err := devdata.Timeline(size, 3)
		if err != nil {
			t.Fatal(err)
		}
		var latest []core.Student
		for day, students := range timeline {
			if d := checkImport(t, latest, students, 5); d.TooMany {
				t.Errorf("%d students, %s: %s", size, day.Format(time.DateOnly), d)
			}
			var half []core.Student
			for i := 0; i < len(students); i += 2 {
				half = append(half, students[i])
			}
			if d := checkImport(t, students, half, 25); !d.TooMany || !strings.Contains(d.String(), "count toward the limit") {
				t.Errorf("%d students, %s: half are missing, but the import is within the limit: %s", size, day.Format(time.DateOnly), d)
			}
			swapped := slices.Clone(students)
			for i := 0; i < len(swapped); i += 2 {
				swapped[i].StudentNumber = "other-" + swapped[i].StudentNumber
			}
			if d := checkImport(t, students, swapped, 25); !d.TooMany || d.Counted != 0 || !strings.Contains(d.String(), "students who left") {
				t.Errorf("%d students, %s: half are swapped, but the import is within the limit: %s", size, day.Format(time.DateOnly), d)
			}
			latest = students
		}
	}
}

// Chance decides who leaves on which day, so a small district needs many tries.
func TestManyYearsOfImports(t *testing.T) {
	for size, seeds := range map[int]uint64{devdata.MinStudents: 60, 100: 40, 500: 15, 5000: 1} {
		for seed := range seeds {
			timeline, err := devdata.Timeline(size, seed)
			if err != nil {
				t.Fatal(err)
			}
			var latest []core.Student
			for day, students := range timeline {
				if d := checkImport(t, latest, students, 5); d.TooMany {
					t.Errorf("%d students, seed %d, %s: %s", size, seed, day.Format(time.DateOnly), d)
				}
				latest = students
			}
		}
	}
}
