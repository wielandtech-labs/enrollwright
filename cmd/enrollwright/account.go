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
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const accountUsage = `Usage: enrollwright account allow-new STUDENT_NUMBER --target NAME --reason TEXT
                      --config PATH [--db PATH] [--secrets PATH]

Let a student whose account was deleted by hand get a new one. Until then, plans
list the student under "account_deleted". The next plan creates the account, with
the username that the student always had. This changes no account itself.

If the old account can still be restored in the directory, do that instead. It then
belongs to the student again.

  --target NAME   The directory: active_directory, entra or google
  --reason TEXT   Why. It is kept in the audit log for good, so don't name students
  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key (default "` + defaultSecrets + `" in the
                  current folder)

Exit codes: 0 done, 2 the settings or arguments were rejected, 1 any other error.
`

// kindAllowNew is the audit event for a new account in place of a deleted one.
const kindAllowNew audit.Kind = "allow_new_account"

type accountOptions struct {
	settings, database, secrets string
	student, target, reason     string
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
	if len(args) == 0 || args[0] != "allow-new" {
		return wrongUsage("")
	}
	flags := flag.NewFlagSet("account allow-new", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, accountUsage) }
	var opts accountOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	flags.StringVar(&opts.target, "target", "", "")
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
	case opts.target == "":
		return wrongUsage("--target is required")
	case strings.TrimSpace(opts.reason) == "":
		return wrongUsage("--reason is required")
	}
	opts.student = others[0]
	settings, err := config.Load(opts.settings)
	if err == nil {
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
