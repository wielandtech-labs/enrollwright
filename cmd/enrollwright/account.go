// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const accountUsage = `Usage: enrollwright account <command> --config PATH [--db PATH] [--secrets PATH]

Neither command changes an account itself.

  allow-new STUDENT_NUMBER --target NAME --reason TEXT

Let a student whose account was deleted by hand get a new one. Until then, plans
list the student under "account_deleted". The next plan creates the account, with
the username that the student always had.

If the old account can still be restored in the directory, do that instead. It then
belongs to the student again.

  grad-year STUDENT_NUMBER --set YEAR --reason TEXT

Correct the graduation year that Enrollwright keeps for a student for whom the SIS
gives none. A student who is retained keeps the year of the old class until then.
The next plan makes the changes that follow from it, or the rollover does if they
have to wait for it.

  --target NAME   The directory: active_directory, entra or google
  --set YEAR      The year in which the student is expected to graduate
  --reason TEXT   Why. It is kept in the audit log for good, so don't name students
  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key (default "` + defaultSecrets + `" in the
                  current folder)

Exit codes: 0 done, 2 the settings or arguments were rejected, 1 any other error.
`

// kindAllowNew is the audit event for a new account in place of a deleted one.
const kindAllowNew audit.Kind = "allow_new_account"

// kindGradYear is the audit event for a graduation year that a person set.
const kindGradYear audit.Kind = "set_grad_year"

type accountOptions struct {
	settings, database, secrets string
	student, target, reason     string
	gradYear                    int
}

func runAccount(args []string, stdout, stderr io.Writer) int {
	return accountCommand(context.Background(), args, stdout, stderr)
}

func accountCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, accountUsage)
		return 2
	}
	if len(args) == 0 || args[0] != "allow-new" && args[0] != "grad-year" {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("account "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, accountUsage) }
	var opts accountOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	if command == "grad-year" {
		flags.IntVar(&opts.gradYear, "set", 0, "")
	} else {
		flags.StringVar(&opts.target, "target", "", "")
	}
	flags.StringVar(&opts.reason, "reason", "", "")
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	switch {
	case opts.settings == "":
		return wrongUsage("--config is required")
	case len(others) != 1:
		return wrongUsage("give one student number")
	case command == "grad-year" && (opts.gradYear < 2000 || opts.gradYear > 2100):
		return wrongUsage("--set needs a year such as 2032")
	case command == "allow-new" && opts.target == "":
		return wrongUsage("--target is required")
	case strings.TrimSpace(opts.reason) == "":
		return wrongUsage("--reason is required")
	}
	opts.student = others[0]
	settings, err := config.Load(opts.settings)
	if err == nil && command == "grad-year" {
		err = setGradYear(ctx, settings, opts, stdout)
	} else if err == nil {
		if !slices.Contains(settings.Targets, config.Target(opts.target)) {
			return wrongUsage("--target is not one of the targets in the settings")
		}
		err = allowNew(ctx, opts, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid {
			return 2
		}
		return 1
	}
	return 0
}

func allowNew(ctx context.Context, opts accountOptions, stdout io.Writer) (err error) {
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
	known, err := db.KnownAccounts(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(known, func(a store.KnownAccount) bool { return a.Target == opts.target && a.StudentNumber == opts.student }) {
		return fmt.Errorf("student %q in %s: %w", opts.student, opts.target, store.ErrNotKnown)
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	event := audit.Event{
		Kind: kindAllowNew, Target: opts.target, StudentNumber: opts.student, Reason: opts.reason, Person: person, Result: audit.ResultStarted,
	}
	if err := log.Record(ctx, event); err != nil {
		return err
	}
	event.Result = audit.ResultOK
	if err = db.ForgetAccount(ctx, opts.target, opts.student); err != nil {
		event.Result = audit.ResultFailed
	}
	if logErr := log.Record(ctx, event); logErr != nil || err != nil {
		return errors.Join(err, logErr)
	}
	_, err = fmt.Fprintf(stdout, "Student %s can get a new account in %s. If the old one is still gone, the next plan creates it.\n", opts.student, opts.target)
	return err
}

// setGradYear saves a graduation year that a person gives.
func setGradYear(ctx context.Context, settings *config.Settings, opts accountOptions, stdout io.Writer) (err error) {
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
	// A run that goes on with an approved rollover would find another year than the
	// person who approved it saw.
	if err := planstore.CheckNoRollover(ctx, &db.View, settings, time.Now()); err != nil {
		return err
	}
	students, err := db.Students(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(students, func(s store.SavedStudent) bool { return s.StudentNumber == opts.student })
	switch {
	case i < 0:
		return fmt.Errorf("student %q is not in any import", opts.student)
	case students[i].GradYear != 0:
		return fmt.Errorf("the SIS gives student %s the graduation year %d, and that one is used. Correct it there", opts.student, students[i].GradYear)
	}
	year := store.GradYear{StudentNumber: opts.student, Year: opts.gradYear}
	latest, _, err := db.LatestImport(ctx)
	if err != nil {
		return err
	}
	status, err := rollover.Load(ctx, &db.View, settings, time.Now())
	if err != nil {
		return err
	}
	// Without a school year, the next import in a certain one starts the comparison.
	if schoolYear, certain := status.SchoolYearEnd(latest.ImportedAt); certain && students[i].LastImportID == latest.ID {
		year.Grade, year.SchoolYear = students[i].Grade, schoolYear
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	event := audit.Event{
		Kind: kindGradYear, StudentNumber: opts.student, Person: person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("Graduation year %d: %s", opts.gradYear, opts.reason),
	}
	if err := log.Record(ctx, event); err != nil {
		return err
	}
	event.Result = audit.ResultOK
	if err = db.SaveGradYears(ctx, []store.GradYear{year}); err != nil {
		event.Result = audit.ResultFailed
	}
	if logErr := log.Record(ctx, event); logErr != nil || err != nil {
		return errors.Join(err, logErr)
	}
	_, err = fmt.Fprintf(stdout, "Student %s now has the graduation year %d. The next plan makes the changes that follow from it.\n", opts.student, opts.gradYear)
	return err
}
