// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"fmt"
	"math"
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
		tooMany bool
	}{
		{"the class graduates", graduate(actives(t, 0, 100), 10), 0, false},
		{"and 5 others are missing", graduate(actives(t, 0, 95), 10), 5, false},
		{"and 6 others are missing", graduate(actives(t, 0, 94), 10), 6, true},
		// New students make up for the graduates, so they can't hide the others.
		{"and 6 are missing but 9 are new", append(graduate(actives(t, 0, 94), 10), actives(t, 500, 9)...), 6, true},
		{"and 6 are missing but 11 are new", append(graduate(actives(t, 0, 94), 10), actives(t, 500, 11)...), 5, false},
		{"and 40 are missing but 10 are new", append(graduate(actives(t, 0, 60), 10), actives(t, 500, 10)...), 40, true},
		// Only seniors can graduate.
		{"20 students are marked as graduates", graduate(actives(t, 0, 100), 20), 10, true},
		{"the class is missing", actives(t, 10, 90), 10, true},
	} {
		d := checkImport(t, latest, tt.export, 5)
		if d.Counted != tt.counted || d.TooMany != tt.tooMany {
			t.Errorf("%s: %+v, want %d counted, TooMany %v", tt.name, d, tt.counted, tt.tooMany)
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
	d := checkImport(t, actives(t, 0, 10), actives(t, 0, 4), 2.5)
	if got, want := d.String(), "active students would go from 10 to 4. 6 count toward the limit, which is 2.5% of 10"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A normal year never trips the limit, not even when a class graduates. The same
// year with one broken export always does.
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
			latest = students
		}
	}
}
