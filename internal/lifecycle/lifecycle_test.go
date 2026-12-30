// SPDX-License-Identifier: AGPL-3.0-or-later

package lifecycle

import (
	"strings"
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
		Lifecycle: config.Lifecycle{InactiveDisableAfter: 0, GraduateDisableAfter: 60, MissingImportsBeforeInactive: 3, GraduatesFrom: config.MonthDay{Month: time.May, Day: 1}},
		Rollover:  config.Rollover{Closes: config.MonthDay{Month: time.August, Day: 31}},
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
		since    time.Time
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
		"no date, day 4":            {student: student(core.StatusInactive, nil, ""), settings: &delayed, since: at(time.April, 9, 23), today: at(time.April, 13, 23), want: StateWaiting, due: date(time.April, 14)},
		"no date, day 5":            {student: student(core.StatusInactive, nil, ""), settings: &delayed, since: at(time.April, 9, 23), today: at(time.April, 14, 0), want: StateOff, due: date(time.April, 14)},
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
			r := Record{Student: tt.student, InactiveSince: tt.since}
			if tt.missing {
				r.Missed = []Import{{At: tt.today, FileHash: "a"}}
			}
			got := Decide(r, tt.settings, tt.today)
			if got.State != tt.want || got.Due.IsZero() != (tt.due == nil) || tt.due != nil && !got.Due.Equal(*tt.due) {
				t.Errorf("got %+v, want %s due %v", got, tt.want, tt.due)
			}
			if (got.Reason != "") != (got.State == StateOff || got.State == StateWaiting) {
				t.Errorf("%s has the reason %q", got.State, got.Reason)
			}
		})
	}
}

func detroit(t *testing.T) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation("America/Detroit")
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func districtSettings(t *testing.T, delay config.Days) *config.Settings {
	t.Helper()
	return &config.Settings{
		District:  config.District{Timezone: detroit(t)},
		Lifecycle: config.Lifecycle{InactiveDisableAfter: delay, GraduateDisableAfter: 60, MissingImportsBeforeInactive: 3, GraduatesFrom: config.MonthDay{Month: time.May, Day: 1}},
		Rollover:  config.Rollover{Closes: config.MonthDay{Month: time.August, Day: 31}},
	}
}

