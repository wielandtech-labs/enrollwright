// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/alert/mail"
	"github.com/wielandtech-labs/enrollwright/internal/alert/webhook"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/importer"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const (
	// expiresSoon is how long before its last day a credential raises an alert.
	expiresSoon = 30 * 24 * time.Hour
	// blockedFor is how long runs may be unable to start before that is a problem.
	blockedFor = time.Hour
	// silentFor is how long the scheduler or the monitor may be silent before
	// /healthz says so.
	silentFor = 5 * time.Minute
	// An alert that could not be sent is tried again after firstRetry, and then after
	// twice as long each time, up to lastRetry.
	firstRetry = 5 * time.Minute
	lastRetry  = time.Hour
)

// The ways to send alerts.
const (
	channelEmail   = "email"
	channelWebhook = "webhook"
)

// openSender is a variable so that tests can replace the mail server and the webhook.
var openSender = func(channel string, settings *config.Alerts, folder string) (alert.Sender, error) {
	keys, err := secrets.Open(folder)
	if err != nil {
		return nil, err
	}
	if channel == channelWebhook {
		secret, err := keys.Get(config.WebhookSecretName)
		if err != nil {
			return nil, fmt.Errorf("the webhook needs a key to sign with. Store it with \"enrollwright secrets set %s\": %w", config.WebhookSecretName, err)
		}
		sender, err := webhook.New(settings.Webhook, secret)
		if err != nil {
			return nil, fmt.Errorf("%s can't be used: %w", config.WebhookSecretName, err)
		}
		return sender, nil
	}
	e := settings.Email
	sender := &mail.Sender{Host: e.Host, Port: e.Port, From: e.From, To: e.To, Username: e.Username}
	if e.Username != "" {
		if sender.Password, err = keys.Get(config.SMTPPasswordName); err != nil {
			return nil, fmt.Errorf("signing in to the mail server needs its password. Store it with \"enrollwright secrets set %s\": %w", config.SMTPPasswordName, err)
		}
	}
	return sender, nil
}

func channelsOf(settings *config.Alerts) []string {
	var channels []string
	if settings != nil && settings.Email != nil {
		channels = append(channels, channelEmail)
	}
	if settings != nil && settings.Webhook != "" {
		channels = append(channels, channelWebhook)
	}
	return channels
}

// monitor looks for problems each minute, next to the scheduler and never in its way,
// and sends alerts about them. Its messages never say anything about a student.
type monitor struct {
	files          serviceFiles
	runs           *scheduler
	info, problems *log.Logger
	serving        time.Time // when the dashboard's certificate in use expires, or zero

	// Only run uses these.
	settings *config.Settings // the last ones without mistakes
	text     []byte           // the file that they are from, or nil
	loaded   bool             // states and export come from the database
	states   map[string][]alert.State
	unsaved  map[string]bool // channels whose states are not in the database yet
	export   store.ExportSeen
	found    []alert.Problem // at the last look that worked
	lastID   int64           // of the audit events that were looked at
	limitAt  time.Time       // the newest event for alert.ResetLimit
	expiry   map[alert.Credential]time.Time

	mu      sync.Mutex
	arrived store.ExportSeen         // not in export yet; only if it differs
	trouble map[string]*alertTrouble // by channel
	checked time.Time                // when run last finished a look
	usable  bool                     // the settings and the database could be read then
}

// alertTrouble says that the last alert could not be sent.
type alertTrouble struct {
	at, next time.Time
	wait     time.Duration // zero if it is not tried again
	why      string
}

func newMonitor(files serviceFiles, settings *config.Settings, runs *scheduler, info, problems *log.Logger) *monitor {
	return &monitor{
		files: files, settings: settings, runs: runs, info: info, problems: problems,
		unsaved: map[string]bool{}, expiry: map[alert.Credential]time.Time{}, trouble: map[string]*alertTrouble{},
		checked: time.Now(), usable: true,
	}
}

