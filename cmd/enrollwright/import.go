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
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/importer"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const importUsage = `Usage: enrollwright import --config PATH [--db PATH] [--create-db]
       enrollwright import accept ID --reason TEXT --config PATH [--db PATH]
           [--secrets PATH]

Reads the SIS export named in the settings and saves its students. No account
is changed. The export is accepted whole or not at all.

An export that too many active students are gone from is rejected with an ID,
even if others replaced them. If that is right, "import accept" imports that one
export. It must not have changed since.

  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --create-db     Create the database if it does not exist. Use it only for the
                  first import, so that a mistyped path is noticed later
  --reason TEXT   Why the drop is right. It is kept in the audit log for good, so
                  don't name students
  --secrets PATH  The folder that holds the audit log's key
                  (default "` + defaultSecrets + `" in the current folder)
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
	accepting := len(args) > 0 && args[0] == "accept"
	if accepting {
		args = args[1:]
	}
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, importUsage) }
	var opts importOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	if accepting {
		flags.StringVar(&opts.reason, "reason", "", "")
		flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	} else {
		flags.BoolVar(&opts.create, "create-db", false, "")
	}
	ids, err := parseAnywhere(flags, args)
	if err != nil {
		return 2
	}
	wrong := opts.settings == "" || len(ids) > 0
	if accepting {
		wrong = opts.settings == "" || len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || strings.TrimSpace(opts.reason) == ""
	}
	if wrong {
		flags.Usage()
		return 2
	}
	if accepting {
		opts.accept = ids[0]
	}

	report, err := importExport(ctx, opts, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		_, rejected := errors.AsType[*importer.Rejection](err)
		if invalid || rejected {
			return 2
		}
		return 1
	}

	if err := printImport(report, stdout, stderr); err != nil || report.ClearErr != nil {
		return 1
	}
	return 0
}

// parseAnywhere is flags.Parse, but flags work on either side of the other
// arguments, which it returns.
func parseAnywhere(flags *flag.FlagSet, args []string) ([]string, error) {
	var others []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return others, nil
		}
		others = append(others, flags.Arg(0))
		args = flags.Args()[1:]
	}
}

// printImport says what an import did. It fails only if stdout does.
func printImport(report importer.Report, stdout, stderr io.Writer) error {
	message := fmt.Sprintf("Imported %s: %d students, %d active.", report.File, report.Import.StudentCount, report.Import.ActiveCount)
	if report.LeftOut > 0 {
		message += fmt.Sprintf(" Left out %d historical (Enroll_Status 4).", report.LeftOut)
	}
	if report.Skipped {
		message = fmt.Sprintf("Skipped %s: it is the same as the last import.", report.File)
	}
	if _, err := fmt.Fprintln(stdout, message); err != nil {
		return err
	}
	if len(report.Warnings) > 0 {
		_, _ = fmt.Fprintf(stderr, "enrollwright: imported, but check these:%s\n", importer.List(report.Warnings))
	}
	if report.ClearErr != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: the students are saved, but the export could not be deleted or archived: %v\n", report.ClearErr)
	}
	return nil
}

type importOptions struct {
	settings, database string
	create             bool

	accept          string // the ID of a rejected export; the rest is only for that
	reason, secrets string
}

func importExport(ctx context.Context, opts importOptions, stderr io.Writer) (_ importer.Report, err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return importer.Report{}, err
	}
	db, err := openForImport(ctx, opts.database, opts.create)
	if err != nil {
		return importer.Report{}, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err := planstore.CheckNoRollover(ctx, &db.View, settings, time.Now()); err != nil {
		return importer.Report{}, err
	}
	var accept *importer.Acceptance
	if opts.accept != "" {
		if accept, err = acceptance(ctx, db, opts); err != nil {
			return importer.Report{}, err
		}
	}
	return readExport(ctx, db, settings, accept, stderr)
}

func openForImport(ctx context.Context, database string, create bool) (*store.Store, error) {
	if create {
		return store.Open(ctx, database)
	}
	db, err := store.OpenExisting(ctx, database)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w. Check --db, or add --create-db if this is the first import", err)
	}
	return db, err
}

// readExport imports the export that the settings name. Accept is nil unless a
// person accepted one that is over the limit.
//
// It also keeps track of the yearly rollover, and warns if the window was missed.
func readExport(ctx context.Context, db *store.Store, settings *config.Settings, accept *importer.Acceptance, stderr io.Writer) (importer.Report, error) {
	if err := rollover.Prepare(ctx, db, settings, time.Now()); err != nil {
		return importer.Report{}, err
	}
	report, importErr := runImporter(ctx, db, settings, accept, stderr)
	if importErr == nil {
		if err := rollover.Record(ctx, db, settings, time.Now()); err != nil {
			return report, err
		}
	}
	status, err := rollover.Load(ctx, &db.View, settings, time.Now())
	if err != nil {
		return report, errors.Join(importErr, err)
	}
	if warning := status.Warning(); warning != "" {
		_, _ = fmt.Fprintf(stderr, "Warning: %s\n", warning)
	}
	return report, importErr
}

const waitingNotice = "Waiting until"

func runImporter(ctx context.Context, db *store.Store, settings *config.Settings, accept *importer.Acceptance, stderr io.Writer) (importer.Report, error) {
	limit := importer.Limit{MaxDropPercent: settings.Limits.MaxImportDropPercent, Graduation: settings.IsGraduation, Accept: accept}
	if settings.Source.Preset() != "" {
		_, _ = fmt.Fprintln(stderr, config.ExperimentalNotice)
	}
	_, _ = fmt.Fprintf(stderr, waitingNotice+" the export has not changed for %s...\n", settings.Source.SettleFor)
	return importer.Run(ctx, db, settings.Source, settings.District.Timezone, limit)
}

func acceptance(ctx context.Context, db *store.Store, opts importOptions) (*importer.Acceptance, error) {
	person, err := currentPerson()
	if err != nil {
		return nil, err
	}
	return &importer.Acceptance{ID: opts.accept, Person: person, Reason: opts.reason, OpenLog: func() (*audit.Log, error) {
		keys, err := secrets.Open(opts.secrets)
		if err != nil {
			return nil, err
		}
		return audit.Open(ctx, db, keys, time.Now)
	}}, nil
}
