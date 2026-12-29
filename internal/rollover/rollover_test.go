// SPDX-License-Identifier: AGPL-3.0-or-later

package rollover

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const settingsText = `district: {timezone: America/Detroit}
source:
  type: mapped-csv
  path: in
  file: a.csv
  after_import: delete
  columns: {student_number: a, status: b, first_name: c, last_name: d, grade: e, school_code: f}
targets: [active_directory]
username: {templates: ['s{{ .StudentNumber }}']}
email: '{{ .Username }}@students.example.org'
placement: {mode: grade, ou: '/Students/{{ .School }}/{{ .Grade }}', managed_ous: [/Students]}
`

func noon(month time.Month, day int) time.Time {
	return time.Date(2027, month, day, 16, 0, 0, 0, time.UTC)
}

type tracker struct {
	t        *testing.T
	db       *store.Store
	settings *config.Settings
}

func newTracker(t *testing.T) *tracker {
	t.Helper()
	settings, err := config.Parse("test.yaml", []byte(settingsText))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &tracker{t, db, settings}
}

// receive does what an import does, and returns the status after it.
func (r *tracker) receive(at time.Time, students []core.Student) Status {
	r.t.Helper()
	ctx := r.t.Context()
	if err := Prepare(ctx, r.db, r.settings, at); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.db.SaveImport(ctx, store.Import{Source: "a.csv", FileHash: "x", MappingHash: "y", ImportedAt: at}, students); err != nil {
		r.t.Fatal(err)
	}
	if err := Record(ctx, r.db, r.settings, at); err != nil {
		r.t.Fatal(err)
	}
	status, err := Load(ctx, &r.db.View, r.settings, at)
	if err != nil {
		r.t.Fatal(err)
	}
	return status
}

// summer returns the made-up district on each day from May 24, as if its SIS had
// rolled over on another day.
func summer(t *testing.T, rollover time.Time) func(time.Time) []core.Student {
	t.Helper()
	days, err := devdata.Timeline(100, 1)
	if err != nil {
		t.Fatal(err)
	}
	const real = "2027-07-08"
	byDay := map[string][]core.Student{}
	for day, students := range days {
		byDay[day.Format(time.DateOnly)] = students
	}
	return func(day time.Time) []core.Student {
		date := day.Format(time.DateOnly)
		if day.Before(rollover) {
			return byDay[min(date, "2027-07-07")]
		}
		return byDay[min(max(date, real), "2027-08-31")]
	}
}

func TestSISRolloverDates(t *testing.T) {
	for name, tt := range map[string]struct{ rollover, ready time.Time }{
		"June":            {noon(time.June, 15), noon(time.July, 1)},
		"last day before": {noon(time.June, 30), noon(time.July, 1)},
		"July 1":          {noon(time.July, 1), noon(time.July, 2)},
		"made-up year":    {noon(time.July, 8), noon(time.July, 9)},
		"August":          {noon(time.August, 16), noon(time.August, 17)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, students := newTracker(t), summer(t, tt.rollover)
			for day := noon(time.May, 24); day.Before(noon(time.September, 5)); day = day.AddDate(0, 0, 1) {
				status := r.receive(day, students(day.Truncate(24*time.Hour).Add(16*time.Hour))) // the same time of day as rollover
				want, hold := lifecycle.RolloverWaiting, true
				switch {
				case day.Before(noon(time.June, 1)):
					want, hold = lifecycle.RolloverClosed, false
				case day.Before(noon(time.July, 1)):
					want = lifecycle.RolloverClosed
				case day.After(noon(time.August, 31)):
					want = lifecycle.RolloverMissed
				case !day.Before(tt.ready):
					want = lifecycle.RolloverReady
				}
				if status.State != want || status.Hold != hold {
					t.Fatalf("%s: %s, hold %v; want %s, %v\n%s", day.Format(time.DateOnly), status.State, status.Hold, want, hold, status.Text())
				}
				// Usernames are permanent, so the new school year counts only
				// once it is certain.
				year, certain := status.SchoolYearEnd(day)
				confirmed := !day.Before(tt.rollover.AddDate(0, 0, 1))
				switch {
				case day.Before(noon(time.June, 1)) && (year != 2027 || !certain),
					!day.Before(noon(time.June, 1)) && confirmed && (year != 2028 || !certain),
					!day.Before(noon(time.June, 1)) && !day.After(noon(time.August, 31)) && !confirmed && certain:
					t.Fatalf("%s: the school year ends in %d (%v)", day.Format(time.DateOnly), year, certain)
				}
			}
		})
	}
}