// run returns soon after the context ends.
func (m *monitor) run(ctx context.Context) {
	for {
		m.look(ctx)
		// Half a minute after the scheduler, so that it sees what that did.
		now := time.Now()
		next := now.Add(checkEvery / 2).Truncate(checkEvery).Add(checkEvery / 2)
		if !next.After(now) {
			next = next.Add(checkEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
	}
}

// saw remembers an export. The scheduler calls it too, because it can import a file
// and take it away before the monitor looks.
func (m *monitor) saw(export string) {
	if export == "" {
		return
	}
	sum := sha256.Sum256([]byte(export)) // the text has file names in it
	fingerprint := hex.EncodeToString(sum[:])
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.arrived.Fingerprint != fingerprint {
		m.arrived = store.ExportSeen{Fingerprint: fingerprint, ArrivedAt: time.Now()}
	}
}

func (m *monitor) look(ctx context.Context) {
	text, mistake := os.ReadFile(m.files.settings)
	if mistake == nil && (m.text == nil || !bytes.Equal(text, m.text)) {
		var settings *config.Settings
		if settings, mistake = config.Parse(m.files.settings, text); mistake == nil {
			m.settings, m.text = settings, text
		}
	}
	err := m.lookAt(ctx, time.Now())
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checked, m.usable = time.Now(), mistake == nil && err == nil
}

// lookAt returns an error if the database can't be read.
func (m *monitor) lookAt(ctx context.Context, now time.Time) error {
	if m.settings.Alerts == nil && m.settings.Dashboard == nil {
		return nil // nobody would hear about it
	}
	view, err := store.OpenReadOnly(ctx, m.files.database)
	if err == nil {
		if m.settings.Alerts != nil {
			err = m.find(ctx, view, now)
		}
		err = errors.Join(err, view.Close())
	}
	if m.settings.Alerts == nil {
		return err
	}
	if !m.loaded {
		return err // what was sent before is not known
	}
	// If the database can't be read, go on with the last problems. None of them is over
	// just because nobody could look.
	problems := slices.Clone(m.found)
	if m.blocked(now) {
		problems = append(problems, alert.Problem{Kind: alert.RunBlocked})
	}
	m.send(ctx, now, append(problems, m.expiring(now)...))
	return err
}

// find reads the problems that the database knows about.
func (m *monitor) find(ctx context.Context, view *store.View, now time.Time) error {
	if !m.loaded {
		if err := m.load(ctx, view, now); err != nil {
			return err
		}
	}
	m.exportArrived(ctx)
	runs, err := view.ServiceRuns(ctx, 200)
	if err != nil {
		return err
	}
	latest, imported, err := view.LatestImport(ctx)
	if err != nil {
		return err
	}
	var found []alert.Problem
	if p, ok := failedRun(runs); ok {
		found = append(found, p)
	}
	// Without any export, the run was rejected because there is none. NoExport says that.
	if run, ok := lastImporting(runs); ok && run.Outcome == store.RunRejected && m.export.Fingerprint != "" &&
		(!imported || latest.ImportedAt.Before(run.StartedAt)) {
		found = append(found, alert.Problem{Kind: alert.ExportRejected})
	}

	since := m.export.ArrivedAt
	// An import by hand can be of an export that came while the service was stopped.
	byService := slices.ContainsFunc(runs, func(r store.ServiceRun) bool {
		return !latest.ImportedAt.Before(r.StartedAt) && (r.FinishedAt.IsZero() || !latest.ImportedAt.After(r.FinishedAt))
	})
	if imported && !byService && latest.ImportedAt.After(since) {
		since = latest.ImportedAt
	}
	limit := time.Duration(m.settings.Alerts.NoExportHours) * time.Hour
	if waited := alert.Waited(since, now, m.settings.District.Timezone, m.settings.Alerts.ExportDays); waited >= limit {
		found = append(found, alert.Problem{Kind: alert.NoExport, Hours: int(waited.Hours())})
	}

	plans, err := m.waitingPlan(ctx, view, runs)
	if err != nil {
		// Without the audit key no plan can be read, and runs fail too. Everything else
		// can still be looked at.
		plans = slices.DeleteFunc(slices.Clone(m.found), func(p alert.Problem) bool { return p.Kind != alert.PlanWaits })
	}
	found = append(found, plans...)
	turn, err := m.rollover(ctx, view, now)
	if err != nil {
		return err
	}
	found = append(found, turn...)

	at, last, err := view.LatestEventOf(ctx, string(helpdesk.KindLimit), m.lastID)
	if err != nil {
		return err
	}
	if m.lastID = last; at.After(m.limitAt) {
		m.limitAt = at
	}
	if now.Sub(m.limitAt) < 24*time.Hour {
		found = append(found, alert.Problem{Kind: alert.ResetLimit, At: m.limitAt})
	}
	m.found = found
	return nil
}

func (m *monitor) load(ctx context.Context, view *store.View, now time.Time) error {
	sent, err := view.AlertsSent(ctx)
	if err != nil {
		return err
	}
	m.states = map[string][]alert.State{}
	for channel, rows := range sent {
		for _, r := range rows {
			m.states[channel] = append(m.states[channel], alert.State{Kind: alert.Kind(r.Kind), Credential: alert.Credential(r.Credential), SentAt: r.SentAt, Open: r.Open})
		}
	}
	export, found, err := view.LastExport(ctx)
	if err != nil {
		return err
	}
	if !found { // wait from now on
		export = store.ExportSeen{ArrivedAt: now}
		m.write(ctx, func(db *store.SignIns) error { return db.SaveLastExport(ctx, export) })
	}
	m.export, m.loaded = export, true
	return nil
}

// exportArrived saves when a new export arrived.
func (m *monitor) exportArrived(ctx context.Context) {
	export, err := importer.Waiting(m.settings.Source)
	if err == nil { // otherwise the scheduler says what is wrong
		m.saw(export)
	}
	m.mu.Lock()
	arrived := m.arrived
	m.mu.Unlock()
	if arrived.Fingerprint == "" || arrived.Fingerprint == m.export.Fingerprint {
		return
	}
	if m.write(ctx, func(db *store.SignIns) error { return db.SaveLastExport(ctx, arrived) }) {
		m.export = arrived
	}
}

// write saves something without the lock of a run. It returns false if that failed.
func (m *monitor) write(ctx context.Context, do func(*store.SignIns) error) bool {
	db, err := store.OpenSignIns(ctx, m.files.database)
	if err == nil {
		err = errors.Join(do(db), db.Close())
	}
	if err != nil && ctx.Err() == nil {
		m.problems.Printf("The state of the alerts can't be saved now: %v", err)
	}
	return err == nil
}

// failedRun looks at the newest run that shows whether runs work.
func failedRun(runs []store.ServiceRun) (alert.Problem, bool) {
	for _, r := range runs {
		switch r.Outcome {
		case store.RunFailed:
			return alert.Problem{Kind: alert.RunFailed}, true
		case store.RunPartial:
			return alert.Problem{Kind: alert.RunPartial, Plan: r.PlanID}, true
		case "", store.RunInterrupted, store.RunStopped, store.RunRejected, store.RunNeedsYear:
		default:
			return alert.Problem{}, false
		}
	}
	return alert.Problem{}, false
}

// lastImporting returns the newest run that shows whether the export is good.
func lastImporting(runs []store.ServiceRun) (store.ServiceRun, bool) {
	for _, r := range runs {
		if r.Reason == store.RunResume || r.Job == store.JobApply {
			continue
		}
		switch r.Outcome {
		case "", store.RunInterrupted, store.RunStopped, store.RunFailed, store.RunNeedsYear:
		default:
			return r, true
		}
	}
	return store.ServiceRun{}, false
}

// waitingPlan returns the newest plan that waits for approval, if there is one. A plan
// that expires is no reason to say that all is well, so the one of the last run counts
// until there is a newer plan or run.
func (m *monitor) waitingPlan(ctx context.Context, view *store.View, runs []store.ServiceRun) ([]alert.Problem, error) {
	keys, err := secrets.Open(m.files.secrets)
	if err != nil {
		return nil, err
	}
	reader, err := planstore.NewReader(view, keys, m.settings, time.Now)
	if err != nil {
		return nil, err
	}
	plans, err := reader.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plans {
		if p.Problem == nil && p.State == planstore.StateNeedsApproval {
			return []alert.Problem{{Kind: alert.PlanWaits, Plan: p.ID, Changes: int64(p.Changes)}}, nil
		}
	}
	last := slices.IndexFunc(runs, func(r store.ServiceRun) bool { return r.Outcome != "" && r.Job != store.JobApply })
	if last < 0 || runs[last].Outcome != store.RunNeedsApproval || len(plans) == 0 {
		return nil, nil
	}
	if p := plans[0]; p.Problem == nil && p.ID == runs[last].PlanID && p.State == planstore.StateExpired && p.ApprovedBy == "" {
		return []alert.Problem{{Kind: alert.PlanWaits, Plan: p.ID, Changes: int64(p.Changes), Expired: true}}, nil
	}
	return nil, nil
}

func (m *monitor) rollover(ctx context.Context, view *store.View, now time.Time) ([]alert.Problem, error) {
	status, err := rollover.Load(ctx, view, m.settings, now)
	if err != nil {
		return nil, err
	}
	closes := m.settings.Rollover.Closes
	p := alert.Problem{Year: status.Year}
	switch status.State {
	case lifecycle.RolloverReady:
		p.Kind, p.Deadline = alert.RolloverReady, endOfDay(status.Year, closes.Month, closes.Day, m.settings)
	case lifecycle.RolloverMissed:
		p.Kind = alert.RolloverMissed
	default:
		return nil, nil
	}
	return []alert.Problem{p}, nil
}

func endOfDay(year int, month time.Month, day int, settings *config.Settings) time.Time {
	return time.Date(year, month, day, 23, 59, 59, 0, settings.District.Timezone)
}

// blocked reports whether runs have been unable to start for an hour. A problem that
// people know about lasts until a check shows that it is over, also after a restart.
func (m *monitor) blocked(now time.Time) bool {
	since, checked := m.runs.blockedSince()
	known := false
	for _, states := range m.states {
		known = known || slices.ContainsFunc(states, func(s alert.State) bool { return s.Kind == alert.RunBlocked && s.Open })
	}
	if since.IsZero() {
		return known && !checked
	}
	return known || now.Sub(since) >= blockedFor
}

// expiring returns the credentials that expire soon.
func (m *monitor) expiring(now time.Time) []alert.Problem {
	dates, _ := expiryDates(m.settings, m.files.secrets)
	// One that can't be read now keeps its date.
	for credential, date := range m.expiry {
		if _, found := dates[credential]; !found && credential.ReadFromFile() {
			dates[credential] = date
		}
	}
	m.expiry = dates
	var found []alert.Problem
	for _, credential := range slices.Sorted(maps.Keys(dates)) {
		p := alert.Problem{Kind: alert.Expires, Credential: credential, Deadline: dates[credential]}
		if credential == alert.DashboardCertificate && !m.serving.IsZero() && m.serving.Before(p.Deadline) {
			p.Deadline, p.Restart = m.serving, true
		}
		if p.Deadline.Sub(now) <= expiresSoon {
			found = append(found, p)
		}
	}
	return found
}

// expiryDates returns when credentials expire, as far as anyone knows. Failed has
// those whose date could not be read.
func expiryDates(settings *config.Settings, folder string) (dates map[alert.Credential]time.Time, failed map[alert.Credential]error) {
	dates, failed = map[alert.Credential]time.Time{}, map[alert.Credential]error{}
	if settings.Alerts != nil {
		for name, date := range settings.Alerts.Expires {
			year, month, day := date.Date()
			dates[alert.Credential(name)] = endOfDay(year, month, day, settings)
		}
	}
	read := func(credential alert.Credential, date func() (time.Time, error)) {
		if at, err := date(); err != nil {
			failed[credential] = err
		} else {
			dates[credential] = at
		}
	}
	if _, isFile := settings.FileTargets[config.TargetEntra]; slices.Contains(settings.Targets, config.TargetEntra) && !isFile {
		read(alert.EntraCertificate, func() (time.Time, error) {
			keys, err := secrets.Open(folder)
			if err != nil {
				return time.Time{}, err
			}
			text, err := keys.Get(entra.SecretName)
			if err != nil {
				return time.Time{}, err
			}
			return certificateWithKey(text)
		})
	}
	if settings.Dashboard != nil && settings.Dashboard.Certificate != "" {
		read(alert.DashboardCertificate, func() (time.Time, error) {
			text, err := os.ReadFile(settings.Dashboard.Certificate)
			if err != nil {
				return time.Time{}, err
			}
			for _, cert := range certificatesIn(text) {
				return cert.NotAfter, nil // the first one is the dashboard's own
			}
			return time.Time{}, errors.New("it has no certificate in it")
		})
	}
	return dates, failed
}

func certificatesIn(text []byte) []*x509.Certificate {
	var certs []*x509.Certificate
	for block, rest := pem.Decode(text); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
			certs = append(certs, cert)
		}
	}
	return certs
}

