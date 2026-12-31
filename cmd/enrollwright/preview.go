// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/connector/google"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/importer"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const previewUsage = `Usage: enrollwright preview --config PATH [--db PATH] [--secrets PATH]
           [--create-db] [--details] [--show-names] [--school-year YEAR]
           [--format json|csv --out FILE]

Shows what a run would change in each directory. No account is changed, and no
username is saved. The SIS export is imported first, just as "import" does it. If
there is no new export, the preview uses the last import.

  --config PATH       The settings file
  --db PATH           The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH      The folder with the credentials of real directories
                      (default "` + defaultSecrets + `" in the current folder)
  --create-db         Create the database if it does not exist. Use it only for
                      the first import, so that a mistyped path is noticed later
  --details           List every change, not only how many there are
  --show-names        Add names, usernames and email addresses
  --school-year YEAR  The year in which the export's school year ends, such as
                      2027. If the date of the import does not show it, students who
                      need a graduation year may have to wait without this
  --format FORMAT     Also write every change to a file, as json or csv
  --out FILE          The file to write. It must not exist yet

Exit codes: 0 nothing to change, 10 changes are ready, 11 the changes need
approval, 2 the export, settings or arguments were rejected, 1 any other error.
`

// The exit codes of a preview, besides 1 and 2.
var previewCodes = map[preview.Status]int{
	preview.StatusNoChanges:     0,
	preview.StatusReady:         10,
	preview.StatusNeedsApproval: 11,
}

type previewOptions struct {
	settings, database, secrets string
	create                      bool
	details, showNames          bool
	schoolYear                  int
	format, out                 string

	// rollover plans the yearly rollover, with new passwords for these grades.
	rollover    bool
	resetGrades []core.Grade
}

// errNoConnector means the settings name a real directory that has no connector, or
// don't say how to reach it.
var errNoConnector = errors.New("can't connect to a real directory of this kind")

// errWrongSchoolYear means a plan was not saved because of --school-year.
var errWrongSchoolYear = errors.New("no plan was saved")

// errNoRollover means that there can be no rollover plan now.
var errNoRollover = errors.New("no rollover plan was made")

const privacyReminder = "Privacy reminder: this has student names in it. Share it only with staff who need them, never post it in an issue, and delete any copy when you are done."

// runPreview is previewCommand, but stops cleanly on Ctrl+C.
func runPreview(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return previewCommand(ctx, args, stdout, stderr)
}

func previewCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("preview", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, previewUsage) }
	var opts previewOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	flags.BoolVar(&opts.create, "create-db", false, "")
	flags.BoolVar(&opts.details, "details", false, "")
	flags.BoolVar(&opts.showNames, "show-names", false, "")
	flags.IntVar(&opts.schoolYear, "school-year", 0, "")
	flags.StringVar(&opts.format, "format", "", "")
	flags.StringVar(&opts.out, "out", "", "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if opts.settings == "" || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	if !schoolYearOK(flags, opts.schoolYear, stderr) {
		return 2
	}
	wrong := func(problem string) int {
		_, _ = fmt.Fprintln(stderr, "enrollwright:", problem)
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case given["format"] && opts.format != "json" && opts.format != "csv":
		return wrong("--format must be json or csv")
	case given["format"] != given["out"] || given["out"] && strings.TrimSpace(opts.out) == "":
		return wrong("--format and --out FILE are used together")
	}
	if given["out"] {
		// The import can take a while, so notice this first.
		if problem := outProblem(opts.out); problem != "" {
			return wrong(problem)
		}
	}

	made, err := makePreview(ctx, opts, stdout, stderr)
	if err != nil {
		return previewFailed(err, stderr)
	}
	if err := writePreview(made, opts, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		return 1
	}
	return previewCodes[made.Status()]
}

// outProblem says why a new file can't be written there, or nothing.
func outProblem(path string) string {
	if _, err := os.Lstat(path); err == nil {
		return path + " already exists. Choose another file for --out"
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return "the folder for --out does not exist: " + filepath.Dir(path)
	}
	return ""
}

// previewFailed prints why there is no preview and returns the exit code.
func previewFailed(err error, stderr io.Writer) int {
	_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
	_, invalid := errors.AsType[config.Problems](err)
	_, rejected := errors.AsType[*importer.Rejection](err)
	if invalid || rejected || errors.Is(err, errNoConnector) || errors.Is(err, errWrongSchoolYear) || errors.Is(err, errNoRollover) || errors.Is(err, preview.ErrGroups) {
		return 2
	}
	return 1
}

// makePreview imports the export and works out the preview.
func makePreview(ctx context.Context, opts previewOptions, stdout, stderr io.Writer) (_ *preview.Preview, err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return nil, err
	}
	db, err := openForImport(ctx, opts.database, opts.create)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	made, yearProblem, err := previewIn(ctx, db, settings, opts, true, stdout, stderr)
	if err != nil {
		return nil, err
	}
	// The SIS can move students up earlier or later than usual, so a person may
	// say otherwise. But the year may just as well be left over in a script.
	if yearProblem != "" {
		_, _ = fmt.Fprintf(stderr, "Warning: %s\n", yearProblem)
	}
	return made, nil
}

// previewIn does the work of makePreview in an open database. YearProblem is not
// empty if the school year does not match the date of the import. If anyServer is
// true, a target may be read from another server than the last plan used.
func previewIn(ctx context.Context, db *store.Store, settings *config.Settings, opts previewOptions, anyServer bool, stdout, stderr io.Writer) (made *preview.Preview, yearProblem string, err error) {
	if !opts.rollover {
		if err := planstore.CheckNoRollover(ctx, &db.View, settings, time.Now()); err != nil {
			return nil, "", err
		}
	}
	// Before the import, because that can delete the export.
	readers, err := openReaders(settings, opts.secrets)
	if err != nil {
		return nil, "", err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	if err := preferLastServers(ctx, &db.View, settings, opts.secrets, readers, anyServer); err != nil {
		return nil, "", err
	}
	printWarnings(settings, stderr)
	report, err := readExport(ctx, db, settings, nil, stderr)
	if rejection, ok := errors.AsType[*importer.Rejection](err); ok && rejection.NoExport {
		latest, found, latestErr := db.LatestImport(ctx)
		if latestErr != nil {
			return nil, "", latestErr
		}
		if !found {
			return nil, "", err
		}
		_, err = fmt.Fprintf(stdout, "There is no new export (%s).\nThe last import is used instead: %s from %s, with %d students, %d active.\n",
			rejection.Problems[0], latest.Source, latest.ImportedAt.In(settings.District.Timezone).Format("January 2, 2006 at 15:04"),
			latest.StudentCount, latest.ActiveCount)
	} else if err == nil {
		// If the export can't be cleared away, the students are saved all the
		// same, so the preview is right.
		err = printImport(report, stdout, stderr)
	}
	if err != nil {
		return nil, "", err
	}
	if opts.rollover {
		// The import can be the one that shows that the SIS has moved.
		status, err := rollover.Load(ctx, &db.View, settings, time.Now())
		if err != nil {
			return nil, "", err
		}
		if err := status.CheckSchoolYear(opts.schoolYear); err != nil {
			return nil, "", fmt.Errorf("%w: %w", errNoRollover, err)
		}
		opts.schoolYear = status.Year + 1
	}
	made, err = preview.Make(ctx, preview.Input{
		Settings: settings, Students: &db.View, Readers: readers, Today: time.Now(), SchoolYearEnd: opts.schoolYear,
		Rollover: opts.rollover, ResetGrades: opts.resetGrades,
	})
	if err != nil {
		return nil, "", err
	}
	for _, reader := range readers {
		if p, ok := reader.(pinned); ok && p.Notice() != "" {
			_, _ = fmt.Fprintf(stderr, "Warning: %s: %s\n", reader.Name(), p.Notice())
		}
	}
	if n := made.NeedSchoolYear; n > 0 {
		who := "1 student waits"
		if n > 1 {
			who = fmt.Sprintf("%d students wait", n)
		}
		_, _ = fmt.Fprintf(stderr, "Warning: %s, because a graduation year is needed and the school year is not certain. "+
			"Nothing is done for them until it is. Everyone else's changes go on. If you know the school year, add --school-year to \"preview\" or \"plan create\".\n", who)
	}
	pending := make([]store.PendingDisable, len(made.Waiting))
	for i, w := range made.Waiting {
		pending[i] = store.PendingDisable{StudentNumber: w.StudentNumber, Due: w.Due, Reason: w.Reason}
	}
	if err := db.SavePendingDisables(ctx, pending, time.Now()); err != nil {
		return nil, "", err
	}
	review := make([]store.ReviewItem, 0, len(made.Checked.Review()))
	for _, item := range made.Checked.Review() {
		review = append(review, store.ReviewItem{StudentNumber: item.StudentNumber, Kind: string(item.Kind), Detail: item.Detail})
	}
	if err := db.SaveLatestReview(ctx, review, time.Now()); err != nil {
		return nil, "", err
	}
	year, certain := made.Rollover.SchoolYearEnd(made.Import.ImportedAt)
	if opts.schoolYear != 0 && certain && year != opts.schoolYear {
		yearProblem = fmt.Sprintf("--school-year is %d, but the last import is from the school year that ends in %d. If %d is wrong, so are the graduation years that are worked out from it, and any username made from them.",
			opts.schoolYear, year, opts.schoolYear)
	}
	return made, yearProblem, nil
}

// memoryFiles is empty except in tests of a whole district, for which a file is too
// slow. By the path under file_targets, it holds the core.Connector to use instead.
var memoryFiles sync.Map

// openReaders prepares every target in a way that can't write. The credentials of
// real directories come from the secrets folder. Call closeReaders in the end.
func openReaders(settings *config.Settings, secretsFolder string) (map[config.Target]core.Reader, error) {
	readers := map[config.Target]core.Reader{}
	for _, target := range settings.Targets {
		var reader core.Reader
		var err error
		path, isFile := settings.FileTargets[target]
		inMemory, isInMemory := memoryFiles.Load(path)
		switch {
		case isFile && isInMemory:
			reader = inMemory.(core.Connector)
		case isFile:
			reader, err = file.OpenReader(string(target), path)
		case target == config.TargetGoogle:
			var options google.Options
			if options, err = googleOptions(settings, secretsFolder); err == nil {
				reader, err = google.OpenReader(options)
			}
		case target == config.TargetAD:
			var options ad.Options
			if options, err = adOptions(settings, secretsFolder); err == nil {
				reader, err = ad.OpenReader(options)
			}
		case target == config.TargetEntra:
			var options entra.Options
			if options, err = entraOptions(settings, secretsFolder); err == nil {
				reader, err = entra.OpenReader(options)
			}
		default:
			err = fmt.Errorf("%w, so %s needs a CSV file under file_targets", errNoConnector, target)
		}
		if err != nil {
			return nil, err
		}
		readers[target] = reader
	}
	return readers, nil
}

func writePreview(made *preview.Preview, opts previewOptions, stdout, stderr io.Writer) error {
	report, err := made.Report(opts.showNames)
	if err != nil {
		return err
	}
	if opts.showNames {
		_, _ = fmt.Fprintln(stderr, privacyReminder)
	}
	if _, err := fmt.Fprintln(stdout); err != nil {
		return err
	}
	if err := report.WriteText(stdout, opts.details); err != nil {
		return err
	}
	if opts.format != "" {
		write := report.WriteJSON
		if opts.format == "csv" {
			write = report.WriteCSV
		}
		var text bytes.Buffer
		if err := write(&text); err != nil {
			return err
		}
		if err := writeNew(opts.out, text.Bytes()); err != nil {
			if errors.Is(err, fs.ErrExist) {
				err = fmt.Errorf("%s already exists, and was not changed", opts.out)
			}
			return err
		}
		if _, err := fmt.Fprintf(stdout, "Wrote %s.\n", opts.out); err != nil {
			return err
		}
	}
	return nil
}
