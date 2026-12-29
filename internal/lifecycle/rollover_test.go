// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func rolloverSettings(t *testing.T) (*config.Settings, func(time.Month, int, int) time.Time) {
	t.Helper()
	zone, err := time.LoadLocation("America/Detroit")
	if err != nil {
		t.Fatal(err)
	}
	return &config.Settings{
		District: config.District{Timezone: zone},
		Rollover: config.Rollover{
			Opens: config.MonthDay{Month: time.July, Day: 1}, Closes: config.MonthDay{Month: time.August, Day: 31},
			ReadyPercent: 80, ReadyImports: 2,
		},
	}, func(month time.Month, day, hour int) time.Time {
		return time.Date(2027, month, day, hour, 0, 0, 0, zone)
	}
}

func TestRolloverState(t *testing.T) {
	settings, at := rolloverSettings(t)
	moved := []GradeCheck{{at(time.June, 20, 9), 100, 90}, {at(time.June, 21, 9), 100, 90}}
	spring := at(time.March, 1, 9)
	for name, tt := range map[string]struct {
		r    Rollover
		now  time.Time
		want RolloverState
		hold bool
	}{
		"spring":                    {Rollover{FirstImport: spring}, at(time.May, 31, 23), RolloverClosed, false},
		"June":                      {Rollover{FirstImport: spring}, at(time.June, 1, 0), RolloverClosed, true},
		"June, SIS moved":           {Rollover{FirstImport: spring, Checks: moved}, at(time.June, 30, 23), RolloverClosed, true},
		"opens":                     {Rollover{FirstImport: spring}, at(time.July, 1, 0), RolloverWaiting, true},
		"opens, SIS moved":          {Rollover{FirstImport: spring, Checks: moved}, at(time.July, 1, 0), RolloverReady, true},
		"last hour":                 {Rollover{FirstImport: spring, Checks: moved}, at(time.August, 31, 23), RolloverReady, true},
		"closes":                    {Rollover{FirstImport: spring, Checks: moved}, at(time.September, 1, 0), RolloverMissed, true},
		"closes, SIS did not move":  {Rollover{FirstImport: spring}, at(time.September, 1, 0), RolloverMissed, true},
		"missed until next summer":  {Rollover{FirstImport: spring}, at(time.May, 31, 23).AddDate(1, 0, 0), RolloverMissed, true},
		"first import on last day":  {Rollover{FirstImport: at(time.August, 31, 23)}, at(time.October, 1, 0), RolloverMissed, true},
		"first import in September": {Rollover{FirstImport: at(time.September, 1, 0)}, at(time.October, 1, 0), RolloverClosed, false},
		"no import":                 {Rollover{}, at(time.October, 1, 0), RolloverClosed, false},
		"no grades, in the window":  {Rollover{FirstImport: spring, NoGrades: true}, at(time.July, 1, 0), RolloverWaiting, true},
		"no grades, nothing missed": {Rollover{FirstImport: spring, NoGrades: true}, at(time.September, 1, 0), RolloverClosed, false},
		"approved":                  {Rollover{Saved: RolloverApproved, FirstImport: spring}, at(time.September, 1, 0), RolloverApproved, true},
		"applying":                  {Rollover{Saved: RolloverApplying, FirstImport: spring}, at(time.July, 9, 0), RolloverApplying, true},
		"complete":                  {Rollover{Saved: RolloverComplete, FirstImport: spring}, at(time.July, 9, 0), RolloverComplete, false},
		"complete, window closed":   {Rollover{Saved: RolloverComplete, FirstImport: spring}, at(time.September, 9, 0), RolloverComplete, false},
	} {
		if got, hold := tt.r.State(settings, tt.now); got != tt.want || hold != tt.hold {
			t.Errorf("%s: %s, hold %v; want %s, %v", name, got, hold, tt.want, tt.hold)
		}
	}

	settings.Rollover.Opens = config.MonthDay{Month: time.May, Day: 15}
	if got, hold := (Rollover{FirstImport: spring}).State(settings, at(time.May, 15, 0)); got != RolloverWaiting || !hold {
		t.Errorf("a window that opens in May: %s, hold %v", got, hold)
	}
	if got := RolloverYear(at(time.May, 14, 23), settings); got != 2026 {
		t.Errorf("the day before the window counts for %d", got)
	}
}

func TestRolloverTransitions(t *testing.T) {
	states := []RolloverState{RolloverClosed, RolloverWaiting, RolloverReady, RolloverApproved, RolloverApplying, RolloverComplete, RolloverMissed}
	for _, s := range states {
		if len(rolloverMoves[s]) == 0 || s.CanBecome(s) {
			t.Errorf("%s: %v", s, rolloverMoves[s])
		}
		// Only an approval leads to changes.
		if s.CanBecome(RolloverApplying) != (s == RolloverApproved) || s.CanBecome(RolloverComplete) != (s == RolloverApplying) {
			t.Errorf("%s skips the approval", s)
		}
	}
	if !RolloverMissed.CanBecome(RolloverApproved) {
		t.Error("a missed rollover can't be run late")
	}
}

func TestGoodImports(t *testing.T) {
	settings, at := rolloverSettings(t)
	check := func(day, hour, moved int) GradeCheck { return GradeCheck{at(time.July, day, hour), 100, moved} }
	for name, tt := range map[string]struct {
		checks []GradeCheck
		want   int
	}{
		"none":                    {nil, 0},
		"one":                     {[]GradeCheck{check(1, 9, 80)}, 1},
		"same day":                {[]GradeCheck{check(1, 0, 90), check(1, 9, 90), check(1, 23, 90)}, 1},
		"two days":                {[]GradeCheck{check(1, 23, 90), check(2, 0, 90)}, 2},
		"days without an import":  {[]GradeCheck{check(1, 9, 90), check(9, 9, 90)}, 2},
		"just below":              {[]GradeCheck{check(1, 9, 90), check(2, 9, 79)}, 0},
		"moved back in between":   {[]GradeCheck{check(1, 9, 90), check(2, 9, 0), check(3, 9, 90)}, 1},
		"corrected later the day": {[]GradeCheck{check(1, 9, 90), check(2, 9, 0), check(2, 15, 90)}, 2},
		"nobody to compare":       {[]GradeCheck{{at(time.July, 1, 9), 0, 0}, {at(time.July, 2, 9), 0, 0}}, 0},
	} {
		if got := (Rollover{Checks: tt.checks}).GoodImports(settings); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
}

func TestCheckGrades(t *testing.T) {
	grade := func(text string) core.Grade {
		g, err := core.ParseGrade(text)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	before, missing := map[string]core.Grade{}, map[string]bool{"missing": true}
	var current []core.Student
	for _, s := range []struct {
		number, before, now string
		status              core.Status
	}{
		{"up", "9", "10", core.StatusActive},
		{"K", "PK", "K", core.StatusActive},
		{"retained", "9", "9", core.StatusActive},
		{"skipped", "9", "11", core.StatusActive},
		{"missing", "9", "10", core.StatusActive},
		{"left", "9", "10", core.StatusInactive},
		{"senior", "12", "12", core.StatusActive},
		{"new", "", "10", core.StatusActive},
	} {
		if s.before != "" {
			before[s.number] = grade(s.before)
		}
		current = append(current, core.Student{StudentNumber: s.number, Grade: grade(s.now), Status: s.status})
	}
	if got := CheckGrades(before, current, missing, time.Time{}); got.Students != 5 || got.MovedUp != 2 {
		t.Errorf("%d of %d moved up, want 2 of 5", got.MovedUp, got.Students)
	}
}