// certificateWithKey returns the last moment of the certificate that the private key
// in the same text belongs to.
func certificateWithKey(text core.Secret) (time.Time, error) {
	for _, cert := range certificatesIn([]byte(text.Reveal())) {
		own := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
		if _, err := tls.X509KeyPair(own, []byte(text.Reveal())); err == nil {
			return cert.NotAfter, nil
		}
	}
	return time.Time{}, errors.New("it must hold a certificate and its private key")
}

// send sends what is due through each channel.
func (m *monitor) send(ctx context.Context, now time.Time, problems []alert.Problem) {
	settings := m.settings.Alerts
	writer := alert.Writer{Zone: m.settings.District.Timezone}
	if m.settings.Dashboard != nil {
		writer.Dashboard = m.settings.Dashboard.URL
	}
	channels := channelsOf(settings)
	for channel := range m.states {
		if !slices.Contains(channels, channel) {
			delete(m.states, channel)
			m.unsaved[channel] = true
			m.setTrouble(channel, nil)
		}
	}
	for _, channel := range channels {
		before := m.states[channel]
		due := alert.Next(now, problems, before)
		trouble := m.troubleWith(channel)
		if due.Empty() || trouble != nil && trouble.wait != 0 && now.Before(trouble.next) {
			continue
		}
		err := m.deliver(ctx, channel, writer.Write(now, due, before))
		if ctx.Err() != nil && err != nil {
			if _, unsure := errors.AsType[*alert.Unsure](err); !unsure {
				return // the service is stopping, and sends it when it starts again
			}
		}
		if !m.failed(channel, now, trouble, err) {
			m.states[channel], m.unsaved[channel] = due.After, true
		}
	}
	for channel, unsaved := range m.unsaved {
		if !unsaved {
			continue
		}
		rows := make([]store.AlertSent, len(m.states[channel]))
		for i, s := range m.states[channel] {
			rows[i] = store.AlertSent{Kind: string(s.Kind), Credential: string(s.Credential), SentAt: s.SentAt, Open: s.Open}
		}
		// Also if the service is stopping, or the alert would come again.
		ctx := context.WithoutCancel(ctx)
		m.unsaved[channel] = !m.write(ctx, func(db *store.SignIns) error { return db.SaveAlertsSent(ctx, channel, rows) })
	}
}

