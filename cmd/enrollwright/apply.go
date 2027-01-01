// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/connector/google"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const applyUsage = `Usage: enrollwright apply PLAN_ID --config PATH [--db PATH] [--secrets PATH]
           [--show-names]

Carries out a plan that is ready or approved, or goes on with one that was cut
off or only partly done. The limits are checked again first, with the accounts as
they are now. Only targets that are turned on are changed: see "target".

Press Ctrl+C to stop after the current change. Then run the command again to go
on, until the plan expires.

  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the credentials, the audit key and the data key
                  (default "` + defaultSecrets + `" in the current folder)
  --show-names    Add the directory's own error messages, which can contain names

Exit codes: 0 every change is made, 11 the plan needs approval, 12 some changes
were not made, 2 the settings or arguments were rejected, 1 any other error.
`

const (
	exitNeedsApproval = 11 // as in previewCodes
	exitPartial       = 12
)

type applyOptions struct {
	settings, database, secrets string
	id                          int64
	showNames                   bool
	rollover                    bool // the plan is for the rollover
}

func runApply(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return applyCommand(ctx, args, stdout, stderr)
}

func applyCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, applyUsage) }
	var opts applyOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	flags.BoolVar(&opts.showNames, "show-names", false, "")
	others, err := parseAnywhere(flags, args)
	if err != nil {
		return 2
	}
	if len(others) == 1 {
		opts.id, _ = strconv.ParseInt(others[0], 10, 64)
	}
	if opts.settings == "" || opts.id < 1 {
		_, _ = fmt.Fprint(stderr, "enrollwright: give --config and the ID of one plan, as \"plan list\" shows it\n\n", applyUsage)
		return 2
	}

	return applyAndPrint(ctx, opts, stdout, stderr)
}

// applyAndPrint returns the exit code.
func applyAndPrint(ctx context.Context, opts applyOptions, stdout, stderr io.Writer) int {
	report, settings, schools, err := applyPlan(ctx, opts)
	if report != nil {
		printErr := printApplied(report, settings, opts, stdout, stderr)
		if printErr == nil && opts.rollover {
			printErr = printRolledOver(report, opts, schools, stdout)
		}
		err = errors.Join(err, printErr)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		switch {
		case invalid || errors.Is(err, errNoConnector):
			return 2
		case errors.Is(err, apply.ErrNeedsApproval):
			return exitNeedsApproval
		}
		return 1
	}
	if !report.Done() {
		return exitPartial
	}
	return 0
}

func applyPlan(ctx context.Context, opts applyOptions) (report *apply.Report, settings *config.Settings, schools []string, err error) {
	if settings, err = config.Load(opts.settings); err != nil {
		return nil, nil, nil, err
	}
	person, err := currentPerson()
	if err != nil {
		return nil, nil, nil, err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return nil, nil, nil, err
	}
	db, err := store.OpenExisting(ctx, opts.database)
	if err != nil {
		return nil, nil, nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	report, schools, err = applyIn(ctx, db, keys, settings, person, opts)
	return report, settings, schools, err
}

// applyIn does the work of applyPlan in an open database. Of the options, it uses the
// secrets folder, the ID and whether the plan is for the rollover.
func applyIn(ctx context.Context, db *store.Store, keys *secrets.Store, settings *config.Settings, person string, opts applyOptions) (report *apply.Report, schools []string, err error) {
	plans, err := planstore.Open(ctx, db, keys, settings, time.Now)
	if err != nil {
		return nil, nil, err
	}
	p, err := plans.Get(ctx, opts.id)
	if err != nil {
		return nil, nil, err
	}
	if err := rolloverOnly(p.Plan, opts.rollover, "apply"); err != nil {
		return nil, nil, err
	}
	if p.RolloverYear != 0 && p.State == planstore.StateApplied {
		schools, err := passwordSchools(ctx, &db.View, &plans.Reader, p)
		return &apply.Report{Plan: p, Earlier: len(p.Steps)}, schools, err
	}
	create, approve := "plan create", "plan approve"
	if opts.rollover {
		create, approve = "rollover preview", "rollover approve"
	}
	if p.State == planstore.StateNeedsApproval {
		return nil, nil, fmt.Errorf("plan %d: %w. Look at it with \"enrollwright plan show %d\", then run \"enrollwright %s %d\" with --reason",
			p.ID, apply.ErrNeedsApproval, p.ID, approve, p.ID)
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return nil, nil, err
	}
	enabled, err := db.EnabledTargets(ctx)
	if err != nil {
		return nil, nil, err
	}
	connectors, closeAll, err := openConnectors(settings, opts.secrets, enabled, func(target config.Target, conn pinned) error {
		if err := conn.Require(p.Servers[target]); err != nil {
			return fmt.Errorf("%w: %w", err, core.ErrNewPlan)
		}
		return nil
	})
	defer func() { err = errors.Join(err, closeAll()) }()
	if err != nil {
		return nil, nil, err
	}
	keeper, err := passwords.NewKeeper(db, keys, settings, time.Now)
	if err != nil {
		return nil, nil, err
	}
	report, err = apply.Run(ctx, apply.Input{
		Settings: settings, DB: db, Plans: plans, Log: log, Passwords: keeper, Connectors: connectors, Person: person, Now: time.Now,
	}, opts.id)
	switch {
	case errors.Is(err, apply.ErrTargetsOff):
		err = fmt.Errorf("%w. Nothing was changed. To turn one on, run \"enrollwright target enable NAME\"", err)
	case errors.Is(err, core.ErrNewPlan):
		err = fmt.Errorf("%w. Nothing was changed. Run \"enrollwright %s\"", err, create)
	case errors.Is(err, apply.ErrNeedsApproval):
		err = fmt.Errorf("%w. Nothing was changed. Make a new plan with \"enrollwright %s\", then approve that one", err, create)
	}
	if report != nil && opts.rollover {
		// Even after Ctrl+C: some students have new passwords.
		var schoolsErr error
		schools, schoolsErr = passwordSchools(context.WithoutCancel(ctx), &db.View, &plans.Reader, report.Plan)
		err = errors.Join(err, schoolsErr)
	}
	return report, schools, err
}

// passwordSchools returns the schools of the students who got a password from a plan.
func passwordSchools(ctx context.Context, view *store.View, plans *planstore.Reader, p *planstore.FullPlan) ([]string, error) {
	made, err := plans.Progress(ctx, p)
	if err != nil {
		return nil, err
	}
	given := map[string]bool{}
	for _, step := range p.Steps {
		if _, done := made[step.Change.ID]; done && (step.Change.Kind == core.ChangeCreate || step.Change.Kind == core.ChangeSetPassword) {
			given[step.Change.StudentNumber] = true
		}
	}
	if len(given) == 0 {
		return nil, nil
	}
	students, err := view.Students(ctx)
	if err != nil {
		return nil, err
	}
	var schools []string
	for _, s := range students {
		if given[s.StudentNumber] {
			schools = append(schools, s.School)
		}
	}
	slices.Sort(schools)
	return slices.Compact(schools), nil
}

// printRolledOver says what comes after a run of the rollover.
func printRolledOver(r *apply.Report, opts applyOptions, schools []string, stdout io.Writer) error {
	var b strings.Builder
	if r.Done() {
		_, _ = fmt.Fprintf(&b, "\nThe rollover of %d is finished. Later runs handle grade changes as usual.\n", r.Plan.RolloverYear)
	}
	if len(schools) > 0 {
		b.WriteString("\nSome students have new passwords. To print them for each school:\n")
		for _, command := range exportCommands(opts, schools) {
			b.WriteString("  " + command + "\n")
		}
	}
	_, err := io.WriteString(stdout, b.String())
	return err
}

// exportCommands returns the command that prints the new passwords of each school.
func exportCommands(opts applyOptions, schools []string) []string {
	others := ""
	if opts.database != defaultDatabase {
		others += fmt.Sprintf(" --db %q", opts.database)
	}
	if opts.secrets != defaultSecrets {
		others += fmt.Sprintf(" --secrets %q", opts.secrets)
	}
	commands := make([]string, len(schools))
	for i, school := range schools {
		name := strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return r
			}
			return '-'
		}, school)
		commands[i] = fmt.Sprintf("enrollwright passwords export --school %q --out %q --config %q%s", school, "passwords-"+name+".html", opts.settings, others)
	}
	return commands
}

// openConnectors opens the targets that are turned on, for writing. If pin is not
// nil, it chooses the server of each connector that can use several. CloseAll must be
// called even if there is an error.
func openConnectors(settings *config.Settings, secretsFolder string, enabled []store.EnabledTarget, pin func(config.Target, pinned) error) (connectors map[config.Target]core.Connector, closeAll func() error, err error) {
	connectors = map[config.Target]core.Connector{}
	var open []io.Closer
	closeAll = func() error {
		var err error
		for _, c := range open {
			err = errors.Join(err, c.Close())
		}
		return err
	}
	readers, err := openReaders(settings, secretsFolder)
	if err != nil {
		return nil, closeAll, err
	}
	names := map[config.Target]string{}
	for target, reader := range readers {
		names[target] = reader.Name()
	}
	on := apply.TargetsOn(enabled, names)
	for _, target := range settings.Targets {
		if !on[target] {
			continue
		}
		conn, closer, err := openConnector(settings, secretsFolder, target)
		if err != nil {
			return nil, closeAll, err
		}
		if closer != nil {
			open = append(open, closer)
		}
		if p, ok := conn.(pinned); ok && pin != nil {
			if err := pin(target, p); err != nil {
				return nil, closeAll, err
			}
		}
		connectors[target] = conn
	}
	return connectors, closeAll, nil
}

// openConnector opens one target for writing. The closer is nil if there is nothing
// to close.
func openConnector(settings *config.Settings, secretsFolder string, target config.Target) (core.Connector, io.Closer, error) {
	path, isFile := settings.FileTargets[target]
	inMemory, isInMemory := memoryFiles.Load(path)
	switch {
	case isFile && isInMemory:
		return inMemory.(core.Connector), nil, nil
	case isFile:
		dir, err := file.Open(string(target), path)
		return dir, dir, err
	case target == config.TargetGoogle:
		options, err := googleOptions(settings, secretsFolder)
		if err != nil {
			return nil, nil, err
		}
		dir, err := google.Open(options)
		return dir, nil, err
	case target == config.TargetAD:
		options, err := adOptions(settings, secretsFolder)
		if err != nil {
			return nil, nil, err
		}
		domain, err := ad.Open(options)
		return domain, domain, err
	case target == config.TargetEntra:
		options, err := entraOptions(settings, secretsFolder)
		if err != nil {
			return nil, nil, err
		}
		dir, err := entra.Open(options)
		return dir, nil, err
	}
	return nil, nil, fmt.Errorf("%w: %s", errNoConnector, target)
}

func printApplied(r *apply.Report, settings *config.Settings, opts applyOptions, stdout, stderr io.Writer) error {
	total := len(r.Plan.Steps)
	text := fmt.Sprintf("Plan %d: made %d of %d changes.", r.Plan.ID, r.Made, total)
	if r.Earlier > 0 {
		text = fmt.Sprintf("Plan %d: made %d changes, after %d in earlier runs, of %d.", r.Plan.ID, r.Made, r.Earlier, total)
	}
	if _, err := fmt.Fprintln(stdout, text); err != nil {
		return err
	}
	if r.Stopped != "" {
		if _, err := fmt.Fprintf(stdout, "The run stopped early, because %s.\n", r.Stopped); err != nil {
			return err
		}
	}
	for _, target := range r.Off {
		if _, err := fmt.Fprintf(stdout, "%s is turned off, so it was not changed. To turn it on, run \"enrollwright target enable %s\".\n", target, target); err != nil {
			return err
		}
	}
	if len(r.Skipped) > 0 {
		if opts.showNames {
			_, _ = fmt.Fprintln(stderr, privacyReminder)
		}
		if _, err := fmt.Fprintln(stdout, "\nNot changed:"); err != nil {
			return err
		}
		t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(t, "STUDENT\tTARGET\tCHANGE\tCHANGES LEFT OUT\tREASON") // Flush reports any failure
		for _, s := range r.Skipped {
			student, reason := s.StudentNumber, s.Why
			if student == "" {
				student = "-"
			}
			if opts.showNames && s.Detail != "" {
				reason += fmt.Sprintf(" (%q)", s.Detail)
			}
			_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%d\t%s\n", student, r.Plan.TargetNames[s.Target], s.Kind, s.Changes, reason)
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	if r.Done() {
		return nil
	}
	again, create := "apply", "plan create"
	if opts.rollover {
		again, create = "rollover apply", "rollover preview"
	}
	_, err := fmt.Fprintf(stdout, "\nTo try the rest again before %s, run \"enrollwright %s %d\". Changes that are refused, or whose account changed, need a new plan: run \"enrollwright %s\".\n",
		localTime(r.Plan.Expires(), settings), again, r.Plan.ID, create)
	return err
}
