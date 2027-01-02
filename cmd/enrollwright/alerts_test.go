// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/alert/mail"
	"github.com/wielandtech-labs/enrollwright/internal/alert/webhook"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// outbox is in place of the mail server and the webhook.
type outbox struct {
	t       *testing.T
	mu      sync.Mutex
	deliver func(ctx context.Context) error // nil if everything arrives
	tries   []alert.Message
	arrived []alert.Message
}

func (o *outbox) Send(ctx context.Context, m alert.Message) error {
	o.mu.Lock()
	o.tries = append(o.tries, m)
	deliver := o.deliver
	o.mu.Unlock()
	if deliver != nil {
		if err := deliver(ctx); err != nil {
			return err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.arrived = append(o.arrived, m)
	return nil
}

func (o *outbox) fail(deliver func(context.Context) error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deliver = deliver
}

// take returns what arrived since the last call, as "time: kind status" for each item.
func (o *outbox) take() []string {
	o.t.Helper()
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		o.t.Fatal(err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var got []string
	for _, m := range o.arrived {
		for _, item := range m.Items {
			got = append(got, fmt.Sprintf("%s: %s %s", m.At.In(zone).Format("Jan 2 15:04"), item.Kind, item.Status))
		}
	}
	o.arrived = nil
	return got
}

func (o *outbox) want(want ...string) {
	o.t.Helper()
	if got := o.take(); !slices.Equal(got, want) {
		o.t.Errorf("the alerts are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// catchAlerts turns alerts on in the settings and keeps them. When the test ends, it
// looks for students in every one of them.
func (d *district) catchAlerts(more string) *outbox {
	d.t.Helper()
	settings := strings.ReplaceAll(readFile(d.t, d.settings), "\r\n", "\n")
	before, after, _ := strings.Cut(settings, testSchedule)
	write(d.t, d.settings, before+"\nalerts: {webhook: 'https://example.org/hook'"+more+"}"+testSchedule+after)
	o := &outbox{t: d.t}
	real := openSender
	openSender = func(string, *config.Alerts, string) (alert.Sender, error) { return o, nil }
	d.t.Cleanup(func() { openSender = real })
	return o
}

// privateTexts returns everything in the exports and the directory that could tell who
// a student is.
func privateTexts(t *testing.T, d *district) []string {
	t.Helper()
	private := map[string]bool{}
	columns := []string{"Student_Number", "First_Name", "Middle_Name", "Last_Name", "student_number", "username", "email", "password_hash"}
	var tables []string // the exports are in the archive
	err := filepath.WalkDir(d.folder, func(path string, _ fs.DirEntry, err error) error {
		if strings.Contains(filepath.Base(path), ".csv") && filepath.Ext(path) != ".lock" {
			tables = append(tables, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range tables {
		table := csv.NewReader(strings.NewReader(readFile(t, path)))
		table.FieldsPerRecord = -1
		rows, err := table.ReadAll()
		if err != nil {
			t.Fatal(path, err)
		}
		if len(rows) == 0 {
			continue
		}
		for i, column := range rows[0] {
			for _, row := range rows[1:] {
				if slices.Contains(columns, column) && i < len(row) && row[i] != "" {
					private[row[i]] = true
				}
			}
		}
	}
	if len(private) < 30 {
		t.Fatalf("only %d texts to look for", len(private))
	}
	return slices.Sorted(maps.Keys(private))
}

// wantNoStudents looks for everything in the export and the directory that could
// tell who a student is, and for the extra texts, in every message and in the log of
// the service.
func (o *outbox) wantNoStudents(d *district, log string, extra ...string) {
	o.t.Helper()
	private := append(privateTexts(o.t, d), extra...)
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.tries) == 0 {
		o.t.Fatal("no alert was sent")
	}
	for _, text := range private {
		word := regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(text) + `($|[^\pL\pN])`)
		for _, m := range o.tries {
			if all := fmt.Sprintf("%+v\n%s", m, m.Text()); word.MatchString(all) {
				o.t.Errorf("an alert has %q from a student:\n%s", text, all)
			}
		}
		if word.MatchString(log) {
			o.t.Errorf("the log has %q from a student:\n%s", text, log)
		}
	}
}

// skip lets time pass while the service is stopped, which is quick.
func (d *scheduled) skip(length time.Duration) {
	d.t.Helper()
	d.stop()
	time.Sleep(length)
	d.serve()
}

func TestAlertsAboutRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30', '12:30', '13:30', '14:30', '15:30'], auto_apply: true}")
		o := d.catchAlerts(", no_export_hours: 72")
		d.target(0, "enable", "google")
		real, err := file.Open("google", d.directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = real.Close() }()
		memoryFiles.Store(d.directory, &brokenDirectory{Connector: real})
		defer memoryFiles.Delete(d.directory)

		d.receive("01-spring.csv")
		d.serve()
		d.wait(time.Hour)
		o.want("Mar 1 12:30: run_partial new")

		d.receive("01-spring.csv")
		memoryFiles.Store(d.directory, &brokenDirectory{Connector: real, list: true})
		d.wait(time.Hour)
		o.want("Mar 1 13:30: run_failed new", "Mar 1 13:30: run_partial solved")

		// The run before it still failed, as far as anyone knows, so that isn't solved.
		write(t, d.export, "Student_Number\n001001,Alex,Smith\n")
		d.wait(time.Hour)
		o.want("Mar 1 14:30: export_rejected new")

		memoryFiles.Store(d.directory, struct{ core.Connector }{real}) // a run may not close it
		d.receive("01-spring.csv")
		d.wait(time.Hour)
		o.want("Mar 1 15:30: run_failed solved", "Mar 1 15:30: export_rejected solved")

		// No run replaces the plan before it expires. That doesn't solve anything.
		d.schedule("{times: ['05:30'], auto_apply: true}")
		d.receiveMany()
		d.wait(time.Minute)
		d.skip(13*time.Hour + 20*time.Minute)
		d.wait(39 * time.Minute)
		o.want("Mar 2 05:30: plan_needs_approval new")
		d.schedule("{on_new_export: true}")
		d.skip(23*time.Hour + 20*time.Minute)
		d.wait(40 * time.Minute)
		o.want("Mar 3 05:30: plan_needs_approval ongoing")
		if last := o.tries[len(o.tries)-1].Text(); !strings.Contains(last, "expired before anyone approved it") {
			t.Errorf("the plan has expired:\n%s", last)
		}
		d.plan(11, "create")
		d.wait(time.Hour)
		d.plan(0, "approve", fmt.Sprint((&school{district: d.district}).lastPlan()), "--reason", "new school")
		d.wait(time.Minute)
		o.want("Mar 3 07:00: plan_needs_approval solved")

		// Another command doesn't let go of the database.
		d.receiveMany()
		d.schedule("{times: ['08:30']}")
		db, err := store.OpenExisting(t.Context(), d.db)
		if err != nil {
			t.Fatal(err)
		}
		d.wait(3 * time.Hour)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		d.wait(2 * time.Minute)
		d.stop()
		o.want("Mar 3 09:30: run_blocked new", "Mar 3 10:02: run_blocked solved")
		o.wantNoStudents(d.district, d.log.String(), "Secretname")
	})
}

// An export counts when it arrives, also if it is the same as before.
func TestNoNewExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newScheduled(t, "{times: ['05:30']}")
		o := d.catchAlerts(", export_days: [mon, tue, wed, thu, fri]")
		sleepUntil(2027, time.March, 5) // a Friday at 12:00
		d.receive("01-spring.csv")
		d.serve()
		d.wait(5 * time.Minute)
		d.stop()
		time.Sleep(84*time.Hour - 6*time.Minute)
		d.serve() // a restart doesn't start the time again
		o.want()
		d.wait(2 * time.Minute)
		o.want("Mar 9 00:00: no_export new")
		d.stop()
		d.serve()
		d.wait(time.Hour)
		o.want() // nor the day of the alert
		d.receive("01-spring.csv")
		d.wait(time.Minute)
		o.want("Mar 9 01:01: no_export solved")
		d.stop()
	})
}

func TestAlertsAboutTheRollover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSchool(t, "")
		s.start()
		s.moveUp()
		s.settle(time.July, 7) // and 8
		d := &scheduled{district: s.district, log: &syncBuffer{}}
		d.schedule("{times: ['05:30']}")
		o := d.catchAlerts("")
		d.serve()
		d.wait(time.Hour)
		d.stop()
		o.want("Jul 8 13:00: rollover_ready new")
		sleepUntil(2027, time.August, 27) // in the last week, each day
		s.export()
		d.serve()
		d.wait(time.Minute)
		d.skip(24*time.Hour - 2*time.Minute)
		d.wait(5 * time.Minute)
		d.stop()
		o.want("Aug 27 13:00: rollover_ready ongoing", "Aug 28 13:00: rollover_ready ongoing")
		sleepUntil(2027, time.September, 1)
		s.export()
		d.serve()
		d.wait(time.Hour)
		d.stop()
		o.want("Sep 1 13:00: rollover_missed new", "Sep 1 13:00: rollover_ready solved")
		o.wantNoStudents(d.district, d.log.String())
	})
}

func TestAlertAboutTheResetLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, work, _ := newDesk(t)
		d := &dashboardRuns{scheduled: &scheduled{district: s.district, log: &syncBuffer{}}, files: work.files, monitored: true}
		d.schedule("{times: ['05:30']}")
		o := d.catchAlerts(", no_export_hours: 300")
		d.start()
		who := helpdesk.Person{Name: "desk@example.org", ID: "Google 1", Scope: helpdesk.Scope{Schools: []string{"300"}}}
		var passwords []string
		for range 3 { // resets_per_hour
			r, err := work.Reset(t.Context(), who, pupil)
			if err != nil {
				t.Fatal(err)
			}
			passwords = append(passwords, r.Password.Reveal())
		}
		d.wait(time.Minute)
		if _, err := work.Reset(t.Context(), who, pupil); !errors.Is(err, helpdesk.ErrLimit) {
			t.Fatal(err)
		}
		d.wait(time.Hour)
		d.stop()
		time.Sleep(24 * time.Hour)
		d.start()
		d.wait(5 * time.Minute)
		d.stop()
		if got := o.take(); len(got) != 1 || !strings.HasSuffix(got[0], "password_reset_limit new") {
			t.Errorf("want one alert and nothing when it is over: %q", got)
		}
		o.wantNoStudents(d.district, d.log.String(), append(passwords, "desk@example.org", "Mei Li")...)
	})
}

