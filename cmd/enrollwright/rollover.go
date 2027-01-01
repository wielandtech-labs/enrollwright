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
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const rolloverUsage = `Usage: enrollwright rollover <command> --config PATH [--db PATH] [--secrets PATH]

The yearly change of grades. Changes that depend on the grade, school or graduation
year wait for it from June 1, or from the start of its window if that is earlier.

Commands:
  status
      Explain whether the SIS has moved to the new school year, and what waits for
      the rollover. It only reads the database, and shows no student.
  preview [--reset-passwords GRADES] [--school-year YEAR] [--details] [--show-names]
      Import the SIS export and save a plan with everything that a run would change
      now, together with what waited. It counts the changes by school and grade,
      and lists the students who did not simply move up. It changes no account.
  approve ID --reason TEXT
      Approve the plan. From then on, commands that import an export or make a plan
      stop, until the rollover is done or the plan expires.
  apply ID
      Carry out the approved plan, or go on with one that was cut off.
  finish --reason TEXT
      End a rollover that has started, although some changes could not be made. Later
      runs try them again, but give nobody a new password for the rollover.

Don't put a student's name in a reason, because the audit log can't be changed.

To reject a plan that has not started, use "plan reject". To see it again, use
"plan show". A plan expires after 24 hours. Then make a new one with "preview". It
holds only what is left, and nobody gets a second new password.

  --config PATH             The settings file
  --db PATH                 The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH            The folder with the credentials, the audit key and the
                            data key (default "` + defaultSecrets + `" in the current folder)
  --reset-passwords GRADES  Also give the students in these grades new passwords,
                            such as 6,9-12 or K-2, or all. These are the grades of
                            the new school year
  --school-year YEAR        The year in which the new school year ends. It is needed
                            only if the SIS has not clearly moved to it
  --details                 List every change, not only how many there are
  --show-names              Add names, usernames and email addresses. For apply, add
                            the directory's own error messages, which can contain them

Exit codes of status: 0 nothing to do, 11 a person has to look at the rollover,
because it is ready, not finished, or its window was missed. Of preview: 11 the plan
needs approval. Of apply: 0 every change is made, 11 the plan needs approval, 12 some
changes were not made. Of all: 2 the settings, arguments or export were rejected, or
there can be no rollover now, 1 any other error.
`

func runRollover(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return rolloverCommand(ctx, args, stdout, stderr)
}

func rolloverCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, rolloverUsage)
		return 2
	}
	if len(args) == 0 {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("rollover "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, rolloverUsage) }
	opts := planOptions{previewOptions: previewOptions{rollover: true}}
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	if command != "status" {
		flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	}
	var grades string
	needsID := false
	switch command {
	case "status":
	case "preview":
		flags.StringVar(&grades, "reset-passwords", "", "")
		flags.IntVar(&opts.schoolYear, "school-year", 0, "")
		flags.BoolVar(&opts.details, "details", false, "")
		flags.BoolVar(&opts.showNames, "show-names", false, "")
	case "approve":
		needsID = true
		flags.StringVar(&opts.reason, "reason", "", "")
	case "apply":
		needsID = true
		flags.BoolVar(&opts.showNames, "show-names", false, "")
	case "finish":
		flags.StringVar(&opts.reason, "reason", "", "")
	default:
		return wrongUsage("")
	}
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case opts.settings == "":
		return wrongUsage("--config is required")
	case !needsID && len(others) > 0:
		return wrongUsage("")
	case needsID && len(others) != 1:
		return wrongUsage("give the ID of one plan, as \"rollover preview\" shows it")
	case (command == "approve" || command == "finish") && strings.TrimSpace(opts.reason) == "":
		return wrongUsage("--reason is required")
	case !schoolYearOK(flags, opts.schoolYear, stderr):
		return 2
	}
	if needsID {
		if opts.id, err = strconv.ParseInt(others[0], 10, 64); err != nil || opts.id < 1 {
			return wrongUsage("the ID of a plan is a number, as \"rollover preview\" shows it")
		}
	}
	if given["reset-passwords"] {
		if opts.resetGrades, err = rollover.ParseGrades(grades); err != nil {
			return wrongUsage("--reset-passwords: " + err.Error())
		}
	}

	switch command {
	case "status":
		var status rollover.Status
		if status, err = rolloverStatus(ctx, opts.settings, opts.database); err == nil {
			_, err = io.WriteString(stdout, status.Text())
		}
		if err == nil && status.NeedsPerson() {
			return 11
		}
	case "preview":
		code, err := planCreate(ctx, opts, stdout, stderr)
		if err != nil {
			return previewFailed(err, stderr)
		}
		return code
	case "approve":
		err = planDecide(ctx, "approve", opts, stdout)
	case "apply":
		return applyAndPrint(ctx, applyOptions{
			settings: opts.settings, database: opts.database, secrets: opts.secrets, id: opts.id, showNames: opts.showNames, rollover: true,
		}, stdout, stderr)
	case "finish":
		err = finishRollover(ctx, opts, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, errCannotFinish) {
			return 2
		}
		return 1
	}
	return 0
}

// errCannotFinish means that no rollover has started that is not finished.
var errCannotFinish = errors.New("there is no rollover to end")

func finishRollover(ctx context.Context, opts planOptions, stdout io.Writer) (err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return err
	}
	person, err := currentPerson()
	if err != nil {
		return err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return err
	}
	db, err := store.OpenExisting(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	year, err := finishIn(ctx, db, keys, settings, person, opts.reason)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "The rollover of %d is finished. Later runs make the changes that are left, except new passwords.\n", year)
	return err
}

// finishIn ends the rollover by a person's decision, and returns its year.
func finishIn(ctx context.Context, db *store.Store, keys *secrets.Store, settings *config.Settings, person, reason string) (year int, err error) {
	plans, err := planstore.Open(ctx, db, keys, settings, time.Now)
	if err != nil {
		return 0, err
	}
	status, err := rollover.Load(ctx, &db.View, settings, time.Now())
	if err != nil {
		return 0, err
	}
	if status.State != lifecycle.RolloverApplying {
		return 0, fmt.Errorf("%w: the rollover of %d is %s. Only one that has started can be ended", errCannotFinish, status.Year, status.State)
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return 0, err
	}
	event := audit.Event{
		Kind: rollover.KindFinish, Person: person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("Rollover of %d: %s", status.Year, reason),
	}
	if err := log.Record(ctx, event); err != nil {
		return 0, err
	}
	event.Result = audit.ResultOK
	if err = plans.FinishRollover(ctx, status.Year); err != nil {
		event.Result = audit.ResultFailed
	}
	if logErr := log.Record(context.WithoutCancel(ctx), event); logErr != nil || err != nil {
		return 0, errors.Join(err, logErr)
	}
	return status.Year, nil
}

func rolloverStatus(ctx context.Context, settingsPath, database string) (_ rollover.Status, err error) {
	settings, err := config.Load(settingsPath)
	if err != nil {
		return rollover.Status{}, err
	}
	view, err := store.OpenReadOnly(ctx, database)
	if err != nil {
		return rollover.Status{}, err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	return rollover.Load(ctx, view, settings, time.Now())
}
