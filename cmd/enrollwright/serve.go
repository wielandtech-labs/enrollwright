// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

// The credentials that the dashboard needs.
const (
	clientSecretName = "dashboard-client-secret"
	tlsKeyName       = "dashboard-tls-key" // only with a certificate
)

const linkLife = 10 * time.Minute

const serveUsage = `Usage: enrollwright serve --config PATH [--db PATH] [--secrets PATH]

Runs until it is stopped. If the settings have a schedule section, it imports the
export and makes a plan at those times. It applies a plan only if the settings
have auto_apply: true and the plan needs no approval. If they have a dashboard
section, it serves the dashboard. Ctrl+C lets the current change finish first.

  --config PATH    The settings file, with a schedule section, a dashboard section
                   or both
  --db PATH        The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH   The folder of credentials (default "` + defaultSecrets + `" in the current folder).
                   The dashboard needs ` + clientSecretName + ` and, with a
                   certificate, ` + tlsKeyName + `. Its metrics need
                   ` + web.MetricsTokenName + `
`

const webUsage = `Usage: enrollwright web local-login --config PATH [--db PATH] [--secrets PATH]

Prints a link that signs one person in to the dashboard as an admin, for when
Microsoft or Google sign-in does not work. It works once, for ten minutes.
Anyone who has the link can use it. The audit log records who made it.

  --config PATH    The settings file, with a dashboard section
  --db PATH        The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH   The folder of credentials (default "` + defaultSecrets + `" in the current folder)
`

func runServe(args []string, stdout, stderr io.Writer) int {
	if code, isService := serveAsService(args); isService {
		return code
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveCommand(ctx, args, stdout, stderr, newLoggers(stderr, stderr), func() {})
}

func runWeb(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "local-login" {
		_, _ = fmt.Fprint(stderr, webUsage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return dashboardCommand(ctx, "web local-login", webUsage, args[1:], stdout, stderr, localLogin)
}

// serveCommand calls ready once everything has started. It returns the same codes as
// dashboardCommand.
func serveCommand(ctx context.Context, args []string, stdout, stderr io.Writer, logs loggers, ready func()) int {
	return dashboardCommand(ctx, "serve", serveUsage, args, stdout, stderr,
		func(ctx context.Context, files serviceFiles, settings *config.Settings, stdout, _ io.Writer) error {
			return serve(ctx, files, settings, stdout, logs, ready)
		})
}

// loggers take the messages of the service. None may say anything about a student.
type loggers struct{ info, problems *log.Logger }

func newLoggers(info, problems io.Writer) loggers {
	return loggers{log.New(info, "", log.LstdFlags|log.LUTC), log.New(problems, "", log.LstdFlags|log.LUTC)}
}

// dashboardCommand returns 0 if it worked, 2 for wrong arguments or settings,
// and 1 for anything else.
func dashboardCommand(ctx context.Context, name, usage string, args []string, stdout, stderr io.Writer,
	do func(context.Context, serviceFiles, *config.Settings, io.Writer, io.Writer) error,
) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, usage) }
	var files serviceFiles
	flags.StringVar(&files.settings, "config", "", "")
	flags.StringVar(&files.database, "db", defaultDatabase, "")
	flags.StringVar(&files.secrets, "secrets", defaultSecrets, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if files.settings == "" || files.database == "" || files.secrets == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	settings, err := config.Load(files.settings)
	if err == nil {
		err = do(ctx, files, settings, stdout, stderr)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, errNoSection) {
			return 2
		}
		return 1
	}
	return 0
}

var errNoSection = errors.New("docs/SPEC.md has an example")

