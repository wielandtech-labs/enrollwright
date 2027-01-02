// SPDX-License-Identifier: AGPL-3.0-or-later

package alert

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var kinds = []Kind{RunFailed, RunPartial, RunBlocked, ExportRejected, NoExport, RolloverMissed, PlanWaits, Expires, RolloverReady, ResetLimit}

var start = time.Date(2027, time.March, 8, 12, 0, 0, 0, time.UTC)

// sample has a problem of a kind, with a deadline far away if it has one.
func sample(kind Kind) Problem {
	p := Problem{Kind: kind, Plan: 7, Changes: 1234, Hours: 40, Year: 2027}
	switch kind {
	case Expires:
		p.Credential, p.Deadline = EntraCertificate, start.Add(25*day)
	case RolloverReady:
		p.Deadline = start.Add(50 * day)
	case ResetLimit:
		p.At = start
	}
	return p
}

// sender keeps what was sent, as the service does.
type sender struct {
	states []State
	sent   []Due
	at     []time.Time
}

func (s *sender) look(now time.Time, problems ...Problem) Due {
	d := Next(now, problems, s.states)
	if !d.Empty() {
		s.sent, s.at, s.states = append(s.sent, d), append(s.at, now), d.After
	}
	return d
}

func TestAProblemForAWeek(t *testing.T) {
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			var s sender
			for now := start; now.Before(start.Add(week)); now = now.Add(time.Minute) {
				s.look(now, sample(kind))
			}
			want := 7
			if slices.Contains([]Kind{Expires, RolloverReady, ResetLimit}, kind) {
				want = 1
			}
			if len(s.sent) != want {
				t.Errorf("sent %d messages in a week, want %d", len(s.sent), want)
			}
			for i := 1; i < len(s.at); i++ {
				if s.at[i].Sub(s.at[i-1]) < day {
					t.Errorf("two messages at %s and %s", s.at[i-1], s.at[i])
				}
			}
			solved := s.look(start.Add(week)).Solved
			if wantSolved := kind != ResetLimit; (len(solved) == 1) != wantSolved {
				t.Errorf("at the end, solved is %v", solved)
			}
			if d := s.look(start.Add(week + time.Minute)); !d.Empty() {
				t.Errorf("a second message that it is over: %+v", d)
			}
		})
	}
}

// A problem that comes and goes each hour sends one alert a day, and says once for
// each that it is over.
func TestComesAndGoes(t *testing.T) {
	var s sender
	for hour := range 7 * 24 {
		now := start.Add(time.Duration(hour) * time.Hour)
		if hour%2 == 0 {
			s.look(now, sample(RunFailed))
		} else {
			s.look(now)
		}
	}
	alerts, over := 0, 0
	for _, d := range s.sent {
		alerts += len(d.New) + len(d.Again)
		over += len(d.Solved)
	}
	if alerts != 7 || over != 7 {
		t.Errorf("sent %d alerts and %d times that it is over, want 7 of each", alerts, over)
	}
}

func TestDailyNearTheDeadline(t *testing.T) {
	var s sender
	p := sample(Expires) // 25 days
	for now := start; now.Before(start.Add(27 * day)); now = now.Add(time.Hour) {
		s.look(now, p)
	}
	var days []int
	for _, at := range s.at {
		days = append(days, int(at.Sub(start)/day))
	}
	if want := []int{0, 7, 14, 18, 19, 20, 21, 22, 23, 24, 25, 26}; !slices.Equal(days, want) {
		t.Errorf("sent on days %v, want %v", days, want)
	}
}

func TestNext(t *testing.T) {
	var s sender
	d := s.look(start, sample(PlanWaits), sample(RunFailed))
	if len(s.sent) != 1 || len(d.New) != 2 || d.New[0].Kind != RunFailed {
		t.Errorf("two problems at once: %+v", d)
	}
	// A newer plan is the same problem. Another credential is not.
	newer, other := sample(PlanWaits), sample(Expires)
	newer.Plan = 8
	other.Credential = DashboardSecret
	if d := s.look(start.Add(time.Hour), newer, sample(RunFailed), sample(Expires), other); len(d.New) != 2 || len(d.Again)+len(d.Solved) != 0 {
		t.Errorf("an hour later: %+v", d)
	}
	// Another person at the limit is news, but not on the same day.
	s = sender{}
	s.look(start, sample(ResetLimit))
	second := Problem{Kind: ResetLimit, At: start.Add(2 * time.Hour)}
	if d := s.look(start.Add(3*time.Hour), second); !d.Empty() {
		t.Errorf("the limit twice on one day: %+v", d)
	}
	if d := s.look(start.Add(day), second); len(d.New) != 1 {
		t.Errorf("the limit on the next day: %+v", d)
	}
	// The clock was years ahead when the last alert went out.
	s = sender{states: []State{{Kind: RunFailed, SentAt: start.AddDate(5, 0, 0), Open: true}}}
	if d := s.look(start, sample(RunFailed)); len(d.Again) != 1 {
		t.Errorf("after the clock was wrong: %+v", d)
	}
}

