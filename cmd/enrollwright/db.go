// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const defaultDatabase = "enrollwright.db"

const dbUsage = `Usage: enrollwright db backup [--db PATH] BACKUP

Copies the database to the new file BACKUP, even while Enrollwright is running.
First passwords are left out.

  --db PATH   The database to copy (default "` + defaultDatabase + `" in the current folder)
`

func runDB(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "backup" {
		_, _ = fmt.Fprint(stderr, dbUsage)
		return 2
	}
	flags := flag.NewFlagSet("db backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, dbUsage) }
	database := flags.String("db", defaultDatabase, "")

	// The flag package stops at the first argument that is not a flag. Parse
	// what follows BACKUP too, so that --db works on either side of it.
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	destination := flags.Arg(0)
	if flags.NArg() > 1 {
		if err := flags.Parse(flags.Args()[1:]); err != nil {
			return 2
		}
		if flags.NArg() > 0 {
			destination = "" // more than one
		}
	}
	if destination == "" {
		flags.Usage()
		return 2
	}

	// Stopping with Ctrl+C still removes the unfinished copy.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := store.Backup(ctx, *database, destination); err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "Backed up %s to %s. First passwords are not included.\n", *database, destination); err != nil {
		return 1
	}
	return 0
}
