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

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/importer"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const importUsage = `Usage: enrollwright import --config PATH [--db PATH] [--create-db]

Reads the SIS export named in the settings and saves its students. No account
is changed. The export is accepted whole or not at all.

  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --create-db     Create the database if it does not exist. Use it only for the
                  first import, so that a mistyped path is noticed later
`

// runImport is importCommand, but stops cleanly on Ctrl+C.
func runImport(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return importCommand(ctx, args, stdout, stderr)
}

// importCommand returns 0 if the export was saved or was the same as the last one,
// 2 if it was rejected or the settings or arguments are wrong, and 1 for any
// other failure.
func importCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, importUsage) }
	settingsPath := flags.String("config", "", "")
	database := flags.String("db", defaultDatabase, "")
	create := flags.Bool("create-db", false, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *settingsPath == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}

	report, err := importExport(ctx, *settingsPath, *database, *create, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		_, rejected := errors.AsType[*importer.Rejection](err)
		if invalid || rejected {
			return 2
		}
		return 1
	}

	message := fmt.Sprintf("Imported %s: %d students, %d active.", report.File, report.Import.StudentCount, report.Import.ActiveCount)
	if report.LeftOut > 0 {
		message += fmt.Sprintf(" Left out %d historical (Enroll_Status 4).", report.LeftOut)
	}
	if report.Skipped {
		message = fmt.Sprintf("Skipped %s: it is the same as the last import.", report.File)
	}
	if _, err := fmt.Fprintln(stdout, message); err != nil {
		return 1
	}
	if len(report.Warnings) > 0 {
		_, _ = fmt.Fprintf(stderr, "enrollwright: imported, but check these:%s\n", importer.List(report.Warnings))
	}
	if report.ClearErr != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: the students are saved, but the export could not be deleted or archived: %v\n", report.ClearErr)
		return 1
	}
	return 0
}

func importExport(ctx context.Context, settingsPath, database string, create bool, stderr io.Writer) (_ importer.Report, err error) {
	settings, err := config.Load(settingsPath)
	if err != nil {
		return importer.Report{}, err
	}
	open := store.OpenExisting
	if create {
		open = store.Open
	}
	db, err := open(ctx, database)
	if errors.Is(err, fs.ErrNotExist) && !create {
		return importer.Report{}, fmt.Errorf("%w. Check --db, or add --create-db if this is the first import", err)
	}
	if err != nil {
		return importer.Report{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if settings.Source.Preset() != "" {
		_, _ = fmt.Fprintln(stderr, config.ExperimentalNotice)
	}
	_, _ = fmt.Fprintf(stderr, "Waiting until the export has not changed for %s...\n", settings.Source.SettleFor)
	return importer.Run(ctx, db, settings.Source, settings.District.Timezone)
}
