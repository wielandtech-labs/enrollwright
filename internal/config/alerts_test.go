// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAlerts(t *testing.T) {
	with := func(alerts string) string { return hashSettings + "alerts: " + alerts + "\n" }
	s, err := Parse("test.yaml", []byte(with(`{email: {server: 'Mail.Example.org:25', from: e@Example.org, to: [it@example.org, it@example.org], username: e},
  webhook: 'https://example.org/hooks/1?a=b', no_export_hours: 48, export_days: [Fri, mon], expires: {dashboard-client-secret: 2028-06-30}}`)))
	if err != nil {
		t.Fatal(err)
	}
	want := &Alerts{
		Email:   &AlertEmail{Host: "mail.example.org", Port: 25, From: "e@example.org", To: []string{"it@example.org"}, Username: "e"},
		Webhook: "https://example.org/hooks/1?a=b", NoExportHours: 48, ExportDays: []time.Weekday{time.Monday, time.Friday},
		Expires: map[string]time.Time{"dashboard-client-secret": time.Date(2028, 6, 30, 0, 0, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(s.Alerts, want) {
		t.Errorf("got %+v, want %+v", s.Alerts, want)
	}
	if hashOf(t, hashSettings) != hashOf(t, with("{webhook: 'https://example.org'}")) {
		t.Error("the alerts expire saved plans")
	}
	s, err = Parse("test.yaml", []byte(with("{email: {server: mail, from: e@example.org, to: [it@example.org]}}")))
	if err != nil || s.Alerts.Email.Port != 587 || s.Alerts.NoExportHours != 36 || len(s.Alerts.ExportDays) != 7 {
		t.Errorf("the defaults are %+v, %v", s.Alerts, err)
	}
	if s, err := Parse("test.yaml", []byte(hashSettings)); err != nil || s.Alerts != nil {
		t.Errorf("without the section: %+v, %v", s.Alerts, err)
	}

	const hook = "webhook: 'https://example.org', "
	mail := func(server, from, to string) string {
		return "{email: {server: " + server + ", from: " + from + ", to: " + to + "}}"
	}
	for name, tt := range map[string]struct{ alerts, key, want string }{
		"nobody gets them":     {"{no_export_hours: 24}", "alerts", "add email or webhook"},
		"no recipient":         {mail("m", "e@example.org", "[]"), "alerts.email.to", "one or more"},
		"server with a path":   {mail("https://m/", "e@example.org", "[a@example.org]"), "alerts.email.server", "smtp-relay"},
		"port zero":            {mail("'m:0'", "e@example.org", "[a@example.org]"), "alerts.email.server", "a port"},
		"line break":           {mail("m", `"e@example.org\r\nBcc: x@example.org"`, "[a@example.org]"), "alerts.email.from", "an email address"},
		"not ASCII":            {mail("m", "e@example.org", "[é@example.org]"), "alerts.email.to[0]", "an email address"},
		"plain HTTP":           {"{webhook: 'http://example.org'}", "alerts.webhook", "https://"},
		"password in the URL":  {"{webhook: 'https://a:b@example.org'}", "alerts.webhook", "credentials"},
		"password in the file": {"{email: {server: m, from: e@example.org, to: [a@example.org], password: x}}", "alerts.email.password", "credentials"},
		"no day":               {"{" + hook + "export_days: []}", "alerts.export_days", "a list of days"},
		"wrong day":            {"{" + hook + "export_days: [monday]}", "alerts.export_days[0]", "one of sun, mon"},
		"day twice":            {"{" + hook + "export_days: [mon, mon]}", "alerts.export_days[1]", "already listed"},
		"zero hours":           {"{" + hook + "no_export_hours: 0}", "alerts.no_export_hours", "1 to 336"},
		"wrong date":           {"{" + hook + "expires: {smtp-password: 2028-02-30}}", "alerts.expires.smtp-password", "2028-06-30"},
		"readable date":        {"{" + hook + "expires: {entra-certificate: 2028-02-20}}", "alerts.expires.entra-certificate", "reads the date"},
		"secret in the place":  {"{" + hook + "expires: {my-password: hunter2}}", "alerts.expires.my-password", "credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse("test.yaml", []byte(with(tt.alerts)))
			problems, _ := err.(Problems)
			if len(problems) != 1 || problems[0].Key != tt.key || !strings.Contains(problems[0].Message, tt.want) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestSpecAlertsExampleIsValid(t *testing.T) {
	_, rest, _ := strings.Cut(readFile(t, "../../docs/SPEC.md"), "\n### Alerts\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	block, _, found := strings.Cut(rest, "```\n")
	if !found {
		t.Fatal("no example found under Alerts in docs/SPEC.md")
	}
	if problems := problemsOf(t, replaceSections(block)); problems != nil {
		t.Error(problems)
	}
	guide := readFile(t, "../../docs/background-service.md")
	_, rest, _ = strings.Cut(guide, "\n## Alerts\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	if block, _, found = strings.Cut(rest, "```\n"); !found {
		t.Fatal("no example found in docs/background-service.md")
	}
	if problems := problemsOf(t, replaceSections(block)); problems != nil {
		t.Error(problems)
	}
}
