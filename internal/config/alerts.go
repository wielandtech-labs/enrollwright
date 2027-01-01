// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Alerts says whom the service tells about problems, and when.
type Alerts struct {
	Email   *AlertEmail // nil if there is no email
	Webhook string      // an https:// address; empty if there is none

	// NoExportHours is how long an export may take to arrive. Only hours on
	// ExportDays count.
	NoExportHours int
	ExportDays    []time.Weekday // at least one, without repeats

	// Expires has the last day of credentials that don't say it themselves, by their
	// names in the secrets folder. Each is midnight UTC.
	Expires map[string]time.Time
}

// AlertEmail says how to send email.
type AlertEmail struct {
	Host     string
	Port     int
	From     string
	To       []string // at least one
	Username string   // empty for a server that needs no password
}

// The credentials that alerts need in the secrets folder.
const (
	SMTPPasswordName  = "smtp-password"
	WebhookSecretName = "alert-webhook-secret"
)

const (
	defaultNoExportHours = 36
	maxNoExportHours     = 14 * 24
)

// expiring are the credentials whose last day a person can write down.
var expiring = []string{"active-directory-password", "alert-webhook-secret", "dashboard-client-secret", "google-service-account", "smtp-password"}

// readable are those that Enrollwright reads the date of.
var readable = []string{"entra-certificate", "dashboard-tls-key"}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"} // in the order of time.Weekday

func (c *checker) alerts(root *section, out *Settings) {
	node := root.fields["alerts"]
	if node == nil {
		return
	}
	a := Alerts{NoExportHours: defaultNoExportHours}
	s := root.section("alerts", "email", "webhook", "no_export_hours", "export_days", "expires")
	if s.fields["email"] != nil {
		a.Email = alertEmail(s)
	}
	optional(s, "webhook", "an address that starts with https://, without a name or password in it", &a.Webhook, parseWebhook)
	if s.fields["email"] == nil && s.fields["webhook"] == nil && !s.broken {
		c.add(node.Line, "alerts", "nobody would get an alert; add email or webhook")
	}
	optional(s, "no_export_hours", fmt.Sprintf("a whole number from 1 to %d", maxNoExportHours), &a.NoExportHours, func(s string) (int, bool) {
		n, ok := parseCount(s)
		return n, ok && n >= 1 && n <= maxNoExportHours
	})
	const days = "a list of days, such as [mon, tue, wed, thu, fri]"
	for _, item := range s.list("export_days", days, s.fields["export_days"] != nil) {
		day, ok := value(c, item.node, item.path, "one of "+strings.Join(weekdays, ", "), parseWeekday)
		switch {
		case !ok:
		case slices.Contains(a.ExportDays, day):
			c.add(item.node.Line, item.path, "already listed; list each day once")
		default:
			a.ExportDays = append(a.ExportDays, day)
		}
	}
	if s.fields["export_days"] == nil {
		for day := range time.Weekday(7) {
			a.ExportDays = append(a.ExportDays, day)
		}
	}
	slices.Sort(a.ExportDays)
	if s.fields["expires"] != nil {
		a.Expires = map[string]time.Time{}
		dates := s.section("expires", slices.Concat(expiring, readable)...)
		for _, name := range readable {
			if n := dates.fields[name]; n != nil {
				c.add(n.Line, dates.join(name), "Enrollwright reads the date of this certificate itself; remove this line")
			}
		}
		for _, name := range expiring {
			var date time.Time
			if optional(dates, name, "its last day, such as 2028-06-30", &date, parseDate) && !date.IsZero() {
				a.Expires[name] = date
			}
		}
	}
	out.Alerts = &a
}

func alertEmail(s *section) *AlertEmail {
	e := AlertEmail{Port: 587}
	m := s.section("email", "server", "from", "to", "username")
	var server netAddress
	required(m, "server", "the name of a mail server, such as smtp-relay.gmail.com, and a port if it isn't 587, such as mail.example.org:25", &server, parseServer)
	if server.port != 0 {
		e.Port = server.port
	}
	e.Host = server.host
	const address = "an email address, such as it@example.org"
	required(m, "from", address, &e.From, parseMailAddress)
	for _, item := range m.list("to", "a list of one or more email addresses", true) {
		if to, ok := value(s.c, item.node, item.path, address, parseMailAddress); ok && !slices.Contains(e.To, to) {
			e.To = append(e.To, to)
		}
	}
	optional(m, "username", "the name that the mail server knows Enrollwright by. Store its password with 'enrollwright secrets set "+SMTPPasswordName+"'",
		&e.Username, parseTrimmed)
	return &e
}

type netAddress struct {
	host string
	port int
}

func parseServer(s string) (netAddress, bool) {
	a := netAddress{host: strings.ToLower(s)}
	if host, port, err := net.SplitHostPort(a.host); err == nil {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return netAddress{}, false
		}
		a.host, a.port = host, int(n)
	}
	_, err := netip.ParseAddr(a.host)
	return a, err == nil || domainPattern.MatchString(a.host) || hostPattern.MatchString(a.host)
}

// parseMailAddress allows only plain ASCII, which every mail server takes.
func parseMailAddress(s string) (string, bool) {
	plain := !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
	local, domain, _ := strings.Cut(s, "@")
	domain = strings.ToLower(domain)
	return local + "@" + domain, plain && emailPattern.MatchString(s) && (domainPattern.MatchString(domain) || hostPattern.MatchString(domain))
}

func parseWebhook(s string) (string, bool) {
	u, err := url.Parse(s)
	return s, err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func parseWeekday(s string) (time.Weekday, bool) {
	i := slices.Index(weekdays, strings.ToLower(s))
	return time.Weekday(i), i >= 0
}

func parseDate(s string) (time.Time, bool) {
	date, err := time.Parse(time.DateOnly, s)
	return date, err == nil
}
