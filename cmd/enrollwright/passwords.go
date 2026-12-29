// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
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

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const passwordsUsage = `Usage: enrollwright passwords export --school CODE --out FILE --config PATH
           [--db PATH] [--secrets PATH]

Writes a page with the first passwords of one school's new accounts, and the new
ones from the rollover, to print and cut into a slip for each student. It can be written again until the passwords are
erased, 14 days after they were made. The audit log records each time.

  --school CODE   The school code, as in the SIS export
  --out FILE      The HTML file to write. It must not exist yet
  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key and the data key (default
                  "` + defaultSecrets + `" in the current folder)

Exit codes: 0 the page was written, 2 the settings or arguments were rejected,
1 there is nothing to print, or any other error.
`

const passwordsReminder = "Privacy reminder: anyone who has this file can sign in as these students. Print it, then delete it. Never email it or post it."

const kindPrintPasswords audit.Kind = "print_passwords"

type passwordsOptions struct {
	settings, database, secrets, school, out string
}

func runPasswords(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return passwordsCommand(ctx, args, stdout, stderr)
}

func passwordsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrong := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n", problem)
		return 2
	}
	if len(args) > 0 && slices.Contains([]string{"reset", "retry", "status"}, args[0]) {
		return resetCommand(ctx, args, stdout, stderr)
	}
	if len(args) == 0 || args[0] != "export" {
		_, _ = fmt.Fprint(stderr, passwordsUsage, "\n", resetUsage)
		return 2
	}
	flags := flag.NewFlagSet("passwords export", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, passwordsUsage) }
	var opts passwordsOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	flags.StringVar(&opts.school, "school", "", "")
	flags.StringVar(&opts.out, "out", "", "")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	opts.school = strings.TrimSpace(opts.school)
	if opts.settings == "" || opts.school == "" || strings.TrimSpace(opts.out) == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	if _, err := os.Lstat(opts.out); err == nil {
		return wrong(opts.out + " already exists. Choose another file for --out")
	}
	if info, err := os.Stat(filepath.Dir(opts.out)); err != nil || !info.IsDir() {
		return wrong("the folder for --out does not exist: " + filepath.Dir(opts.out))
	}

	if err := exportPasswords(ctx, opts, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, passwords.ErrUnknownSchool) || errors.Is(err, fs.ErrExist) {
			return 2
		}
		return 1
	}
	return 0
}

func exportPasswords(ctx context.Context, opts passwordsOptions, stdout, stderr io.Writer) (err error) {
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
	sheet, err := passwords.ReadSheet(ctx, &db.View, keys, opts.school, time.Now())
	if err != nil {
		return err
	}
	for _, left := range []struct {
		numbers []string
		why     string
	}{
		{sheet.Unclear, "the result of the change is not known. Go on with the plan to finish it"},
		{sheet.Unreadable, "the data key was lost or changed, so the password can't be read. Reset it in the directory"},
	} {
		if len(left.numbers) > 0 {
			_, _ = fmt.Fprintf(stderr, "Left out student %s: %s.\n", strings.Join(left.numbers, ", "), left.why)
		}
	}
	count := sheet.Count()
	if count == 0 {
		return fmt.Errorf("school %s has no first passwords to print, so no file was written. They are erased 14 days after they were made", opts.school)
	}
	page, err := sheet.HTML()
	if err != nil {
		return err
	}

	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	event := audit.Event{
		Kind: kindPrintPasswords, Person: person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("First passwords of school %s, %d in all.", opts.school, count),
	}
	// First the log: nobody gets passwords without a record of it.
	if err := log.Record(ctx, event); err != nil {
		return fmt.Errorf("no file was written, because the audit log could not be: %w", err)
	}
	writeErr := writeNew(opts.out, page)
	event.Result = audit.ResultOK
	if writeErr != nil {
		event.Result = audit.ResultFailed
	}
	if err := errors.Join(writeErr, log.Record(context.WithoutCancel(ctx), event)); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stderr, passwordsReminder)
	_, err = fmt.Fprintf(stdout, "Wrote %s with the first passwords of %d students. The first of them is erased on %s.\n",
		opts.out, count, localTime(sheet.Expires, settings))
	return err
}

// printWarnings prints what is allowed but risky in the settings.
func printWarnings(settings *config.Settings, stderr io.Writer) {
	for _, w := range settings.Warnings() {
		_, _ = fmt.Fprintln(stderr, "Warning:", w)
	}
}
