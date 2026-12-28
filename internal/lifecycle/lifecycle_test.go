// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestDecide(t *testing.T) {
	zone, err := time.LoadLocation("America/Detroit")
	if err != nil {
		t.Fatal(err)
	}
	settings := &config.Settings{
		District:  config.District{Timezone: zone},
		Lifecycle: config.Lifecycle{InactiveDisableAfter: 0, GraduateDisableAfter: 60},
	}
	delayed := *settings
	delayed.Lifecycle.InactiveDisableAfter = 5
	date := func(month time.Month, day int) *time.Time {
		d := time.Date(2027, month, day, 0, 0, 0, 0, time.UTC)
		return &d
	}
	at := func(month time.Month, day, hour int) time.Time {
		return time.Date(2027, month, day, hour, 0, 0, 0, zone)
	}
	student := func(status core.Status, exit *time.Time, reason string) core.Student {
		return core.Student{Status: status, ExitDate: exit, ExitReason: reason}
	}
	graduate := student(core.StatusInactive, date(time.June, 4), "graduated")
	left := student(core.StatusInactive, date(time.April, 9), "T1")

	for name, tt := range map[string]struct {
		student  core.Student
		missing  bool
		settings *config.Settings
		today    time.Time
		want     State
		due      *time.Time
	}{
		"active":                    {student: student(core.StatusActive, nil, ""), want: StateOn},
		"active with an exit date":  {student: student(core.StatusActive, date(time.June, 4), ""), today: at(time.July, 1, 9), want: StateOn},
		"active but missing":        {student: student(core.StatusActive, nil, ""), missing: true, want: StateMissing},
		"pre-enrolled":              {student: student(core.StatusPreEnrolled, nil, ""), want: StateNone},
		"left":                      {student: left, today: at(time.April, 9, 0), want: StateOff, due: date(time.April, 9)},
		"left, and missing now":     {student: left, missing: true, today: at(time.June, 1, 9), want: StateOff, due: date(time.April, 9)},
		"leaves tomorrow":           {student: left, today: at(time.April, 8, 23), want: StateWaiting, due: date(time.April, 9)},
		"left without a date":       {student: student(core.StatusInactive, nil, ""), want: StateOff},
		"no date to count from":     {student: student(core.StatusInactive, nil, ""), settings: &delayed, want: StateWaiting},
		"delay":                     {student: left, settings: &delayed, today: at(time.April, 13, 23), want: StateWaiting, due: date(time.April, 14)},
		"delay is over":             {student: left, settings: &delayed, today: at(time.April, 14, 0), want: StateOff, due: date(time.April, 14)},
		"graduate, day 59":          {student: graduate, today: at(time.August, 2, 23), want: StateWaiting, due: date(time.August, 3)},
		"graduate, day 60":          {student: graduate, today: at(time.August, 3, 0), want: StateOff, due: date(time.August, 3)},
		"graduate without a date":   {student: student(core.StatusInactive, nil, "graduated"), today: at(time.December, 1, 0), want: StateWaiting},
		"graduate, and missing now": {student: graduate, missing: true, today: at(time.September, 1, 0), want: StateOff, due: date(time.August, 3)},
	} {
		t.Run(name, func(t *testing.T) {
			if tt.settings == nil {
				tt.settings = settings
			}
			if tt.today.IsZero() {
				tt.today = at(time.May, 1, 12)
			}
			got := Decide(tt.student, tt.missing, tt.settings, tt.today)
			if got.State != tt.want || got.Due.IsZero() != (tt.due == nil) || tt.due != nil && !got.Due.Equal(*tt.due) {
				t.Errorf("got %+v, want %s due %v", got, tt.want, tt.due)
			}
			if (got.Reason != "") != (got.State == StateOff || got.State == StateWaiting) {
				t.Errorf("%s has the reason %q", got.State, got.Reason)
			}
		})
	}
}
