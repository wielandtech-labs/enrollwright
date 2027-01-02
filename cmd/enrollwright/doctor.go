// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/alert"
	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const doctorUsage = `Usage: enrollwright doctor --config PATH [--db PATH] [--secrets PATH] [--send-test]

Checks the settings, credentials, folders, database, directories and mail server,
and says how to fix each problem. It changes no account, setting or file. Run it as
the user that the service runs as, because another user may have other rights.

To test the right to make changes, Google gets requests that can't succeed, such as
a new account without a name.

  --config PATH    The settings file
  --db PATH        The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH   The folder of credentials (default "` + defaultSecrets + `" in the current folder)
  --send-test      Also send one test message by email and to the webhook

Exit codes: 0 no problems, 2 the settings or arguments were rejected, 1 any other
problem. A warning is not a problem.
`

func runDoctor(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return doctorCommand(ctx, args, stdout, stderr)
}

func doctorCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, doctorUsage) }
	var files serviceFiles
	flags.StringVar(&files.settings, "config", "", "")
	flags.StringVar(&files.database, "db", defaultDatabase, "")
	flags.StringVar(&files.secrets, "secrets", defaultSecrets, "")
	sendTest := flags.Bool("send-test", false, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if files.settings == "" || files.database == "" || files.secrets == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	d := &doctor{files: files, now: time.Now(), out: stdout}
	if person, err := currentPerson(); err == nil {
		d.print("Checking as %s. The service may have other rights if it runs as another user.\n", person)
	}
	settings, err := config.Load(files.settings)
	if err != nil {
		d.settingsProblem(err)
	} else {
		d.settings = settings
		d.check(ctx, *sendTest)
	}
	d.print("\nProblems: %d. Warnings: %d. No account, setting or file was changed.\n", d.problems, d.warnings)
	switch {
	case d.failed != nil:
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", d.failed)
		return 1
	case settings == nil:
		return 2
	case d.problems > 0:
		return 1
	}
	return 0
}

// doctor prints each result as soon as it is known, because some checks are slow.
type doctor struct {
	files              serviceFiles
	settings           *config.Settings
	now                time.Time
	out                io.Writer
	failed             error // writing the output did
	problems, warnings int
}

func (d *doctor) print(format string, args ...any) {
	if _, err := fmt.Fprintf(d.out, format, args...); err != nil && d.failed == nil {
		d.failed = err
	}
}

func (d *doctor) ok(what, detail string) { d.print("ok       %s: %s\n", what, sentence(detail)) }

// warning is something to look at. Runs work all the same.
func (d *doctor) warning(what, detail, fix string) {
	d.warnings++
	d.print("warning  %s: %s\n         What to do: %s\n", what, sentence(detail), sentence(fix))
}

// problem is something that has to be fixed. Every caller says how.
func (d *doctor) problem(what, detail, fix string) {
	d.problems++
	d.print("problem  %s: %s\n         To fix it: %s\n", what, sentence(detail), sentence(fix))
}

func sentence(text string) string {
	text = strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n         ")
	if text == "" || strings.ContainsAny(text[len(text)-1:], ".!?") {
		return text
	}
	return text + "."
}

func (d *doctor) settingsProblem(err error) {
	problems, invalid := errors.AsType[config.Problems](err)
	if !invalid {
		d.problem("Settings", err.Error(), "Give the path of the settings file with --config, and let this user read it. To make one, run \"enrollwright config init\"")
		return
	}
	for _, p := range problems {
		d.problem("Settings", p.String(), fmt.Sprintf("Correct line %d of %s. The message says what is allowed there", p.Line, d.files.settings))
	}
}

// check goes on after a problem, apart from checks that depend on what is broken.
func (d *doctor) check(ctx context.Context, sendTest bool) {
	d.ok("Settings", d.files.settings+" has no mistakes")
	for _, warning := range d.settings.Warnings() {
		d.warning("Settings", warning, "Change it in "+d.files.settings+", or leave it if it is meant to be so")
	}
	keys := d.credentials()
	d.exports(ctx)
	enabled := d.database(ctx, keys)
	for _, target := range d.settings.Targets {
		if ctx.Err() != nil {
			break
		}
		d.target(ctx, target, enabled)
	}
	d.alerts(ctx, sendTest)
	if ctx.Err() != nil {
		d.problem("Doctor", "it was stopped before the end", "Run it again")
	}
}

