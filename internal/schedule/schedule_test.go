// SPDX-License-Identifier: AGPL-3.0-or-later

package schedule

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

func load(t *testing.T, name string) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func slot(t *testing.T, text string) Slot {
	t.Helper()
	s, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if s.String() != text {
		t.Fatalf("%q came back as %q", text, s)
	}
	return s
}

func TestSlotIn(t *testing.T) {
	for _, tt := range []struct{ zone, slot, want string }{
		{"America/Detroit", "2027-01-15 05:30", "2027-01-15T10:30:00Z"},
		{"America/Detroit", "2027-07-15 05:30", "2027-07-15T09:30:00Z"},
		// 02:00 to 02:59 don't exist.
		{"America/Detroit", "2027-03-14 01:59", "2027-03-14T06:59:00Z"},
		{"America/Detroit", "2027-03-14 02:00", "2027-03-14T07:00:00Z"},
		{"America/Detroit", "2027-03-14 02:30", "2027-03-14T07:00:00Z"},
		{"America/Detroit", "2027-03-14 03:00", "2027-03-14T07:00:00Z"},
		{"America/Detroit", "2027-03-14 03:01", "2027-03-14T07:01:00Z"},
		// 01:00 to 01:59 come twice.
		{"America/Detroit", "2027-11-07 00:59", "2027-11-07T04:59:00Z"},
		{"America/Detroit", "2027-11-07 01:00", "2027-11-07T05:00:00Z"},
		{"America/Detroit", "2027-11-07 01:59", "2027-11-07T05:59:00Z"},
		{"America/Detroit", "2027-11-07 02:00", "2027-11-07T07:00:00Z"},
		{"America/Phoenix", "2027-03-14 02:30", "2027-03-14T09:30:00Z"},
		{"UTC", "2027-03-14 02:30", "2027-03-14T02:30:00Z"},
		{"Australia/Lord_Howe", "2027-10-03 02:15", "2027-10-02T15:30:00Z"}, // half an hour is skipped
		{"Asia/Beirut", "2027-03-28 00:15", "2027-03-27T22:00:00Z"},         // midnight is skipped
		{"Pacific/Apia", "2011-12-30 05:30", "2011-12-30T10:00:00Z"},        // the whole day is
		{"Pacific/Kiritimati", "2027-01-01 00:00", "2026-12-31T10:00:00Z"},
	} {
		if got := slot(t, tt.slot).In(load(t, tt.zone)).UTC().Format(time.RFC3339); got != tt.want {
			t.Errorf("%s in %s is %s, want %s", tt.slot, tt.zone, got, tt.want)
		}
	}
}

// Every minute of two years, each date must get exactly one run for each time,
// whatever the clocks do.
func TestEveryDayRunsOnce(t *testing.T) {
	times := []config.ClockTime{0, 90, 150, 330, 23*60 + 59}
	for _, name := range []string{
		"America/Detroit", "America/St_Johns", "America/Phoenix", "Europe/Berlin", "Asia/Beirut", "Africa/Cairo",
		"Australia/Lord_Howe", "Pacific/Chatham", "America/Santiago", "UTC",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			zone := load(t, name)
			for _, at := range times {
				one := []config.ClockTime{at}
				start := time.Date(2026, 12, 31, 12, 0, 0, 0, zone)
				handled, _ := Latest(one, zone, start)
				ran := map[string]bool{}
				step := time.Minute
				if at == 330 {
					step = 7 * time.Minute // a slow tick must not matter either
				}
				for now := start; now.Before(time.Date(2028, 12, 31, 12, 0, 0, 0, zone)); now = now.Add(step) {
					due, ok := Due(one, zone, handled, now)
					if !ok {
						continue
					}
					if late := now.Sub(due.In(zone)); late < 0 || late >= step {
						t.Errorf("%s ran %s late", due, late)
					}
					if ran[due.String()] {
						t.Errorf("%s ran twice", due)
					}
					ran[due.String()], handled = true, due
				}
				for day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); day.Year() < 2028 || day.Month() < 12 || day.Day() < 31; day = day.AddDate(0, 0, 1) {
					if s := (Slot{day, at}); !ran[s.String()] {
						t.Errorf("%s was skipped", s)
					}
				}
				if len(ran) < 730 || len(ran) > 731 {
					t.Errorf("%d runs in two years at %s", len(ran), at)
				}
			}
		})
	}
}

func TestCatchUp(t *testing.T) {
	zone := load(t, "America/Detroit")
	times := []config.ClockTime{330, 17 * 60}
	now := time.Date(2027, 9, 10, 8, 0, 0, 0, zone)
	due, ok := Due(times, zone, slot(t, "2027-09-06 05:30"), now)
	if !ok || due.String() != "2027-09-10 05:30" {
		t.Fatalf("due: %s, %t", due, ok)
	}
	if again, ok := Due(times, zone, due, now); ok {
		t.Errorf("%s is due after the catch-up run", again)
	}
	// The clock was set back a little after the run.
	if again, ok := Due(times, zone, due, due.In(zone).Add(-time.Minute)); ok {
		t.Errorf("%s is due again", again)
	}
	if _, ok := Due(nil, zone, due, now); ok {
		t.Error("a run is due without any times")
	}
	if FromTheFuture(due, zone, now) || !FromTheFuture(slot(t, "2031-01-01 05:30"), zone, now) {
		t.Error("FromTheFuture is wrong")
	}
}