// Whatever happens to an alert, the runs are the same and take as long.
func TestAlertsNeverStopARun(t *testing.T) {
	var want string
	for _, tt := range []struct {
		name    string
		deliver func(context.Context) error
		tries   int // in 2.5 hours
	}{
		{"arrives", nil, 1},
		{"fails", func(context.Context) error { return errors.New("refused") }, 6}, // after 0, 5, 15, 35, 75 and 135 minutes
		{"hangs", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 1},
		{"is unclear", func(context.Context) error { return &alert.Unsure{Err: errors.New("no answer")} }, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newScheduled(t, "{on_new_export: true, auto_apply: true}")
				o := d.catchAlerts(", expires: {smtp-password: 2027-03-03}")
				o.fail(tt.deliver)
				d.target(0, "enable", "google")
				d.serve()
				d.wait(10 * time.Second) // so that no check is just looking when an export comes
				d.receive("01-spring.csv")
				d.wait(time.Hour)
				d.receive("02-transfers.csv")
				d.wait(90 * time.Minute)
				d.stop()
				got := regexp.MustCompile(`pbkdf2[^,]*`).ReplaceAllString(readFile(t, d.directory), "")
				for _, r := range d.runs() {
					got += fmt.Sprintln(r.Reason, r.Outcome, r.StartedAt, r.FinishedAt)
				}
				if want == "" {
					want = got
				}
				if got != want || strings.Count(got, "applied") != 2 {
					t.Errorf("the runs are\n%s\nwant\n%s\nlog:\n%s", got, want, d.log)
				}
				if len(o.tries) != tt.tries {
					t.Errorf("%d tries, want %d", len(o.tries), tt.tries)
				}
				for _, m := range o.tries {
					if m.ID != o.tries[0].ID {
						t.Errorf("another try has another ID, so it can't be told apart from a new message")
					}
				}
			})
		})
	}
}

