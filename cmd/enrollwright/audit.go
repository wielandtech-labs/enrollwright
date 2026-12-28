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
	"os/user"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const auditUsage = `Usage: enrollwright audit <command>

Commands:
  search [--student-number N] [--since DATE] [--format table|csv]
      Show what was done, oldest first. DATE is a day in UTC, such as
      2027-07-01. Without --student-number, it shows every student.
  verify [--expect NUMBER:CODE]
      Check that nobody edited the log, and print the last event's number and
      code. Only --expect, with one noted earlier, shows whether the newest
      events were removed since.
  new-key --reason TEXT
      Go on with a new key after the log's key was lost, such as after a move to
      another Windows server. Older events stay, but can't be checked any more.

  --db PATH        The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH   The folder that holds the key, for verify and new-key
                   (default "` + defaultSecrets + `" in the current folder)
`

func runAudit(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return auditCommand(ctx, args, stdout, stderr)
}

// auditCommand returns 0 if it worked, 1 if it didn't or the log was edited,
// and 2 for wrong arguments.
func auditCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, auditUsage)
		return 2
	}
	if len(args) == 0 {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("audit "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, auditUsage) }
	database := flags.String("db", defaultDatabase, "")
	var folder, student, since, format, reason, expected string
	switch command {
	case "search":
		flags.StringVar(&student, "student-number", "", "")
		flags.StringVar(&since, "since", "", "")
		flags.StringVar(&format, "format", "table", "")
	case "verify":
		flags.StringVar(&folder, "secrets", defaultSecrets, "")
		flags.StringVar(&expected, "expect", "", "")
	case "new-key":
		flags.StringVar(&folder, "secrets", defaultSecrets, "")
		flags.StringVar(&reason, "reason", "", "")
	default:
		return wrongUsage("")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		return wrongUsage("")
	}
	// An empty value, such as from an unset variable in a script, must not
	// widen the search.
	empty := ""
	flags.Visit(func(f *flag.Flag) {
		if strings.TrimSpace(f.Value.String()) == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		return wrongUsage("--" + empty + " is empty")
	}

	var err error
	switch command {
	case "search":
		var start time.Time
		if since != "" {
			if start, err = time.Parse(time.DateOnly, since); err != nil {
				return wrongUsage("--since must be a date such as 2027-07-01")
			}
		}
		if format != "table" && format != "csv" {
			return wrongUsage("--format must be table or csv")
		}
		err = auditSearch(ctx, *database, student, start, format, stdout, stderr)
	case "verify":
		var expect *audit.Checkpoint
		if expected != "" {
			c, err := audit.ParseCheckpoint(expected)
			if err != nil {
				return wrongUsage("--expect: " + err.Error())
			}
			expect = &c
		}
		err = auditVerify(ctx, *database, folder, expect, stdout)
	case "new-key":
		if reason == "" {
			return wrongUsage("--reason is required")
		}
		err = auditNewKey(ctx, *database, folder, reason, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		return 1
	}
	return 0
}

func auditSearch(ctx context.Context, database, student string, since time.Time, format string, stdout, stderr io.Writer) (err error) {
	view, err := store.OpenReadOnly(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	newWriter := audit.NewTableWriter
	if format == "csv" {
		newWriter = audit.NewCSVWriter
	}
	out, err := newWriter(stdout)
	if err != nil {
		return err
	}
	found := 0
	err = view.EachAuditEvent(ctx, student, since, func(e store.AuditEvent) error {
		found++
		return out.Write(e)
	})
	if err := errors.Join(err, out.Flush()); err != nil {
		return err
	}
	if found == 0 {
		_, _ = fmt.Fprintln(stderr, "No events found.")
	}
	return nil
}

func auditVerify(ctx context.Context, database, folder string, expect *audit.Checkpoint, stdout io.Writer) (err error) {
	view, err := store.OpenReadOnly(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	keys, err := secrets.Open(folder)
	if err != nil {
		return err
	}
	report, err := audit.Verify(ctx, view, keys, expect)
	if err != nil {
		return err
	}
	if report.Events == 0 {
		_, err = fmt.Fprintln(stdout, "The audit log is empty.")
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Checked %d events and found no edits.\nThe last event is %s. Note it outside this server and give it to --expect next time, to see if events were removed.\n",
		report.Events-report.Unchecked, report.Last); err != nil {
		return err
	}
	if report.Unchecked > 0 {
		_, err = fmt.Fprintf(stdout, "Events 1 to %d can't be checked: they were made with an earlier key. %q started a new key at %s (reason: %q).\n",
			report.Unchecked, report.NewKey.Person, report.NewKey.At, report.NewKey.Reason)
	}
	return err
}

func auditNewKey(ctx context.Context, database, folder, reason string, stdout io.Writer) (err error) {
	// A mistyped folder would otherwise get a key that the service never sees.
	if _, err := os.Stat(folder); err != nil {
		return fmt.Errorf("open the secrets folder: %w. Check --secrets, or store a credential first to create it", err)
	}
	person, err := currentPerson()
	if err != nil {
		return err
	}
	keys, err := secrets.Open(folder)
	if err != nil {
		return err
	}
	db, err := store.OpenExisting(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := audit.NewKey(ctx, db, keys, time.Now, person, reason); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Started a new audit key in %s. Events from before it can't be checked any more.\n", folder)
	return err
}

// currentPerson returns the operating system user, for the audit log. On Linux
// it includes the user's number, because the name can come from $USER if the
// system doesn't know the number, as in some containers.
func currentPerson() (string, error) {
	u, err := user.Current()
	if uid := os.Getuid(); uid >= 0 { // -1 on Windows
		if err != nil {
			return fmt.Sprintf("uid %d", uid), nil
		}
		return fmt.Sprintf("%s (uid %d)", u.Username, uid), nil
	}
	if err != nil {
		return "", fmt.Errorf("find out who is running this command: %w", err)
	}
	return u.Username, nil
}
