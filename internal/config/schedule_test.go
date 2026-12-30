// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
	"testing"
)

func TestSchedule(t *testing.T) {
	with := func(schedule string) string { return hashSettings + "schedule: " + schedule + "\n" }
	s, err := Parse("test.yaml", []byte(with("{times: ['17:00', '05:30'], auto_apply: true}")))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Schedule.Times, []ClockTime{330, 1020}) || s.Schedule.Times[0].String() != "05:30" || s.Schedule.OnNewExport || !s.Schedule.AutoApply {
		t.Errorf("got %+v", s.Schedule)
	}
	if hashOf(t, hashSettings) != hashOf(t, with("{on_new_export: true}")) {
		t.Error("the schedule expires saved plans")
	}
	if s, err := Parse("test.yaml", []byte(hashSettings)); err != nil || s.Schedule != nil {
		t.Errorf("without the section: %+v, %v", s.Schedule, err)
	}

	for name, tt := range map[string]struct{ schedule, key, want string }{
		"nothing starts a run": {"{auto_apply: true}", "schedule", "on_new_export: true"},
		"empty":                {"{times: []}", "schedule", "nothing would ever start a run"},
		"no such time":         {"{times: ['24:00']}", "schedule.times[0]", "'23:59'"},
		"12-hour clock":        {"{times: ['5:30 am']}", "schedule.times[0]", "'05:30'"},
		"without quotes":       {"{times: [530]}", "schedule.times[0]", "in quotes"},
		"twice":                {"{times: ['05:30', '05:30']}", "schedule.times[1]", "already listed"},
		"wrong switch":         {"{on_new_export: 1, times: ['05:30']}", "schedule.on_new_export", "true or false"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("test.yaml", []byte(with(tt.schedule)))
			problems, _ := err.(Problems)
			if len(problems) != 1 || problems[0].Key != tt.key || !strings.Contains(problems[0].Message, tt.want) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestSpecScheduleExampleIsValid(t *testing.T) {
	_, rest, _ := strings.Cut(readFile(t, "../../docs/SPEC.md"), "\n### Background service\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	block, _, found := strings.Cut(rest, "```\n")
	if !found {
		t.Fatal("no example found under Background service in docs/SPEC.md")
	}
	if problems := problemsOf(t, replaceSections(block)); problems != nil {
		t.Error(problems)
	}
}