func serve(ctx context.Context, files serviceFiles, settings *config.Settings, stdout io.Writer, logs loggers, ready func()) error {
	if settings.Dashboard == nil && settings.Schedule == nil {
		return fmt.Errorf("%s has neither a schedule nor a dashboard section, so there is nothing to do; %w", files.settings, errNoSection)
	}
	// Exposed credentials must stop the service now, not at the first run.
	keys, err := secrets.Open(files.secrets)
	if err != nil {
		return err
	}
	account, err := currentPerson()
	if err != nil {
		return err
	}
	// Without a schedule it only waits, for a schedule that is added later and for the
	// runs that people ask for on the dashboard.
	runs := newScheduler(files, settings, account, logs.info, logs.problems)
	var dashboard *dashboardServer
	if settings.Dashboard != nil {
		if dashboard, err = newDashboard(files, settings.Dashboard, keys, runs, logs.problems); err != nil {
			return err
		}
	}
	if err := updateDatabase(ctx, files.database); err != nil {
		return err
	}
	// Find out now, and not at the first sign-in or run, if the audit log can't be used.
	if err := withSignIns(ctx, files, func(*store.SignIns, *audit.SignInLog) error { return nil }); err != nil {
		return err
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	failed := make(chan error, 1)
	if dashboard != nil {
		listener, err := new(net.ListenConfig).Listen(ctx, "tcp", settings.Dashboard.Listen.String())
		if err != nil {
			return err
		}
		go func() {
			failed <- dashboard.serve(ctx, listener)
			stop() // the service can't go on with only half of it
		}()
		_, _ = fmt.Fprintf(stdout, "The dashboard is at %s\n", settings.Dashboard.URL)
	} else {
		failed <- nil
	}
	if settings.Schedule != nil {
		_, _ = fmt.Fprintln(stdout, describeSchedule(settings))
	}
	// Next to the runs, so that an alert can never hold one up.
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		runs.watch.run(ctx)
	}()
	ready()
	runs.run(ctx)
	<-watched
	return <-failed
}

func describeSchedule(settings *config.Settings) string {
	var when []string
	for _, t := range settings.Schedule.Times {
		when = append(when, "at "+t.String())
	}
	if settings.Schedule.OnNewExport {
		when = append(when, "when a new export arrives")
	}
	then := "saves a plan for a person to apply"
	if settings.Schedule.AutoApply {
		then = "applies plans that need no approval"
	}
	return fmt.Sprintf("Runs start %s (%s). Each run %s.", strings.Join(when, ", "), settings.District.Timezone, then)
}

// dashboardServer is the dashboard, ready to listen.
type dashboardServer struct{ http.Server }

func newDashboard(files serviceFiles, settings *config.Dashboard, keys *secrets.Store, runs *scheduler, logger *log.Logger) (*dashboardServer, error) {
	build := currentBuild()
	info, _ := debug.ReadBuildInfo()
	sourceURL, err := build.sourceURL(source, info)
	if err != nil {
		return nil, err
	}
	clientSecret, err := keys.Get(clientSecretName)
	if err != nil {
		return nil, fmt.Errorf("the dashboard needs the client secret from its sign-in provider: %w", err)
	}
	var encryption *tls.Config
	if settings.Certificate != "" {
		if encryption, err = loadCertificate(settings.Certificate, keys); err != nil {
			return nil, err
		}
		runs.watch.serving = encryption.Certificates[0].Leaf.NotAfter
	}
	options := dashboardOptions(files, settings, runs, logger)
	options.ClientSecret, options.Version, options.SourceURL = clientSecret, build.version, sourceURL
	if settings.Metrics {
		if options.MetricsToken, err = metricsToken(keys); err != nil {
			return nil, err
		}
	}
	pages, err := web.New(options)
	if err != nil {
		return nil, err
	}
	return &dashboardServer{http.Server{
		Handler: pages, TLSConfig: encryption, ErrorLog: log.New(withoutHandshakes{logger.Writer()}, "", logger.Flags()),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
	}}, nil
}

// serve returns when the context ends or the server fails.
func (d *dashboardServer) serve(ctx context.Context, listener net.Listener) error {
	stopped := make(chan error, 1)
	go func() {
		if d.TLSConfig != nil {
			stopped <- d.ServeTLS(listener, "", "")
		} else {
			stopped <- d.Serve(listener)
		}
	}()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		// Let requests that are being answered finish.
		wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return d.Shutdown(wait)
	}
}