func (m *monitor) deliver(ctx context.Context, channel string, message alert.Message) error {
	sender, err := openSender(channel, m.settings.Alerts, m.files.secrets)
	if err != nil {
		return err
	}
	return sender.Send(ctx, message)
}

// failed notes how sending went. It returns true if the message has to be sent again.
func (m *monitor) failed(channel string, now time.Time, before *alertTrouble, err error) bool {
	if err == nil {
		m.info.Printf("An alert was sent (%s).", channel)
		m.setTrouble(channel, nil)
		return false
	}
	_, unsure := errors.AsType[*alert.Unsure](err)
	t := &alertTrouble{at: now, why: err.Error()}
	if !unsure {
		t.wait = firstRetry
		if before != nil && before.wait != 0 {
			t.at, t.wait = before.at, min(2*before.wait, lastRetry)
		}
		t.next = now.Add(t.wait)
	}
	if before == nil || before.why != t.why {
		m.problems.Printf("An alert could not be sent (%s): %s. Runs go on as usual. To test it, run \"enrollwright doctor --send-test\".", channel, strings.TrimSuffix(t.why, "."))
	}
	m.setTrouble(channel, t)
	return !unsure
}

func (m *monitor) troubleWith(channel string) *alertTrouble {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.trouble[channel]
}

