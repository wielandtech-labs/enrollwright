// SPDX-License-Identifier: AGPL-3.0-or-later

package alert

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Credential names one of the credentials in the secrets folder.
type Credential string

// The credentials that can expire.
const (
	EntraCertificate     Credential = "entra-certificate"
	DashboardCertificate Credential = "dashboard-tls-key"
	DashboardSecret      Credential = "dashboard-client-secret"
	ADPassword           Credential = "active-directory-password"
	GoogleKey            Credential = "google-service-account"
	SMTPPassword         Credential = "smtp-password"
	WebhookSecret        Credential = "alert-webhook-secret"
)

var credentials = map[Credential]string{
	EntraCertificate:     "The certificate of the Entra app",
	DashboardCertificate: "The dashboard's certificate",
	DashboardSecret:      "The client secret of the dashboard's sign-in",
	ADPassword:           "The password of the Active Directory service account",
	GoogleKey:            "The key of the Google service account",
	SMTPPassword:         "The password for the mail server",
	WebhookSecret:        "The key that signs the webhook",
}

// String describes the credential. It never repeats an unknown name.
func (c Credential) String() string {
	if text := credentials[c]; text != "" {
		return text
	}
	return "A credential"
}

// ReadFromFile reports whether Enrollwright reads the date in the certificate itself.
func (c Credential) ReadFromFile() bool { return c == EntraCertificate || c == DashboardCertificate }

// fix says how to replace a credential.
func (c Credential) fix(restart bool) string {
	switch {
	case restart:
		return "The new certificate is there already. Restart Enrollwright to use it."
	case c == DashboardCertificate:
		return "Put the new certificate where dashboard.certificate says, store its private key with \"enrollwright secrets set dashboard-tls-key\", and restart Enrollwright."
	case c == EntraCertificate:
		return "Add a new certificate to the app in Entra, then store it with \"enrollwright secrets set entra-certificate\"."
	case credentials[c] == "":
		return "Replace it, then store it with \"enrollwright secrets set\"."
	}
	text := fmt.Sprintf("Make a new one, store it with \"enrollwright secrets set %s\", and correct its date under alerts.expires in the settings.", c)
	if c == DashboardSecret {
		text += " Then restart Enrollwright."
	}
	return text
}

// Status says where a problem stands.
type Status string

// The known statuses.
const (
	StatusNew    Status = "new"
	StatusAgain  Status = "ongoing"
	StatusSolved Status = "solved"
)

// Item is one problem as people read it.
type Item struct {
	Kind       Kind       `json:"kind"`
	Credential Credential `json:"credential,omitempty"`
	Status     Status     `json:"status"`
	Title      string     `json:"title"`
	Text       string     `json:"text"`
	ToDo       string     `json:"to_do,omitempty"`
	Link       string     `json:"link,omitempty"` // empty without a dashboard
}

// Message is one alert, for every channel.
type Message struct {
	ID    string    `json:"-"` // the same if the same message is tried again
	At    time.Time `json:"-"`
	Title string    `json:"title"`
	Items []Item    `json:"items"`
}

// Sender sends messages. An error that is an *Unsure means that the message may have
// arrived all the same.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// Unsure is the error for a message that may have arrived, or that reached only some
// people. It is not sent again, because that could repeat it.
type Unsure struct{ Err error }

func (u *Unsure) Error() string { return "it may not have reached everyone: " + u.Err.Error() }

func (u *Unsure) Unwrap() error { return u.Err }

// Writer turns problems into messages.
type Writer struct {
	Dashboard string // its address, or empty
	Zone      *time.Location
}

// Write makes the message for what is due. Before is what Next was given.
func (w Writer) Write(now time.Time, d Due, before []State) Message {
	m := Message{At: now}
	add := func(problems []Problem, status Status) {
		for _, p := range problems {
			m.Items = append(m.Items, w.item(now, p, status))
		}
	}
	add(d.New, StatusNew)
	add(d.Again, StatusAgain)
	add(d.Solved, StatusSolved)
	waiting := len(d.New) + len(d.Again)
	switch {
	case waiting == 1:
		m.Title = m.Items[0].Title
	case waiting > 1:
		m.Title = fmt.Sprintf("%d problems need attention", waiting)
	case len(m.Items) == 1:
		m.Title = "Solved: " + m.Items[0].Title
	default:
		m.Title = fmt.Sprintf("%d problems are solved", len(m.Items))
	}
	// The same problems after the same earlier alerts are the same message.
	hash := sha256.New()
	for _, item := range m.Items {
		_, _ = fmt.Fprintf(hash, "%s %s %s\n", item.Status, item.Kind, item.Credential)
	}
	for _, s := range before {
		_, _ = fmt.Fprintf(hash, "%s %s %d %t\n", s.Kind, s.Credential, s.SentAt.UnixMilli(), s.Open)
	}
	if len(before) == 0 {
		_, _ = fmt.Fprintf(hash, "first alert on %s", now.UTC().Format(time.DateOnly))
	}
	m.ID = "msg_" + hex.EncodeToString(hash.Sum(nil))[:32]
	return m
}

// Test is a message that shows that alerts arrive.
func Test(now time.Time) Message {
	return Message{ID: fmt.Sprintf("msg_test_%d", now.UnixNano()), At: now, Title: "Test message",
		Items: []Item{{Kind: "test", Status: StatusNew, Title: "Test message", Text: "Alerts from Enrollwright arrive here. Someone asked for this message with \"enrollwright doctor --send-test\".", ToDo: "Nothing."}}}
}