func TestWaited(t *testing.T) {
	zone, err := time.LoadLocation("America/Detroit")
	if err != nil {
		t.Fatal(err)
	}
	at := func(text string) time.Time {
		t.Helper()
		when, err := time.ParseInLocation("2006-01-02 15:04", text, zone)
		if err != nil {
			t.Fatal(err)
		}
		return when
	}
	school := []time.Weekday{1, 2, 3, 4, 5}
	every := []time.Weekday{0, 1, 2, 3, 4, 5, 6}
	for _, tt := range []struct {
		since, now string
		days       []time.Weekday
		want       time.Duration
	}{
		{"2027-03-05 05:00", "2027-03-06 17:00", every, 36 * time.Hour},   // Friday to Saturday
		{"2027-03-05 05:00", "2027-03-08 17:00", school, 36 * time.Hour},  // Friday to Monday
		{"2027-03-05 05:00", "2027-03-07 23:00", school, 19 * time.Hour},  // still the weekend
		{"2027-03-13 12:00", "2027-03-14 12:00", every, 23 * time.Hour},   // the clocks go forward
		{"2027-11-06 12:00", "2027-11-07 12:00", every, 25 * time.Hour},   // and back
		{"2027-03-08 05:00", "2027-03-08 04:00", every, 0},                // the clock was set back
		{"2027-03-01 00:00", "2027-03-15 00:00", school, 240 * time.Hour}, // two weeks
	} {
		if got := Waited(at(tt.since), at(tt.now), zone, tt.days); got != tt.want {
			t.Errorf("from %s to %s: %s, want %s", tt.since, tt.now, got, tt.want)
		}
	}
	havana, err := time.LoadLocation("America/Havana") // where the clocks skip midnight
	if err != nil {
		t.Fatal(err)
	}
	since := time.Date(2027, 3, 13, 12, 0, 0, 0, havana)
	if got := Waited(since, since.Add(36*time.Hour), havana, every); got != 36*time.Hour {
		t.Errorf("over a skipped midnight: %s", got)
	}
}

// A problem has no place for a name or an error.
func TestProblemHoldsNoText(t *testing.T) {
	typ := reflect.TypeFor[Problem]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		switch field.Type {
		case reflect.TypeFor[Kind](), reflect.TypeFor[Credential](), reflect.TypeFor[int](), reflect.TypeFor[int64](), reflect.TypeFor[bool](), reflect.TypeFor[time.Time]():
		default:
			t.Errorf("%s is a %s, which could hold something about a student", field.Name, field.Type)
		}
	}
	// A made-up kind or credential is not repeated either.
	w := Writer{Zone: time.UTC}
	m := w.Write(start, Due{New: []Problem{{Kind: "Ada Lovelace", Credential: "ada"}, {Kind: Expires, Credential: "ada"}}}, nil)
	if text := m.Title + m.Text(); strings.Contains(strings.ToLower(text), "ada") {
		t.Errorf("the message repeats an unknown name:\n%s", text)
	}
}

func TestMessages(t *testing.T) {
	for _, dashboard := range []string{"", "https://e.example.org"} {
		w := Writer{Dashboard: dashboard, Zone: time.UTC}
		for _, kind := range kinds {
			for _, d := range []Due{{New: []Problem{sample(kind)}}, {Again: []Problem{sample(kind)}}, {Solved: []Problem{{Kind: kind, Credential: sample(kind).Credential}}}} {
				if len(d.Solved) > 0 && kind == ResetLimit {
					continue
				}
				m := w.Write(start, d, nil)
				item := m.Items[0]
				if m.Title == "" || item.Title == "" || item.Text == "" || item.Title == "A problem" || (item.ToDo == "") != (item.Status == StatusSolved) {
					t.Errorf("%s: incomplete message %+v", kind, m)
				}
				if dashboard == "" && item.Link != "" {
					t.Errorf("%s: a link without a dashboard", kind)
				}
				if strings.Contains(m.Text(), "%!") || strings.Contains(m.Text(), "0001") {
					t.Errorf("%s: %s", kind, m.Text())
				}
			}
		}
	}
	w := Writer{Dashboard: "https://e.example.org", Zone: time.UTC}
	first := w.Write(start, Due{New: []Problem{sample(PlanWaits), sample(Expires)}, Solved: []Problem{{Kind: NoExport}}}, nil)
	const want = `A plan needs approval
Plan 7 has 1234 changes and waits until a person approves or rejects it. None of them are made before that.
What to do: Look at it on the dashboard.
https://e.example.org/plans/7

The certificate of the Entra app expires soon
The certificate of the Entra app expires on April 2, 2027.
What to do: Add a new certificate to the app in Entra, then store it with "enrollwright secrets set entra-certificate".

Solved: No new export has arrived
An export has arrived.

Enrollwright sends at most one alert a day for each problem, and one when it is over.
`
	if first.Title != "2 problems need attention" || first.Text() != want {
		t.Errorf("got %q\n%s", first.Title, first.Text())
	}
	expired := sample(Expires)
	expired.Deadline = start
	if m := w.Write(start, Due{New: []Problem{expired}}, nil); m.Title != "The certificate of the Entra app has expired" {
		t.Errorf("got %q", m.Title)
	}

	// Trying again keeps the ID, and the next message has another.
	d := Due{New: []Problem{sample(RunFailed)}}
	sent := []State{{Kind: RunFailed, SentAt: start, Open: true}}
	a, b := w.Write(start, d, nil), w.Write(start.Add(time.Hour), d, nil)
	c, e := w.Write(start, Due{Again: d.New}, sent), w.Write(start, Due{Solved: d.New}, sent)
	if a.ID != b.ID || a.ID == c.ID || c.ID == e.ID || a.ID == e.ID {
		t.Errorf("the IDs are %s, %s, %s and %s", a.ID, b.ID, c.ID, e.ID)
	}
}
