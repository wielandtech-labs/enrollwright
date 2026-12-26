// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"reflect"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

type snapshot struct {
	day      time.Time
	students []core.Student
}

func mustTimeline(t *testing.T, n int, seed uint64) []snapshot {
	t.Helper()
	days, err := Timeline(n, seed)
	if err != nil {
		t.Fatal(err)
	}
	var all []snapshot
	for day, students := range days {
		all = append(all, snapshot{day, students})
	}
	return all
}

func activeCount(students []core.Student) int {
	count := 0
	for i := range students {
		if students[i].Status == core.StatusActive {
			count++
		}
	}
	return count
}

func TestTimelineCoversTheYear(t *testing.T) {
	year := mustTimeline(t, 500, 1)
	if len(year) != 365 || !year[0].day.Equal(firstDay) || !year[364].day.Equal(lastDay) {
		t.Fatalf("got %d days from %s", len(year), year[0].day)
	}
	if !reflect.DeepEqual(year[0].students, mustStudents(t, 500, 1)) {
		t.Error("the first day is not what Students returns")
	}
	if !reflect.DeepEqual(year, mustTimeline(t, 500, 1)) {
		t.Error("one seed gave two different years")
	}
	for i, s := range year[1:] {
		weekend := s.day.Weekday() == time.Saturday || s.day.Weekday() == time.Sunday
		if weekend && !reflect.DeepEqual(s.students, year[i].students) {
			t.Errorf("%s is a weekend, but something changed", s.day.Format(time.DateOnly))
		}
	}
}

func TestTimelineCanBeReadTwice(t *testing.T) {
	days, err := Timeline(MinStudents, 1)
	if err != nil {
		t.Fatal(err)
	}
	read := func() (last []core.Student) {
		for _, students := range days {
			last = students
		}
		return last
	}
	if !reflect.DeepEqual(read(), read()) {
		t.Error("the second loop saw a different year")
	}
}

// TestTimelineEvents looks for every hard case that needs time to pass, in the
// smallest district and a larger one, for several seeds.
func TestTimelineEvents(t *testing.T) {
	for _, n := range []int{MinStudents, 500} {
		for seed := range uint64(20) {
			checkEvents(t, n, seed)
			if t.Failed() {
				t.Fatalf("failed with n=%d seed=%d", n, seed)
			}
		}
	}
}

func checkEvents(t *testing.T, n int, seed uint64) {
	t.Helper()
	year := mustTimeline(t, n, seed)
	seen := map[string]int{}
	left := map[string]bool{}

	for i, today := range year {
		checkDay(t, today.students)
		if i == 0 {
			continue
		}
		yesterday := year[i-1].students
		rollover := today.day.Equal(rolloverDay)
		if len(today.students) < len(yesterday) {
			t.Fatalf("%s: a student vanished", today.day.Format(time.DateOnly))
		}
		for j, now := range today.students {
			if j >= len(yesterday) {
				if now.Status == core.StatusPreEnrolled {
					seen["registered for next year"]++
				} else {
					seen["arrived mid-year"]++
				}
				continue
			}
			was := yesterday[j]
			id := now.StudentNumber
			if id != was.StudentNumber || now.First != was.First || now.Last != was.Last {
				t.Fatalf("%s: student %s changed into another", today.day.Format(time.DateOnly), was.StudentNumber)
			}
			stillActive := was.Status == core.StatusActive && now.Status == core.StatusActive

			if !rollover {
				if now.Grade != was.Grade {
					t.Errorf("%s: %s changed grade outside the rollover", today.day.Format(time.DateOnly), id)
				}
				if now.ExitReason == reasonGraduated && was.ExitReason != reasonGraduated {
					t.Errorf("%s graduated outside the rollover", id)
				}
				if stillActive && now.School != was.School {
					seen["moved mid-year"]++
				}
			}
			switch {
			case was.Status == core.StatusActive && now.Status == core.StatusInactive:
				left[id] = true
				if now.ExitReason == reasonGraduated {
					seen["graduated"]++
					if was.Grade != grade12 || !now.ExitDate.Equal(graduationDay) || now.GradYear != schoolYearEnd {
						t.Errorf("%s graduated from grade %s on %s", id, was.Grade, now.ExitDate)
					}
				} else {
					seen["left"]++
					if was.Grade == grade12 && today.day.Month() == time.October {
						seen["senior left in October"]++
					}
				}
			case was.Status == core.StatusInactive && now.Status == core.StatusActive && left[id]:
				seen["returned"]++
			case was.Status == core.StatusPreEnrolled && now.Status == core.StatusActive:
				seen["started after pre-enrolling"]++
			case rollover && stillActive && now.Grade == was.Grade:
				seen["retained"]++
				if now.GradYear != was.GradYear+1 {
					t.Errorf("%s was retained, but the graduation year did not move", id)
				}
			case rollover && stillActive:
				seen["promoted"]++
				if next, ok := was.Grade.Next(); !ok || next != now.Grade || now.GradYear != was.GradYear {
					t.Errorf("%s went from grade %s to %s", id, was.Grade, now.Grade)
				}
			}
		}
	}

	for _, event := range []string{
		"registered for next year", "arrived mid-year", "moved mid-year", "graduated",
		"left", "senior left in October", "returned", "started after pre-enrolling",
		"retained", "promoted",
	} {
		if seen[event] == 0 {
			t.Errorf("nobody %s", event)
		}
	}

	// Everyone still active at the end has the graduation year of their grade.
	for _, s := range onlyActive(year[len(year)-1].students) {
		if want, err := core.GradYear(s.Grade, schoolYearEnd+1); err != nil || s.GradYear != want {
			t.Errorf("%s in grade %s has graduation year %d, want %d", s.StudentNumber, s.Grade, s.GradYear, want)
		}
	}
}

// The import check in docs/SPEC.md rejects an export if active students drop by
// more than 5%. A healthy year must never trip it.
func TestTimelineStaysUnderTheImportLimit(t *testing.T) {
	for n, seeds := range map[int]uint64{500: 20, 10_000: 2} {
		for seed := range seeds {
			days, err := Timeline(n, seed)
			if err != nil {
				t.Fatal(err)
			}
			before := 0
			for day, students := range days {
				now := activeCount(students)
				if (before-now)*100 > before*5 {
					t.Errorf("n=%d seed=%d %s: active students drop from %d to %d", n, seed, day.Format(time.DateOnly), before, now)
				}
				before = now
			}
		}
	}
}
