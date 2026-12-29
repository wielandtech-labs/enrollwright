// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

// Schedule says when the background service runs by itself, and what it may do.
type Schedule struct {
	// Times are in the district's time zone, in order and without repeats. There
	// is at least one if OnNewExport is false.
	Times       []ClockTime
	OnNewExport bool // also run when a new export arrives
	AutoApply   bool // apply plans that need no approval
}

// ClockTime is a time of day, in minutes after midnight.
type ClockTime int

// String returns the time as the settings have it, such as 05:30.
func (t ClockTime) String() string { return fmt.Sprintf("%02d:%02d", int(t)/60, int(t)%60) }

func (c *checker) schedule(root *section, out *Settings) {
	node := root.fields["schedule"]
	if node == nil {
		return
	}
	var schedule Schedule
	s := root.section("schedule", "times", "on_new_export", "auto_apply")
	problems := len(c.problems)
	const allowed = "a time from '00:00' to '23:59', in quotes, such as '05:30'"
	for _, item := range s.list("times", "a list of times, such as ['05:30']", false) {
		at, ok := value(c, item.node, item.path, allowed, parseClockTime)
		if !ok {
			continue
		}
		if slices.Contains(schedule.Times, at) {
			c.add(item.node.Line, item.path, "already listed; list each time once")
			continue
		}
		schedule.Times = append(schedule.Times, at)
	}
	slices.Sort(schedule.Times)
	optional(s, "on_new_export", "true or false", &schedule.OnNewExport, parseBool)
	optional(s, "auto_apply", "true or false", &schedule.AutoApply, parseBool)
	if len(schedule.Times) == 0 && !schedule.OnNewExport && len(c.problems) == problems && !s.broken {
		c.add(node.Line, "schedule", "nothing would ever start a run; add times, such as ['05:30'], or on_new_export: true")
	}
	out.Schedule = &schedule
}

var clockPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

func parseClockTime(s string) (ClockTime, bool) {
	parts := clockPattern.FindStringSubmatch(s)
	if parts == nil {
		return 0, false
	}
	hours, _ := strconv.Atoi(parts[1]) // the pattern allows only digits
	minutes, _ := strconv.Atoi(parts[2])
	return ClockTime(hours*60 + minutes), true
}