// The home page says so, and the alert comes when the way is clear again.
func TestAlertsThatDontArrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.monitored = true
		d.receive("01-spring.csv")
		o := d.catchAlerts(", expires: {smtp-password: 2027-03-03}")
		o.fail(func(context.Context) error { return errors.New("the mail server is gone") })
		d.start()
		d.wait(30 * time.Minute)
		d.signIn()
		const warning = "Alerts don't arrive to the webhook since March 1 at 12:00."
		d.page("/", warning)
		d.stop()
		d.start()
		d.wait(time.Minute)
		d.page("/", warning[:30])
		o.fail(nil)
		d.wait(10 * time.Minute)
		if text := d.page("/"); strings.Contains(text, "Alerts don't arrive") {
			t.Error("the home page still warns")
		}
		if got := o.take(); len(got) != 1 {
			t.Errorf("got %q, want the alert once", got)
		}
		if n := strings.Count(d.log.String(), "An alert could not be sent (webhook): the mail server is gone."); n != 2 { // one for each start
			t.Errorf("said %d times why:\n%s", n, d.log)
		}
		d.stop()
	})
}

func TestHealthOfTheService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDashboardRuns(t, newScheduled(t, "{times: ['05:30']}"))
		d.monitored = true
		want := func(when string, healthy bool) {
			t.Helper()
			if got := d.runs.watch.healthy(); got != healthy {
				t.Errorf("%s: healthy is %v", when, got)
			}
		}
		d.start()
		want("at the start", true)
		d.wait(10 * time.Minute)
		want("later", true)
		good := readFile(t, d.settings)
		write(t, d.settings, good+"\nunknown: 1\n")
		d.wait(time.Minute)
		want("with a mistake in the settings", false)
		write(t, d.settings, good)
		d.wait(time.Minute)
		want("without it", true)
		if err := os.Rename(d.db, d.db+".away"); err != nil {
			t.Fatal(err)
		}
		d.wait(time.Minute)
		want("without the database", false)
		if err := os.Rename(d.db+".away", d.db); err != nil {
			t.Fatal(err)
		}
		d.wait(time.Minute)
		want("with it", true)
		d.stop()
		time.Sleep(silentFor)
		want("when nothing moves", false)
	})
}

// The credentials come from the secrets folder, and only if they are needed.
func TestOpenSender(t *testing.T) {
	d := newPatient(t, "")
	folder := filepath.Join(d.folder, "secrets")
	settings := &config.Alerts{Email: &config.AlertEmail{Host: "mail.example.org", Port: 587, From: "e@example.org", To: []string{"it@example.org"}}, Webhook: "https://example.org/hook"}
	if s, err := openSender(channelEmail, settings, folder); err != nil || !s.(*mail.Sender).Password.IsZero() {
		t.Errorf("email without a sign-in: %+v, %v", s, err)
	}
	settings.Email.Username = "robot"
	for channel, name := range map[string]string{channelEmail: config.SMTPPasswordName, channelWebhook: config.WebhookSecretName} {
		if _, err := openSender(channel, settings, folder); err == nil || !strings.Contains(err.Error(), "enrollwright secrets set "+name) {
			t.Errorf("%s without its credential: %v", channel, err)
		}
	}
	d.secret(config.SMTPPasswordName, madeUpSecret)
	d.secret(config.WebhookSecretName, "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if s, err := openSender(channelEmail, settings, folder); err != nil || s.(*mail.Sender).Password.Reveal() != madeUpSecret || s.(*mail.Sender).Username != "robot" {
		t.Errorf("email: %v", err)
	}
	if s, err := openSender(channelWebhook, settings, folder); err != nil || s.(*webhook.Sender).URL != settings.Webhook {
		t.Errorf("webhook: %v", err)
	}
}