func (m *monitor) setTrouble(channel string, t *alertTrouble) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trouble[channel] = t; t == nil {
		delete(m.trouble, channel)
	}
}

// notSent returns since when alerts can't be sent, by channel.
func (m *monitor) notSent() map[string]time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	since := map[string]time.Time{}
	for channel, t := range m.trouble {
		since[channel] = t.at
	}
	return since
}

// healthy reports whether the service can do its work. It reads nothing, because
// anyone who can reach the dashboard may ask.
func (m *monitor) healthy() bool {
	m.mu.Lock()
	checked, usable := m.checked, m.usable
	m.mu.Unlock()
	now := time.Now()
	return usable && now.Sub(checked) < silentFor && (m.runs.now.ID() != 0 || now.Sub(m.runs.lastCheck()) < silentFor)
}

// heartbeat is what the scheduler tells the monitor.
type heartbeat struct {
	mu      sync.Mutex
	at      time.Time // the last check
	checked bool      // there was one since the start
	blocked time.Time // since when no run can start, or zero
}

func (h *heartbeat) beat(blocked bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at, h.checked = time.Now(), true
	if !blocked {
		h.blocked = time.Time{}
	} else if h.blocked.IsZero() {
		h.blocked = h.at
	}
}

func (s *scheduler) blockedSince() (since time.Time, checked bool) {
	s.beats.mu.Lock()
	defer s.beats.mu.Unlock()
	return s.beats.blocked, s.beats.checked
}

func (s *scheduler) lastCheck() time.Time {
	s.beats.mu.Lock()
	defer s.beats.mu.Unlock()
	return s.beats.at
}

// alertWarnings are for the dashboard's home page.
func (m *monitor) alertWarnings(zone *time.Location) []string {
	since := m.notSent()
	var warnings []string
	for _, channel := range slices.Sorted(maps.Keys(since)) {
		way := map[string]string{channelEmail: "by email", channelWebhook: "to the webhook"}[channel]
		warnings = append(warnings, fmt.Sprintf("Alerts don't arrive %s since %s. The messages of the service say why. On the server, run \"enrollwright doctor --send-test\".",
			cmp.Or(way, channel), since[channel].In(zone).Format("January 2 at 15:04")))
	}
	return warnings
}
