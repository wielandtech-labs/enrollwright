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
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/adopt"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const adoptUsage = `Usage: enrollwright adopt scan --out FILE --config PATH [--school-year YEAR]
           [--db PATH] [--secrets PATH]
       enrollwright adopt apply FILE --config PATH [--db PATH] [--secrets PATH]

Links accounts that exist already to their students, so that nobody gets a second
one. Until a scan has finished for a target, no account is created there.

  scan   Compare the accounts without a student number with the students of the last
         import, and write what it finds to a CSV file. It changes no directory
  apply  Carry out what you wrote in the accept column of that file: yes links the
         account to the student, and no means that it is someone else's. Leave it
         empty to decide later; until then the student gets no new account

  --out FILE          The CSV file to write. It must not exist yet
  --config PATH       The settings file
  --db PATH           The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH      The folder with the audit key and the credentials (default
                      "` + defaultSecrets + `" in the current folder)
  --school-year YEAR  The year that the school year of the last import ends in, such as
                      2027. Needed only in summer, if usernames depend on it

Exit codes: 0 done, 12 some accepted accounts were not linked, 2 the file, settings or
arguments were rejected, 1 any other error.
`

type adoptOptions struct {
	settings, database, secrets, file string
	schoolYear                        int
}

func runAdopt(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return adoptCommand(ctx, args, stdout, stderr)
}

func adoptCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, adoptUsage)
		return 2
	}
	if len(args) == 0 || args[0] != "scan" && args[0] != "apply" {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("adopt "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, adoptUsage) }
	var opts adoptOptions
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	if command == "scan" {
		flags.StringVar(&opts.file, "out", "", "")
		flags.IntVar(&opts.schoolYear, "school-year", 0, "")
	}
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	switch {
	case opts.settings == "":
		return wrongUsage("--config is required")
	case command == "scan" && len(others) > 0:
		return wrongUsage("")
	case command == "scan" && strings.TrimSpace(opts.file) == "":
		return wrongUsage("--out is required")
	case command == "apply" && len(others) != 1:
		return wrongUsage("give the file that \"adopt scan\" wrote")
	case !schoolYearOK(flags, opts.schoolYear, stderr):
		return 2
	}

	left := false
	if command == "scan" {
		err = adoptScan(ctx, opts, stdout, stderr)
	} else {
		opts.file = others[0]
		left, err = adoptApply(ctx, opts, stdout)
	}
	if err != nil {
		if errors.Is(err, rules.ErrSchoolYearUnknown) {
			err = fmt.Errorf("%w. To say which, add --school-year", err)
		}
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		_, rejected := errors.AsType[adopt.FileError](err)
		if invalid || rejected || errors.Is(err, fs.ErrExist) || errors.Is(err, errNoFolder) || errors.Is(err, errNoConnector) || errors.Is(err, rules.ErrSchoolYearUnknown) {
			return 2
		}
		return 1
	}
	if left {
		return exitPartial
	}
	return 0
}

var errNoFolder = errors.New("the folder for --out does not exist")

func adoptScan(ctx context.Context, opts adoptOptions, stdout, stderr io.Writer) (err error) {
	// Before anything slow.
	if _, err := os.Lstat(opts.file); err == nil {
		return fmt.Errorf("%s: %w. Choose another file for --out", opts.file, fs.ErrExist)
	}
	if info, err := os.Stat(filepath.Dir(opts.file)); err != nil || !info.IsDir() {
		return fmt.Errorf("%w: %s", errNoFolder, filepath.Dir(opts.file))
	}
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
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	readers, err := openReaders(settings, opts.secrets)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	const anyServer = true
	if err := preferLastServers(ctx, &db.View, settings, opts.secrets, readers, anyServer); err != nil {
		return err
	}
	printWarnings(settings, stderr)

	written := false
	report, err := adopt.Scan(ctx, adopt.ScanInput{
		Settings: settings, DB: db, Log: log, Readers: readers, Person: person, Now: time.Now, SchoolYearEnd: opts.schoolYear,
		Write: func(data []byte) error {
			err := writeNew(opts.file, data)
			written = err == nil
			return err
		},
	})
	if errors.Is(err, preview.ErrNoStudents) {
		err = fmt.Errorf("%w. Run \"enrollwright import\" first", err)
	}
	if err != nil {
		if written {
			err = errors.Join(err, os.Remove(opts.file)) // it can't be applied
		}
		return err
	}
	for _, reader := range readers {
		if p, ok := reader.(pinned); ok && p.Notice() != "" {
			_, _ = fmt.Fprintf(stderr, "Warning: %s: %s\n", reader.Name(), p.Notice())
		}
	}
	_, _ = fmt.Fprintln(stderr, privacyReminder)
	return printScan(report, opts.file, stdout)
}

func printScan(r *adopt.ScanReport, path string, stdout io.Writer) error {
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "TARGET\tALREADY LINKED\tPROPOSED\tCONFLICTS\tNO MATCH") // Flush reports any failure
	proposed := 0
	for _, c := range r.Targets {
		proposed += c.Proposed
		_, _ = fmt.Fprintf(t, "%s\t%d\t%d\t%d\t%d\n", c.Name, c.Linked, c.Proposed, c.Conflicts, c.None)
	}
	if err := t.Flush(); err != nil {
		return err
	}
	if len(r.Conflicts) > 0 {
		_, _ = fmt.Fprintln(stdout, "\nConflicts:")
		t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(t, "STUDENT\tTARGET\tMATCHED BY\tWHY")
		for _, m := range r.Conflicts {
			_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", m.StudentNumber, m.Target, m.Sign, m.Problem)
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	text := "No account needs a decision."
	if proposed+len(r.Conflicts) > 0 {
		text = "Write yes or no in its accept column, save it as CSV and run \"enrollwright adopt apply\" with it. " +
			"These students get no new account until you have decided."
	}
	_, err := fmt.Fprintf(stdout, "\nWrote scan %d to %s. No account was changed.\n%s\n", r.ID, path, text)
	return err
}

// adoptApply reports whether something that was accepted is left.
func adoptApply(ctx context.Context, opts adoptOptions, stdout io.Writer) (left bool, err error) {
	settings, err := config.Load(opts.settings)
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(opts.file)
	if err != nil {
		return false, err
	}
	person, err := currentPerson()
	if err != nil {
		return false, err
	}
	keys, err := secrets.Open(opts.secrets)
	if err != nil {
		return false, err
	}
	db, err := store.OpenExisting(ctx, opts.database)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	last, found, err := db.LastAdoptScan(ctx)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errors.New("this database has no finished scan. Run \"enrollwright adopt scan\" first")
	}
	decisions, err := adopt.Read(data, last)
	if err != nil {
		return false, err
	}
	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return false, err
	}
	enabled, err := db.EnabledTargets(ctx)
	if err != nil {
		return false, err
	}
	connectors, closeAll, err := openConnectors(settings, opts.secrets, enabled, nil)
	defer func() { err = errors.Join(err, closeAll()) }()
	if err != nil {
		return false, err
	}
	readers := map[config.Target]core.Reader{}
	for target, conn := range connectors {
		readers[target] = conn
	}
	const anyServer = false
	if err := preferLastServers(ctx, &db.View, settings, opts.secrets, readers, anyServer); err != nil {
		return false, err
	}
	report, err := adopt.Apply(ctx, adopt.ApplyInput{
		Settings: settings, DB: db, Log: log, Connectors: connectors, Person: person, Now: time.Now,
	}, decisions)
	if report != nil {
		err = errors.Join(printAdopted(report, stdout), err)
	}
	return report != nil && (len(report.Skipped) > 0 || report.Stopped != ""), err
}

func printAdopted(r *adopt.ApplyReport, stdout io.Writer) error {
	text := "Linked " + count(r.Linked, "account") + "."
	if r.Earlier > 0 {
		text += " Linked earlier: " + strconv.Itoa(r.Earlier) + "."
	}
	if r.Rejected > 0 {
		text += " Remembered " + count(r.Rejected, "account") + " as not the student's."
	}
	if r.Undecided > 0 {
		text += " Not decided yet: " + strconv.Itoa(r.Undecided) + "."
	}
	if _, err := fmt.Fprintln(stdout, text); err != nil {
		return err
	}
	if r.Stopped != "" {
		if _, err := fmt.Fprintf(stdout, "It stopped early, because %s. Apply the same file again to go on.\n", r.Stopped); err != nil {
			return err
		}
	}
	if len(r.Skipped) == 0 {
		return nil
	}
	_, _ = fmt.Fprintln(stdout, "\nNot done:")
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "STUDENT\tTARGET\tREASON") // Flush reports any failure
	for _, s := range r.Skipped {
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\n", s.StudentNumber, s.Target, s.Why)
	}
	return t.Flush()
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
