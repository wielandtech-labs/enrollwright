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
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const rolloverUsage = `Usage: enrollwright rollover status --config PATH [--db PATH]

Explains whether the SIS has moved to the new school year, and what waits for the
rollover. It only reads the database, and shows no student.

  --config PATH  The settings file
  --db PATH      The database (default "` + defaultDatabase + `" in the current folder)

Exit codes: 0 nothing to do, 11 a person has to look at the rollover, because the
SIS is ready or the window was missed, 2 the settings or arguments were rejected,
1 any other error.
`

func runRollover(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return rolloverCommand(ctx, args, stdout, stderr)
}

func rolloverCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "status" {
		_, _ = fmt.Fprint(stderr, rolloverUsage)
		return 2
	}
	flags := flag.NewFlagSet("rollover status", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, rolloverUsage) }
	settingsPath := flags.String("config", "", "")
	database := flags.String("db", defaultDatabase, "")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if *settingsPath == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}

	status, err := rolloverStatus(ctx, *settingsPath, *database)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid {
			return 2
		}
		return 1
	}
	if _, err := io.WriteString(stdout, status.Text()); err != nil {
		return 1
	}
	if status.NeedsPerson() {
		return 11
	}
	return 0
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