func day(t *testing.T, text string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, text)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Each import is written as a local time and the hash of its file.
func TestMissing(t *testing.T) {
	for name, tt := range map[string]struct {
		imports []string
		grade   string
		delay   config.Days
		now     string
		want    Decision
	}{
		"one import":                {imports: []string{"2027-03-01 02:00 a"}, want: Decision{State: StateMissing, Missed: 1}},
		"three on three days":       {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 b", "2027-03-03 02:00 c"}, want: Decision{State: StateOff, Due: day(t, "2027-03-03")}},
		"same file three times":     {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 a", "2027-03-03 02:00 a"}, want: Decision{State: StateMissing, Missed: 1}},
		"back to an earlier file":   {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 b", "2027-03-03 02:00 a"}, want: Decision{State: StateMissing, Missed: 2}},
		"three in one afternoon":    {imports: []string{"2027-03-01 14:00 a", "2027-03-01 15:00 b", "2027-03-01 23:59 c"}, want: Decision{State: StateMissing, Missed: 1}},
		"either side of midnight":   {imports: []string{"2027-03-01 23:59 a", "2027-03-02 00:01 b"}, want: Decision{State: StateMissing, Missed: 2}},
		"more than enough":          {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 b", "2027-03-03 02:00 c", "2027-03-04 02:00 d"}, want: Decision{State: StateOff, Due: day(t, "2027-03-03")}},
		"delay, last day":           {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 b", "2027-03-03 02:00 c"}, delay: 5, now: "2027-03-07 23:59", want: Decision{State: StateWaiting, Due: day(t, "2027-03-08")}},
		"delay is over":             {imports: []string{"2027-03-01 02:00 a", "2027-03-02 02:00 b", "2027-03-03 02:00 c"}, delay: 5, now: "2027-03-08 00:00", want: Decision{State: StateOff, Due: day(t, "2027-03-08")}},
		"senior in June":            {imports: []string{"2027-06-05 02:00 a", "2027-06-06 02:00 b", "2027-06-07 02:00 c"}, grade: "12", now: "2027-08-03 23:59", want: Decision{State: StateWaiting, Due: day(t, "2027-08-04"), Graduated: true}},
		"senior in June, day 60":    {imports: []string{"2027-06-05 02:00 a", "2027-06-06 02:00 b", "2027-06-07 02:00 c"}, grade: "12", now: "2027-08-04 00:00", want: Decision{State: StateOff, Due: day(t, "2027-08-04"), Graduated: true}},
		"senior missing once":       {imports: []string{"2027-06-05 02:00 a"}, grade: "12", now: "2027-12-01 00:00", want: Decision{State: StateMissing, Missed: 1}},
		"senior in October":         {imports: []string{"2027-10-05 02:00 a", "2027-10-06 02:00 b", "2027-10-07 02:00 c"}, grade: "12", want: Decision{State: StateOff, Due: day(t, "2027-10-07")}},
		"senior on May 1":           {imports: []string{"2027-05-01 00:00 a", "2027-05-02 02:00 b", "2027-05-03 02:00 c"}, grade: "12", want: Decision{State: StateWaiting, Due: day(t, "2027-06-30"), Graduated: true}},
		"senior on August 31":       {imports: []string{"2027-08-31 23:59 a", "2027-09-02 02:00 b", "2027-09-03 02:00 c"}, grade: "12", want: Decision{State: StateWaiting, Due: day(t, "2027-10-30"), Graduated: true}},
		"senior who left in April":  {imports: []string{"2027-04-30 23:59 a", "2027-05-01 02:00 b", "2027-05-02 02:00 c"}, grade: "12", want: Decision{State: StateOff, Due: day(t, "2027-05-02")}},
		"senior after the window":   {imports: []string{"2027-09-01 00:00 a", "2027-09-02 02:00 b", "2027-09-03 02:00 c"}, grade: "12", want: Decision{State: StateOff, Due: day(t, "2027-09-03")}},
		"grade 11 in June":          {imports: []string{"2027-06-05 02:00 a", "2027-06-06 02:00 b", "2027-06-07 02:00 c"}, grade: "11", want: Decision{State: StateOff, Due: day(t, "2027-06-07")}},
		"spring clock change night": {imports: []string{"2027-03-13 23:30 a", "2027-03-14 01:30 b", "2027-03-14 03:30 c", "2027-03-15 00:10 d"}, want: Decision{State: StateOff, Due: day(t, "2027-03-15")}},
		// The hour from 1 to 2 comes twice, and both are the same day.
		"fall clock change night": {imports: []string{"2027-11-07 00:30 a", "2027-11-07 23:30 b", "2027-11-08 00:10 c"}, want: Decision{State: StateMissing, Missed: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			settings := districtSettings(t, tt.delay)
			at := func(text string) time.Time {
				parsed, err := time.ParseInLocation("2006-01-02 15:04", text, settings.District.Timezone)
				if err != nil {
					t.Fatal(err)
				}
				return parsed.UTC()
			}
			if tt.grade == "" {
				tt.grade = "9"
			}
			grade, err := core.ParseGrade(tt.grade)
			if err != nil {
				t.Fatal(err)
			}
			r := Record{Student: core.Student{Status: core.StatusActive, Grade: grade}}
			for _, text := range tt.imports {
				r.Missed = append(r.Missed, Import{At: at(text[:16]), FileHash: text[17:]})
			}
			now := r.Missed[len(r.Missed)-1].At
			if tt.now != "" {
				now = at(tt.now)
			}
			got := Decide(r, settings, now)
			if (got.Reason != "") != (got.State != StateMissing) {
				t.Errorf("the reason is %q", got.Reason)
			}
			if got.Reason = ""; got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Delays count days on the calendar, not times of 24 hours.
func TestDelaysOnTheCalendar(t *testing.T) {
	for name, tt := range map[string]struct {
		exit  string
		delay config.Days
		due   string
	}{
		"clocks go forward":         {"2027-03-13", 1, "2027-03-14"},
		"day after they go forward": {"2027-03-13", 2, "2027-03-15"},
		"clocks go back":            {"2027-11-06", 1, "2027-11-07"},
		"day after they go back":    {"2027-11-06", 2, "2027-11-08"},
		"to February 29":            {"2028-02-28", 1, "2028-02-29"},
		"across February 29":        {"2028-02-28", 2, "2028-03-01"},
		"no February 29":            {"2027-02-28", 1, "2027-03-01"},
		"left on February 29":       {"2028-02-29", 0, "2028-02-29"},
		"a year from February 29":   {"2028-02-29", 365, "2029-02-28"},
	} {
		t.Run(name, func(t *testing.T) {
			settings := districtSettings(t, tt.delay)
			exit, due := day(t, tt.exit), day(t, tt.due)
			r := Record{Student: core.Student{Status: core.StatusInactive, ExitDate: &exit}}
			midnight := time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, settings.District.Timezone)
			if got := Decide(r, settings, midnight.Add(-time.Second).UTC()); got.State != StateWaiting || !got.Due.Equal(due) {
				t.Errorf("a second before: %+v", got)
			}
			if got := Decide(r, settings, midnight.UTC()); got.State != StateOff || !got.Due.Equal(due) {
				t.Errorf("at midnight: %+v", got)
			}
		})
	}
}

func TestHolds(t *testing.T) {
	exit := day(t, "2027-04-09")
	left := core.Student{Status: core.StatusInactive, ExitDate: &exit}
	noDate := core.Student{Status: core.StatusInactive, ExitReason: "graduated"}
	for name, tt := range map[string]struct {
		student core.Student
		delay   config.Days
		until   string
		now     string
		want    State
		due     string
	}{
		"stops a disable":        {left, 0, "2027-04-20", "2027-04-10", StateWaiting, "2027-04-21"},
		"covers its last day":    {left, 0, "2027-04-20", "2027-04-20", StateWaiting, "2027-04-21"},
		"is over":                {left, 0, "2027-04-20", "2027-04-21", StateOff, "2027-04-09"},
		"ends before the delay":  {left, 30, "2027-04-20", "2027-04-10", StateWaiting, "2027-05-09"},
		"ends after the delay":   {left, 5, "2027-04-20", "2027-04-10", StateWaiting, "2027-04-21"},
		"no date to count from":  {noDate, 0, "2027-04-20", "2027-04-10", StateWaiting, ""},
		"active student":         {core.Student{Status: core.StatusActive}, 0, "2027-04-20", "2027-04-10", StateOn, ""},
		"pre-enrolled, no setup": {core.Student{Status: core.StatusPreEnrolled}, 0, "2027-04-20", "2027-04-10", StateNone, ""},
	} {
		t.Run(name, func(t *testing.T) {
			settings := districtSettings(t, tt.delay)
			now := day(t, tt.now).Add(17 * time.Hour)
			got := Decide(Record{Student: tt.student, HeldUntil: day(t, tt.until)}, settings, now)
			var due time.Time
			if tt.due != "" {
				due = day(t, tt.due)
			}
			if got.State != tt.want || !got.Due.Equal(due) {
				t.Errorf("got %+v", got)
			}
			if held := strings.Contains(got.Reason, "On hold through "+tt.until); held != (tt.want == StateWaiting) {
				t.Errorf("the reason is %q", got.Reason)
			}
		})
	}
}

func TestPreEnrolled(t *testing.T) {
	settings := districtSettings(t, 0)
	r := Record{Student: core.Student{Status: core.StatusPreEnrolled}}
	if got := Decide(r, settings, time.Now()); got.State != StateNone {
		t.Errorf("by default: %+v", got)
	}
	settings.Lifecycle.CreatePreEnrolled = true
	if got := Decide(r, settings, time.Now()); got.State != StateCreateOff {
		t.Errorf("turned on: %+v", got)
	}
	r.Missed = []Import{{}}
	if got := Decide(r, settings, time.Now()); got.State != StateNone {
		t.Errorf("missing: %+v", got)
	}
}

// Whether a student who left counts as a graduate, seen from the delay: 60 days
// instead of none.
func TestGraduates(t *testing.T) {
	const senior, junior = "12", "11"
	for name, tt := range map[string]struct {
		grade, before string // before the summer of 2027
		exit          string // none if the student is just missing
		reason        string
		graduate      bool
	}{
		"transfers in October":                {grade: senior, exit: "2026-10-15", reason: "T1"},
		"leaves in October without a reason":  {grade: senior, exit: "2026-10-15"},
		"leaves on April 30":                  {grade: senior, exit: "2027-04-30"},
		"leaves on May 1":                     {grade: senior, exit: "2027-05-01", graduate: true},
		"leaves on August 31":                 {grade: senior, exit: "2027-08-31", graduate: true},
		"leaves on September 1":               {grade: senior, exit: "2027-09-01"},
		"blank reason":                        {grade: senior, exit: "2027-06-04", reason: "  ", graduate: true},
		"transfers in June":                   {grade: senior, exit: "2027-06-04", reason: "T1"},
		"grade 11 in June":                    {grade: junior, exit: "2027-06-04"},
		"SIS says so in January":              {grade: senior, exit: "2027-01-15", reason: "graduated", graduate: true},
		"SIS says so for grade 11":            {grade: junior, exit: "2027-06-04", reason: "graduated", graduate: true},
		"moved up, then leaves in August":     {grade: senior, before: junior, exit: "2027-08-10"},
		"grade 12 all year, leaves in August": {grade: senior, before: senior, exit: "2027-08-10", graduate: true},
		"spring grade of another year":        {grade: senior, before: junior, exit: "2028-06-02", graduate: true},
	} {
		t.Run(name, func(t *testing.T) {
			settings, exit := districtSettings(t, 0), day(t, tt.exit)
			parse := func(text string) core.Grade {
				grade, err := core.ParseGrade(text)
				if err != nil {
					t.Fatal(err)
				}
				return grade
			}
			r := Record{Student: core.Student{Status: core.StatusInactive, Grade: parse(tt.grade), ExitReason: tt.reason}}
			if tt.before != "" {
				r.GradeBefore, r.GradeBeforeYear = parse(tt.before), 2027
			}
			due := exit
			if tt.graduate {
				due = exit.AddDate(0, 0, 60)
			}
			check := func(how string) {
				t.Helper()
				on := time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, settings.District.Timezone)
				if got := Decide(r, settings, on.Add(-time.Second)); got.State != StateWaiting || !got.Due.Equal(due) {
					t.Errorf("%s, a second before %s: %+v", how, due.Format(time.DateOnly), got)
				}
				if got := Decide(r, settings, on); got.State != StateOff || !got.Due.Equal(due) {
					t.Errorf("%s, on %s: %+v", how, due.Format(time.DateOnly), got)
				}
			}
			r.Student.ExitDate = &exit
			check("with an exit date")
			r.Student.ExitDate, r.InactiveSince = nil, time.Date(exit.Year(), exit.Month(), exit.Day(), 23, 0, 0, 0, settings.District.Timezone)
			check("without one")
		})
	}
}