// credentials returns nil if the folder can't be used.
func (d *doctor) credentials() *secrets.Store {
	const what = "Credentials"
	keys, err := secrets.Open(d.files.secrets)
	if err != nil {
		fix := "Check the path after --secrets, and that this user can read the folder"
		if errors.Is(err, secrets.ErrExposed) {
			fix = "Take away the access of everyone but the user of the service and administrators, as docs/SPEC.md says under \"Credentials\""
		}
		d.problem(what, err.Error(), fix)
		return nil
	}
	dates, failed := expiryDates(d.settings, d.files.secrets)
	for _, name := range d.needed() {
		credential := alert.Credential(name)
		value, err := keys.Get(name)
		if err != nil {
			d.problem(what, err.Error(), fmt.Sprintf("Store it with \"enrollwright secrets set %s\"", name))
			continue
		}
		if err := failed[credential]; err != nil {
			fix := fmt.Sprintf("Store the certificate and its private key with \"enrollwright secrets set %s\"", name)
			if credential == alert.DashboardCertificate {
				fix = "Put a PEM file with the certificate where dashboard.certificate says, and let this user read it"
			}
			d.problem(what, fmt.Sprintf("the certificate for %s can't be read: %v", name, err), fix)
			continue
		}
		if name == web.MetricsTokenName {
			if err := web.CheckMetricsToken(value); err != nil {
				d.problem(what, err.Error(), fmt.Sprintf("Make a random one, such as with \"openssl rand -base64 32\", and store it with \"enrollwright secrets set %s\"", name))
				continue
			}
		}
		d.expiry(name, dates[credential])
	}
	if c := d.settings.Dashboard; c != nil && c.Certificate != "" && failed[alert.DashboardCertificate] == nil {
		if _, err := keys.Get(tlsKeyName); err == nil {
			if _, err := loadCertificate(c.Certificate, keys); err != nil {
				d.problem(what, err.Error(), "Store the private key that belongs to the certificate with \"enrollwright secrets set "+tlsKeyName+"\"")
			}
		}
	}
	return keys
}

// needed lists the credentials that the settings ask for.
func (d *doctor) needed() []string {
	var names []string
	for target, name := range map[config.Target]string{
		config.TargetAD: ad.PasswordName, config.TargetEntra: entra.SecretName, config.TargetGoogle: googleKeyName,
	} {
		if _, isFile := d.settings.FileTargets[target]; slices.Contains(d.settings.Targets, target) && !isFile {
			names = append(names, name)
		}
	}
	if dashboard := d.settings.Dashboard; dashboard != nil {
		names = append(names, clientSecretName)
		if dashboard.Certificate != "" {
			names = append(names, tlsKeyName)
		}
		if dashboard.Metrics {
			names = append(names, web.MetricsTokenName)
		}
	}
	if alerts := d.settings.Alerts; alerts != nil {
		if alerts.Email != nil && alerts.Email.Username != "" {
			names = append(names, config.SMTPPasswordName)
		}
		if alerts.Webhook != "" {
			names = append(names, config.WebhookSecretName)
		}
	}
	slices.Sort(names)
	return names
}

func (d *doctor) expiry(name string, date time.Time) {
	const what = "Credentials"
	day := date.In(d.settings.District.Timezone).Format("January 2, 2006")
	replace := fmt.Sprintf("Get a new one and store it with \"enrollwright secrets set %s\"", name)
	switch {
	case date.IsZero() && name == clientSecretName:
		d.warning(what, name+" is stored, but it doesn't say when it expires",
			"Look up the date at Microsoft or Google and write it under alerts.expires in the settings, such as "+name+": 2028-06-30. If it never expires, ignore this")
	case date.IsZero():
		d.ok(what, name+" is stored")
	case !date.After(d.now):
		d.problem(what, name+" expired on "+day, replace)
	case date.Sub(d.now) <= expiresSoon:
		d.warning(what, name+" expires on "+day, replace)
	default:
		d.ok(what, name+" is stored and expires on "+day)
	}
}

