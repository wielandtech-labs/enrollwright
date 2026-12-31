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
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const holdUsage = `Usage: enrollwright hold <command> --config PATH [--db PATH] [--secrets PATH]

Commands:
  add STUDENT_NUMBER --until DATE --reason TEXT
                  Keep a student's accounts from being disabled
  list            Show the holds that have not ended
  remove STUDENT_NUMBER --reason TEXT
                  End a hold now

A hold is for a student who left but still needs the accounts, such as for summer
credit recovery. It only stops a disable. It never turns an account on. A plan that
was made before the hold leaves the student's disable out too.

  --until DATE    The last day of the hold, such as 2027-08-15, at most a year from
                  now. To extend a hold, remove it and add a new one
  --reason TEXT   Why. It is kept in the audit log for good, so don't name students
  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key (default "` + defaultSecrets + `" in the
                  current folder)

Exit codes: 0 done, 2 the settings or arguments were rejected, 1 any other error.
`

// The events in the audit log for holds.
const (
	kindAddHold    audit.Kind = "add_hold"
	kindRemoveHold audit.Kind = "remove_hold"
)

type holdOptions struct {
	settings, database, secrets string
	student, until, reason      string
	actor
}

// actor says who makes a change, and how to open the database for it: the dashboard
// waits a while for a run, and a command doesn't.
type actor struct {
	person string
	open   func(context.Context, string) (*store.Store, error)
}

// commandActor is the person who runs a command.
func commandActor() (actor, error) {
	person, err := currentPerson()
	return actor{person, store.OpenExisting}, err
}

func runHold(args []string, stdout, stderr io.Writer) int {
	return holdCommand(context.Background(), args, stdout, stderr)
}

func holdCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, holdUsage)
		return 2
	}
	if len(args) == 0 || !slices.Contains([]string{"add", "list", "remove"}, args[0]) {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("hold "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, holdUsage) }
	var opts holdOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	if command != "list" {
		flags.StringVar(&opts.reason, "reason", "", "")
	}
	if command == "add" {
		flags.StringVar(&opts.until, "until", "", "")
	}
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	switch {
	case opts.settings == "":
		return wrongUsage("--config is required")
	case command == "list" && len(others) > 0:
		return wrongUsage("")
	case command != "list" && len(others) != 1:
		return wrongUsage("give one student number")
	case command != "list" && strings.TrimSpace(opts.reason) == "":
		return wrongUsage("--reason is required")
	}
	if command != "list" {
		opts.student = others[0]
	}
	settings, err := config.Load(opts.settings)
	if err == nil && command != "list" {
		opts.actor, err = commandActor()
	}
	if err == nil {
		today := lifecycle.Day(time.Now().In(settings.District.Timezone))
		switch command {
		case "add":
			until, problem := holdUntil(opts.until, today)
			if problem != "" {
				return wrongUsage("--until " + problem)
			}
			err = holdAdd(ctx, opts, today, until, stdout)
		case "remove":
			err = holdRemove(ctx, opts, today, stdout)
		default:
			err = holdList(ctx, opts, settings, today, stdout, stderr)
		}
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

// holdUntil reads the last day of a hold. If it can't be used, problem says why.
func holdUntil(text string, today time.Time) (until time.Time, problem string) {
	until, err := time.Parse(time.DateOnly, text)
	switch {
	case err != nil:
		return time.Time{}, "must be a date such as 2027-08-15"
	case until.Before(today) || until.After(today.AddDate(1, 0, 0)):
		return time.Time{}, "must be between today and a year from now"
	}
	return until, ""
}

func holdList(ctx context.Context, opts holdOptions, settings *config.Settings, today time.Time, stdout, stderr io.Writer) (err error) {
	view, err := store.OpenReadOnly(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	holds, err := view.Holds(ctx, today)
	if err != nil {
		return err
	}
	if len(holds) == 0 {
		_, _ = fmt.Fprintln(stderr, "There are no holds.")
		return nil
	}
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "STUDENT\tTHROUGH\tADDED BY\tON\tREASON") // Flush reports any failure
	for _, h := range holds {
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%q\n", h.StudentNumber, h.Until.Format(time.DateOnly), h.Person, localTime(h.At, settings), h.Reason)
	}
	return t.Flush()
}

func holdAdd(ctx context.Context, opts holdOptions, today, until time.Time, stdout io.Writer) error {
	return changeHold(ctx, opts, func(db *store.Store, person string) (holdChange, error) {
		held, err := db.CheckHold(ctx, opts.student, today)
		if err == nil && held {
			err = fmt.Errorf("%w. To change it, remove it first", store.ErrHoldExists)
		}
		if err != nil {
			return holdChange{}, err
		}
		off, err := db.TurnedOff(ctx)
		if err != nil {
			return holdChange{}, err
		}
		day := until.Format(time.DateOnly)
		done := fmt.Sprintf("Added a hold for student %s through %s.", opts.student, day)
		if slices.ContainsFunc(off, func(a store.TurnedOff) bool { return a.StudentNumber == opts.student && !a.Created }) {
			done += "\nEnrollwright already turned off an account of this student. A hold doesn't turn it on again."
		}
		return holdChange{
			kind: kindAddHold, reason: fmt.Sprintf("Through %s: %s", day, opts.reason), done: done,
			save: func() error {
				return db.AddHold(ctx, store.Hold{StudentNumber: opts.student, Until: until, Reason: opts.reason, Person: person, At: time.Now()}, today)
			},
		}, nil
	}, stdout)
}

func holdRemove(ctx context.Context, opts holdOptions, today time.Time, stdout io.Writer) error {
	return changeHold(ctx, opts, func(db *store.Store, _ string) (holdChange, error) {
		held, err := db.CheckHold(ctx, opts.student, today)
		if err == nil && !held {
			err = store.ErrNoHold
		}
		return holdChange{
			kind: kindRemoveHold, reason: opts.reason,
			done: fmt.Sprintf("Removed the hold for student %s. If a disable is due, the next plan has it.", opts.student),
			save: func() error { return db.RemoveHold(ctx, opts.student) },
		}, err
	}, stdout)
}

type holdChange struct {
	kind         audit.Kind
	reason, done string
	save         func() error
}

// changeHold makes a change between two events in the audit log. Prepare checks
// that it can be made.
func changeHold(ctx context.Context, opts holdOptions, prepare func(db *store.Store, person string) (holdChange, error), stdout io.Writer) (err error) {
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return err
	}
	db, err := opts.open(ctx, opts.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := prepare(db, opts.person)
	if err != nil {
		return fmt.Errorf("student %q: %w", opts.student, err)
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	event := audit.Event{Kind: c.kind, StudentNumber: opts.student, Reason: c.reason, Person: opts.person, Result: audit.ResultStarted}
	if err := log.Record(ctx, event); err != nil {
		return err
	}
	event.Result = audit.ResultOK
	if err = c.save(); err != nil {
		event.Result = audit.ResultFailed
	}
	if logErr := log.Record(ctx, event); logErr != nil || err != nil {
		return errors.Join(err, logErr)
	}
	_, err = fmt.Fprintln(stdout, c.done)
	return err
}