func TestEarlyCorrections(t *testing.T) {
	r, students := newTracker(t), summer(t, noon(time.December, 1))
	r.receive(noon(time.May, 28), students(noon(time.May, 28)))
	for day := noon(time.June, 25); day.Before(noon(time.August, 1)); day = day.AddDate(0, 0, 1) {
		today := slices.Clone(students(day))
		for i := range today {
			if next, ok := today[i].Grade.Next(); ok && i%20 == 0 {
				today[i].Grade = next
			}
		}
		status := r.receive(day, today)
		if status.Moved || status.State == lifecycle.RolloverReady || status.Latest.MovedUp == 0 {
			t.Fatalf("%s: %s", day.Format(time.DateOnly), status.Text())
		}
	}
}

// Everyone in the export moved up, but most students are not in it.
func TestPartialExport(t *testing.T) {
	r, students := newTracker(t), summer(t, noon(time.July, 8))
	r.receive(noon(time.May, 28), students(noon(time.May, 28)))
	for day := 9; day < 20; day++ {
		all := students(noon(time.July, day))
		status := r.receive(noon(time.July, day), all[:len(all)/3])
		if status.State != lifecycle.RolloverWaiting || status.Latest.MovedUp == 0 {
			t.Fatalf("July %d: %s", day, status.Text())
		}
	}
	if status := r.receive(noon(time.July, 20), students(noon(time.July, 20))); status.State != lifecycle.RolloverWaiting {
		t.Errorf("one good import is enough: %s", status.Text())
	}
	if status := r.receive(noon(time.July, 21), students(noon(time.July, 21))); status.State != lifecycle.RolloverReady {
		t.Errorf("after two good imports: %s", status.Text())
	}
	// The SIS went back, such as after a restored backup.
	if status := r.receive(noon(time.July, 22), students(noon(time.July, 7))); status.State != lifecycle.RolloverWaiting {
		t.Errorf("after the SIS went back: %s", status.Text())
	}
}

func TestNothingToCompare(t *testing.T) {
	students := summer(t, noon(time.July, 8))
	for name, first := range map[string]time.Time{
		"started in the window":    noon(time.July, 5),
		"import from another year": noon(time.July, 20).AddDate(-1, 0, 0),
	} {
		r := newTracker(t)
		r.receive(first, students(noon(time.July, 5)))
		for day := 9; day < 12; day++ {
			status := r.receive(noon(time.July, day), students(noon(time.July, day)))
			if status.State != lifecycle.RolloverWaiting || status.Comparable || !strings.Contains(status.Text(), "can't tell whether the SIS has moved") {
				t.Errorf("%s, July %d: %s", name, day, status.Text())
			}
		}
	}
}

// The next summer starts over, also after a missed window.
func TestNextYear(t *testing.T) {
	r, students := newTracker(t), summer(t, noon(time.July, 8))
	r.receive(noon(time.May, 28), students(noon(time.May, 28)))
	r.receive(noon(time.July, 9), students(noon(time.July, 9)))
	r.receive(noon(time.July, 10), students(noon(time.July, 10)))
	last := students(noon(time.August, 31))
	if status := r.receive(noon(time.May, 30).AddDate(1, 0, 0), last); status.Year != 2027 || status.State != lifecycle.RolloverMissed {
		t.Errorf("in spring: %s", status.Text())
	}
	status := r.receive(noon(time.June, 2).AddDate(1, 0, 0), last)
	if status.Year != 2028 || status.State != lifecycle.RolloverClosed || !status.Hold || !status.Comparable || status.Latest.MovedUp != 0 {
		t.Errorf("in the next June: %s", status.Text())
	}
}