// folder checks a folder that files are taken from or put into.
func (d *doctor) folder(what, key, path string, changes bool) bool {
	if _, err := os.ReadDir(path); err != nil {
		fix := fmt.Sprintf("Let the user of the service read %s", path)
		if errors.Is(err, fs.ErrNotExist) {
			fix = fmt.Sprintf("Make the folder, or correct %s in the settings", key)
		}
		d.problem(what, err.Error(), fix)
		return false
	}
	if changes {
		can, known := writable(path)
		if known && !can {
			d.problem(what, "this user can't change files in "+path, "Let the user of the service make and delete files in "+path)
			return false
		}
		if !known {
			d.ok(what, path+" can be read. Whether files can be changed there was not tested")
			return true
		}
	}
	d.ok(what, path+" can be used")
	return true
}

func (d *doctor) exports(ctx context.Context) {
	source := d.settings.Source
	d.folder("Export folder", "source.path", source.Path, true)
	if source.ArchivePath != "" {
		if _, err := os.Stat(source.ArchivePath); errors.Is(err, fs.ErrNotExist) {
			d.ok("Archive folder", source.ArchivePath+" doesn't exist yet. The first import makes it")
		} else {
			d.folder("Archive folder", "source.archive_path", source.ArchivePath, true)
		}
	}
	d.lastExport(ctx)
}

func (d *doctor) lastExport(ctx context.Context) {
	const what = "Last export"
	view, err := store.OpenReadOnly(ctx, d.files.database)
	if err != nil {
		return // the check of the database says so
	}
	defer func() { _ = view.Close() }()
	latest, imported, err := view.LatestImport(ctx)
	if err != nil {
		return
	}
	seen, _, err := view.LastExport(ctx)
	if err != nil {
		return
	}
	const fix = "Check that the SIS makes the export, and that it reaches " // and the folder
	last := latest.ImportedAt
	if seen.Fingerprint != "" && seen.ArrivedAt.After(last) {
		last = seen.ArrivedAt
	}
	if !imported && seen.Fingerprint == "" {
		d.warning(what, "no export has arrived yet", fix+d.settings.Source.Path+". Then run \"enrollwright import\"")
		return
	}
	hours, days := 36, []time.Weekday{0, 1, 2, 3, 4, 5, 6}
	if a := d.settings.Alerts; a != nil {
		hours, days = a.NoExportHours, a.ExportDays
	}
	when := localTime(last, d.settings)
	if alert.Waited(last, d.now, d.settings.District.Timezone, days) >= time.Duration(hours)*time.Hour {
		d.warning(what, "the last one that Enrollwright saw came on "+when, fix+d.settings.Source.Path)
		return
	}
	d.ok(what, "it came on "+when)
}

// database returns the targets that are turned on.
func (d *doctor) database(ctx context.Context, keys *secrets.Store) []store.EnabledTarget {
	const what = "Database"
	view, err := store.OpenReadOnly(ctx, d.files.database)
	if err != nil {
		fix := "Check the path after --db, and that this user may read and change the file. If this is a new version of Enrollwright, start the service once, which updates the database"
		if errors.Is(err, fs.ErrNotExist) {
			fix = "Check the path after --db. To make a new database, run \"enrollwright import --create-db\""
		}
		d.problem(what, err.Error(), fix)
		return nil
	}
	defer func() { _ = view.Close() }()
	folder := filepath.Dir(d.files.database)
	if can, known := writable(folder); known && !can {
		d.problem(what, "this user can't change files in "+folder, "Let the user of the service make and delete files in "+folder)
	} else {
		d.ok(what, d.files.database+" can be read and is up to date")
	}
	last, err := view.LastAuditEvent(ctx)
	if err != nil {
		d.problem("Audit log", err.Error(), "Restore the database from a backup, and keep a copy of the damaged file")
	} else if last != nil && keys != nil {
		if _, err := keys.AuditKey(); err != nil {
			d.problem("Audit log", "its key can't be read, so nothing can be changed: "+err.Error(),
				"Restore the file audit-key in the secrets folder. If it is lost, run \"enrollwright audit new-key --reason TEXT\"")
		} else {
			d.ok("Audit log", "its key can be read. To check every event, run \"enrollwright audit verify\"")
		}
	}
	enabled, err := view.EnabledTargets(ctx)
	if err != nil {
		d.problem(what, err.Error(), "Restore the database from a backup, and keep a copy of the damaged file")
	}
	return enabled
}