func (w Writer) item(now time.Time, p Problem, status Status) Item {
	item := Item{Kind: p.Kind, Credential: p.Credential, Status: status}
	// Page is where to look on the dashboard, and command says it for the server.
	var page, command, solved string
	switch p.Kind {
	case RunFailed:
		item.Title, page, command = "A run failed", "/runs", "look at the messages of the service"
		item.Text = "The latest run of Enrollwright failed, so new students may have no accounts yet."
		solved = "A later run did not fail."
	case RunPartial:
		item.Title, page, command = "A run did not make all of its changes", "/runs", fmt.Sprintf("run \"enrollwright plan show %d\"", p.Plan)
		item.Text = fmt.Sprintf("Some changes of plan %d were not made.", p.Plan)
		solved = "A later run made all of its changes, or a new plan has the rest."
	case RunBlocked:
		item.Title, command = "Runs can't start", "run \"enrollwright doctor\""
		item.Text = "For more than an hour, no run could start or do its work. The settings may have a mistake, or another Enrollwright command may still be using the database."
		solved = "Runs can start again."
	case ExportRejected:
		item.Title, page, command = "An export was rejected", "/runs", "look at the messages of the service"
		item.Text = "Enrollwright refused the latest export from the SIS. The students from the last good import are kept, and no account was changed because of the export."
		solved = "An export was imported."
	case NoExport:
		item.Title = "No new export has arrived"
		item.ToDo = "Check that the SIS still makes the export, and that it reaches the folder in source.path."
		item.Text = fmt.Sprintf("No export has arrived from the SIS for %d hours, not counting days without exports. Enrollwright goes on with the students it has.", p.Hours)
		solved = "An export has arrived."
	case RolloverMissed:
		item.Title, page, command = "The rollover was missed", "/rollover", "run \"enrollwright rollover status\""
		item.Text = fmt.Sprintf("The window for the rollover of %d closed, and nobody approved it. Changes that depend on the grade still wait, and no student was moved.", p.Year)
		solved = "The rollover is done, or someone ended it."
	case PlanWaits:
		item.Title, page, command = "A plan needs approval", fmt.Sprintf("/plans/%d", p.Plan), fmt.Sprintf("run \"enrollwright plan show %d\"", p.Plan)
		item.Text = fmt.Sprintf("Plan %d has %d changes and waits until a person approves or rejects it. None of them are made before that.", p.Plan, p.Changes)
		if p.Expired {
			item.Text = fmt.Sprintf("Plan %d has %d changes that need approval, but it expired before anyone approved it. None of them were made. The next run makes a new plan.", p.Plan, p.Changes)
		}
		solved = "No plan waits for approval any more."
	case Expires:
		item.Title = p.Credential.String() + " expires soon"
		item.Text = p.Credential.String() + " expires on " + p.Deadline.In(w.Zone).Format("January 2, 2006") + "."
		if !p.Deadline.After(now) {
			item.Title = p.Credential.String() + " has expired"
			item.Text = p.Credential.String() + " expired on " + p.Deadline.In(w.Zone).Format("January 2, 2006") + "."
		}
		item.ToDo = p.Credential.fix(p.Restart)
		solved = "There is a new one."
	case RolloverReady:
		item.Title, page, command = "The rollover is ready", "/rollover", "run \"enrollwright rollover preview\""
		item.Text = fmt.Sprintf("The SIS has moved to the new school year, so someone can preview and approve the rollover of %d. The window closes on %s.",
			p.Year, p.Deadline.In(w.Zone).Format("January 2"))
		solved = "The rollover no longer waits for approval."
	case ResetLimit:
		item.Title, page, command = "Someone reached the limit on password resets", "/audit", "run \"enrollwright audit search\""
		item.Text = "One person reset as many passwords as the settings allow in an hour. That can be a busy day, or someone else using their account."
	default:
		item.Title, command = "A problem", "run \"enrollwright doctor\""
		item.Text = "Enrollwright found a problem."
		solved = "The problem is over."
	}
	if status == StatusSolved {
		if p.Kind == Expires {
			item.Title = p.Credential.String()
		}
		item.Text, item.ToDo = solved, ""
		return item
	}
	if item.ToDo == "" {
		item.ToDo = "On the server, " + command + "."
	}
	if w.Dashboard != "" && page != "" {
		item.Link = w.Dashboard + page
		item.ToDo = "Look at it on the dashboard."
	}
	return item
}

// Text is the message as plain text.
func (m Message) Text() string {
	var b strings.Builder
	for i, item := range m.Items {
		if i > 0 {
			b.WriteString("\n")
		}
		switch item.Status {
		case StatusAgain:
			b.WriteString("Still there: ")
		case StatusSolved:
			b.WriteString("Solved: ")
		}
		b.WriteString(item.Title + "\n" + item.Text + "\n")
		if item.ToDo != "" {
			b.WriteString("What to do: " + item.ToDo + "\n")
		}
		if item.Link != "" {
			b.WriteString(item.Link + "\n")
		}
	}
	b.WriteString("\nEnrollwright sends at most one alert a day for each problem, and one when it is over.\n")
	return b.String()
}
