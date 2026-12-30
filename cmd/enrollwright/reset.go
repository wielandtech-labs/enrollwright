// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const resetUsage = `Usage: enrollwright passwords reset --student-number N --config PATH
           [--db PATH] [--secrets PATH] [--show-names]
       enrollwright passwords retry --config PATH [--db PATH] [--secrets PATH]
           [--show-names]
       enrollwright passwords status --config PATH [--db PATH]

reset gives one active student a new passphrase in every directory, and shows it
once. If a later directory can't be written, the password is kept, encrypted, for
at most 14 days. retry sends every such password again, and status lists the
students whose passwords may differ until then.

A reset is refused if one of the student's accounts is turned off, is in a target
that is turned off, or must not be touched.

  --student-number N  The student, with any zeros at the start
  --config PATH       The settings file
  --db PATH           The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH      The folder with the credentials, the audit key and the data key
                      (default "` + defaultSecrets + `" in the current folder)
  --show-names        Add the directory's own error messages, which can contain names

Exit codes: 0 every account has the password, 12 some do not, or may not, 2 the
settings or arguments were rejected, 1 the reset was refused, or any other error.
`

type resetOptions struct {
	settings, database, secrets, student string
	showNames                            bool
}

func resetCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("passwords "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, resetUsage) }
	var opts resetOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	if args[0] != "status" {
		flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
		flags.BoolVar(&opts.showNames, "show-names", false, "")
	}
	if args[0] == "reset" {
		flags.StringVar(&opts.student, "student-number", "", "")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	opts.student = strings.TrimSpace(opts.student)
	if opts.settings == "" || flags.NArg() > 0 || args[0] == "reset" && opts.student == "" {
		flags.Usage()
		return 2
	}
	run := map[string]func(context.Context, resetOptions, io.Writer, io.Writer) (bool, error){
		"reset": resetPassword, "retry": retryResets, "status": resetStatus,
	}[args[0]]
	left, err := run(ctx, opts, stdout, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, errNoConnector) {
			return 2
		}
		return 1
	}
	if left {
		return exitPartial
	}
	return 0
}

// withReset opens what a reset needs, and closes it again.
func withReset(ctx context.Context, opts resetOptions, stderr io.Writer, use func(reset.Input) error) error {
	person, err := currentPerson()
	if err != nil {
		return err
	}
	return useReset(ctx, opts, person, store.OpenExisting, stderr, use)
}

// useReset is withReset for a person who may not be the one running the program.
func useReset(ctx context.Context, opts resetOptions, person string, open func(context.Context, string) (*store.Store, error),
	stderr io.Writer, use func(reset.Input) error,
) (err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return err
	}
	db, err := open(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return resetIn(ctx, db, keys, settings, opts.secrets, person, stderr, use)
}

// resetIn is withReset for a database that is open already.
func resetIn(ctx context.Context, db *store.Store, keys *secrets.Store, settings *config.Settings, secretsFolder, person string,
	stderr io.Writer, use func(reset.Input) error,
) (err error) {
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	enabled, err := db.EnabledTargets(ctx)
	if err != nil {
		return err
	}
	readers, err := openReaders(settings, secretsFolder)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	connectors, closeAll, err := openConnectors(settings, secretsFolder, enabled, nil)
	defer func() { err = errors.Join(err, closeAll()) }()
	if err != nil {
		return err
	}
	writers := map[config.Target]core.Reader{}
	for target, conn := range connectors {
		writers[target] = conn
	}
	// A student who can't sign in shouldn't have to wait for one domain controller.
	const anyServer = true
	if err := preferLastServers(ctx, &db.View, settings, secretsFolder, writers, anyServer); err != nil {
		return err
	}
	err = use(reset.Input{
		Settings: settings, DB: db, Keys: keys, Log: log, Readers: readers, Connectors: connectors, Person: person, Now: time.Now,
	})
	for _, conn := range connectors {
		if p, ok := conn.(pinned); ok && p.Notice() != "" {
			_, _ = fmt.Fprintf(stderr, "Warning: %s: %s\n", conn.Name(), p.Notice())
		}
	}
	return err
}

func resetPassword(ctx context.Context, opts resetOptions, stdout, stderr io.Writer) (left bool, err error) {
	err = withReset(ctx, opts, stderr, func(in reset.Input) error {
		r, err := reset.Reset(ctx, in, opts.student)
		if _, refused := errors.AsType[reset.Refusal](err); refused {
			return fmt.Errorf("the password was not reset, because %w. Nothing was changed", err)
		}
		if r == nil {
			return err
		}
		left = !r.Done()
		if printErr := printReset(r, opts, stdout, stderr); printErr != nil {
			// It can't be shown again.
			err = errors.Join(err, fmt.Errorf("the password could not be shown, so reset it again: %w", printErr))
		}
		return err
	})
	return left, err
}

func printReset(r *reset.Result, opts resetOptions, stdout, stderr io.Writer) error {
	var b strings.Builder // written in one go, so that nothing comes between
	_, _ = fmt.Fprintf(&b, "Student %s, grade %s, school %s.\n", r.Student.StudentNumber, r.Student.Grade, r.Student.School)
	switch {
	case r.Unclear:
		b.WriteString("The password may or may not have been changed, because there was no clear answer. Reset it again.\n")
	case r.Password.IsZero():
		b.WriteString("The password was not changed. The old one still works.\n")
	default:
		_, _ = fmt.Fprintf(&b, "\n  New password: %s\n\nIt is not shown again.", r.Password.Reveal())
		if r.MustChange {
			b.WriteString(" The student has to choose another one at the next sign-in.")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	printResetAccounts(&b, "", r.Accounts, opts, stderr)
	for _, name := range r.Missing {
		_, _ = fmt.Fprintf(&b, "%s: no account is linked to the student. One that is made there later gets another password.\n", name)
	}
	if !r.Password.IsZero() && !r.Done() {
		b.WriteString("\nThe passwords differ until \"enrollwright passwords retry\" has worked, or another reset.\n")
	}
	_, err := io.WriteString(stdout, b.String())
	return err
}

func printResetAccounts(b *strings.Builder, start string, accounts []reset.Account, opts resetOptions, stderr io.Writer) {
	warned := false
	for _, a := range accounts {
		text := "has the new password"
		if !a.Done {
			text = "does not have the new password for certain, because " + a.Why
			if opts.showNames && a.Detail != "" {
				text += fmt.Sprintf(" (%q)", a.Detail)
				if !warned {
					_, _ = fmt.Fprintln(stderr, privacyReminder)
					warned = true
				}
			}
		}
		_, _ = fmt.Fprintf(b, "%s%s: %s %s.\n", start, a.Name, a.Username, text)
	}
}

func retryResets(ctx context.Context, opts resetOptions, stdout, stderr io.Writer) (left bool, err error) {
	err = withReset(ctx, opts, stderr, func(in reset.Input) error {
		done, retryErr := reset.Retry(ctx, in)
		var b strings.Builder
		for _, r := range done {
			printResetAccounts(&b, "Student "+r.StudentNumber+": ", r.Accounts, opts, stderr)
			if r.Why != "" {
				_, _ = fmt.Fprintf(&b, "Student %s: not tried, because %s.\n", r.StudentNumber, r.Why)
			}
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		if _, err := io.WriteString(stdout, b.String()); err != nil {
			return errors.Join(retryErr, err)
		}
		if retryErr != nil {
			return retryErr
		}
		list, err := reset.Status(ctx, &in.DB.View)
		if err != nil {
			return err
		}
		left = len(list) > 0
		return printOutOfStep(list, in.Settings, stdout)
	})
	return left, err
}

func resetStatus(ctx context.Context, opts resetOptions, stdout, _ io.Writer) (left bool, err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return false, err
	}
	view, err := store.OpenReadOnly(ctx, opts.database)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	list, err := reset.Status(ctx, view)
	if err != nil {
		return false, err
	}
	return len(list) > 0, printOutOfStep(list, settings, stdout)
}

func printOutOfStep(list []reset.OutOfStep, settings *config.Settings, stdout io.Writer) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(stdout, "Every password reset has reached all of the student's accounts.")
		return err
	}
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "STUDENT\tRESET\tHAS THE PASSWORD\tMAY HAVE ANOTHER\tWHAT TO DO") // Flush reports any failure
	for _, s := range list {
		var have, others []string
		for _, a := range s.Accounts {
			if a.Done {
				have = append(have, a.Connector)
			} else {
				others = append(others, a.Connector)
			}
		}
		if have == nil {
			have = []string{"-"}
		}
		what := "reset the password again"
		if s.Waiting {
			what = "run \"enrollwright passwords retry\" before " + localTime(s.ExpiresAt, settings)
		}
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\n", s.StudentNumber, localTime(s.At, settings), strings.Join(have, ", "), strings.Join(others, ", "), what)
	}
	return t.Flush()
}