// guides says where to read how to set up a directory.
var guides = map[config.Target]string{
	config.TargetAD:     "docs/active-directory-setup.md",
	config.TargetEntra:  "docs/entra-setup.md",
	config.TargetGoogle: "docs/google-setup.md",
}

func (d *doctor) target(ctx context.Context, target config.Target, enabled []store.EnabledTarget) {
	what := "Target " + string(target)
	if path, isFile := d.settings.FileTargets[target]; isFile {
		reader, err := file.OpenReader(string(target), path)
		if err == nil {
			_, err = reader.List(ctx)
		}
		if err != nil {
			d.problem(what, err.Error(), fmt.Sprintf("Correct the file, or its path under file_targets.%s in the settings", target))
			return
		}
		d.ok(what, "the CSV file "+path+" can be read")
		d.turnedOn(what, target, reader.Name(), enabled)
		return
	}
	name, checks, err := checksOf(ctx, d.settings, d.files.secrets, target)
	if err != nil {
		d.problem(what, err.Error(), fmt.Sprintf("Go through %s again: the credential, the section %s in the settings, and that this server can reach the directory. Then run \"enrollwright target check %s\"",
			guides[target], target, target))
		return
	}
	for _, c := range checks {
		text := c.Permission
		fix := cmp.Or(c.Detail, fmt.Sprintf("Give Enrollwright this permission, as %s says", guides[target]))
		switch c.State {
		case connector.CheckMissing:
			d.problem(what, text+": missing", fix)
		case connector.CheckUnconfirmed:
			d.warning(what, text+": not confirmed", fix)
		case connector.CheckNote:
			d.warning(what, text, fix)
		default:
			d.ok(what, strings.TrimSuffix(text+": "+c.Detail, ": "))
		}
	}
	d.turnedOn(what, target, name, enabled)
}

func (d *doctor) turnedOn(what string, target config.Target, name string, enabled []store.EnabledTarget) {
	if apply.TargetsOn(enabled, map[config.Target]string{target: name})[target] {
		d.ok(what, "it is turned on, so runs can change it")
		return
	}
	d.warning(what, "it is turned off, so nothing is changed there", fmt.Sprintf("Once the previews look right, run \"enrollwright target enable %s\"", target))
}

func (d *doctor) alerts(ctx context.Context, sendTest bool) {
	channels := channelsOf(d.settings.Alerts)
	if len(channels) == 0 {
		d.warning("Alerts", "nobody is told about problems", "Add an alerts section to the settings, as docs/background-service.md shows")
		return
	}
	for _, channel := range channels {
		if ctx.Err() != nil {
			return
		}
		what, fix := "Email", "Correct alerts.email in the settings, and \"enrollwright secrets set "+config.SMTPPasswordName+"\" if the server needs a password. docs/background-service.md has the steps for Microsoft and Google"
		if channel == channelWebhook {
			what, fix = "Webhook", "Correct alerts.webhook in the settings, or store the key again with \"enrollwright secrets set "+config.WebhookSecretName+"\""
		}
		sender, err := openSender(channel, d.settings.Alerts, d.files.secrets)
		if err != nil {
			d.problem(what, err.Error(), fix)
			continue
		}
		if sendTest {
			if err := sender.Send(ctx, alert.Test(d.now)); err != nil {
				d.problem(what, "the test message: "+err.Error(), fix)
			} else {
				d.ok(what, "a test message was sent. Check that it arrived")
			}
			continue
		}
		checker, can := sender.(interface{ Check(context.Context) error })
		if !can {
			d.ok(what, "its key can be used. To try the address, add --send-test")
			continue
		}
		if err := checker.Check(ctx); err != nil {
			d.problem(what, err.Error(), fix)
		} else {
			d.ok(what, "the mail server answers. To send a message, add --send-test")
		}
	}
}