// dashboardOptions connects the dashboard to the settings, database and audit log.
func dashboardOptions(files serviceFiles, settings *config.Dashboard, runs *scheduler, logger *log.Logger) web.Options {
	var healthy func() bool
	if runs != nil {
		healthy = runs.watch.healthy
	}
	var numbers func(context.Context) ([]byte, error)
	if settings.Metrics && runs != nil {
		numbers = func(ctx context.Context) ([]byte, error) { return readMetrics(ctx, files, runs) }
	}
	return web.Options{
		Metrics:  numbers,
		Healthy:  healthy,
		Settings: settings.DashboardServer, Now: time.Now, Log: logger, HelpDesk: deskWork{files, logger}, Sheets: deskWork{files, logger}, Office: officeWork{files, runs},
		Access: func() (config.Access, error) {
			return currentAccess(files.settings, settings.DashboardServer)
		},
		Record: func(ctx context.Context, e audit.Event) error {
			return withSignIns(ctx, files, func(_ *store.SignIns, l *audit.SignInLog) error { return l.Record(ctx, e) })
		},
		UseLink: func(ctx context.Context, token string) (createdBy string, err error) {
			err = withSignIns(ctx, files, func(db *store.SignIns, _ *audit.SignInLog) error {
				createdBy, err = db.UseSignInLink(ctx, token, time.Now())
				return err
			})
			return createdBy, err
		},
	}
}

// withoutHandshakes drops the server's messages about failed TLS connections.
// Any stranger can cause them, and they hold addresses.
type withoutHandshakes struct{ io.Writer }

func (w withoutHandshakes) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte("TLS handshake error")) {
		return len(line), nil
	}
	return w.Writer.Write(line)
}

func loadCertificate(path string, keys *secrets.Store) (*tls.Config, error) {
	chain, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the dashboard's certificate: %w", err)
	}
	key, err := keys.Get(tlsKeyName)
	if err != nil {
		return nil, fmt.Errorf("the dashboard needs the private key of its certificate: %w", err)
	}
	pair, err := tls.X509KeyPair(chain, []byte(key.Reveal()))
	if err != nil {
		return nil, fmt.Errorf("use the dashboard's certificate %s with %s: %w", path, tlsKeyName, err)
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}, nil
}

// updateDatabase brings the database's tables up to date, and marks runs that a crash
// ended. If a command is
// running, that command has done it.
func updateDatabase(ctx context.Context, path string) error {
	db, err := store.OpenExisting(ctx, path)
	if errors.Is(err, store.ErrAlreadyRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	// Nothing else can be running now.
	return errors.Join(db.CloseCutOffRuns(ctx), db.Close())
}

// withSignIns opens the database and the audit log for one short use. Reading
// the key each time picks up one that was replaced meanwhile.
func withSignIns(ctx context.Context, files serviceFiles, do func(*store.SignIns, *audit.SignInLog) error) (err error) {
	keys, err := secrets.Open(files.secrets)
	if err != nil {
		return err
	}
	db, err := store.OpenSignIns(ctx, files.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	l, err := audit.OpenSignIns(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	return do(db, l)
}

// currentAccess reads the roles again, so that a change applies without a
// restart. Anything else about the dashboard needs one: a role for a group of
// another tenant must not apply to people from the first.
func currentAccess(path string, started config.DashboardServer) (config.Access, error) {
	settings, err := config.Load(path)
	if err != nil {
		return config.Access{}, err
	}
	if settings.Dashboard == nil || settings.Dashboard.DashboardServer != started {
		return config.Access{}, errors.New("the dashboard's settings changed: restart Enrollwright")
	}
	return settings.Dashboard.Access, nil
}

func localLogin(ctx context.Context, files serviceFiles, settings *config.Settings, stdout, _ io.Writer) error {
	if settings.Dashboard == nil {
		return fmt.Errorf("%s has no dashboard section; %w", files.settings, errNoSection)
	}
	person, err := currentPerson()
	if err != nil {
		return err
	}
	token := web.NewLinkToken()
	err = withSignIns(ctx, files, func(db *store.SignIns, l *audit.SignInLog) error {
		// The event comes first, so that no link works without one.
		if err := l.Record(ctx, audit.Event{
			Kind: web.KindSignInLink, Person: person, Result: audit.ResultOK, Reason: "made an emergency link",
		}); err != nil {
			return err
		}
		now := time.Now()
		return db.SaveSignInLink(ctx, token, person, now, now.Add(linkLife))
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Open this link within ten minutes. It works once and gives admin access:\n%s\n",
		web.LocalLoginURL(settings.Dashboard.URL, token))
	return err
}
