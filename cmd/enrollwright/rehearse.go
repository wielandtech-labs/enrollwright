// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rehearse"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const rehearseUsage = `Usage: enrollwright rehearse --plan ID --config PATH [--db PATH] [--secrets PATH]
           [--out FILE] [--show-names]

Compares a saved plan with the directories after staff did the same work by hand.
It changes nothing, neither in a directory nor in the database. The plan can have
expired, but Enrollwright must not have started to apply it.

docs/pilot-rehearsal.md has the steps for a rehearsal of the yearly rollover.

  --plan ID       The plan, as "rollover preview" or "plan list" shows it
  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the credentials and the audit key
                  (default "` + defaultSecrets + `" in the current folder)
  --out FILE      Also write every difference to a CSV file. It must not exist yet
  --show-names    Add names, usernames and email addresses, and every OU and group

Exit codes: 0 no differences, 10 there are differences, 2 the settings or arguments
were rejected, or the plan can't be compared, 1 any other error.
`

type rehearseOptions struct {
	planOptions
	out string
}

// errCannotCompare means that a comparison with this plan would be wrong.
var errCannotCompare = errors.New("the plan can't be compared")

func runRehearse(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return rehearseCommand(ctx, args, stdout, stderr)
}

func rehearseCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("rehearse", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, rehearseUsage) }
	var opts rehearseOptions
	flags.Int64Var(&opts.id, "plan", 0, "")
	flags.StringVar(&opts.settings, "config", "", "")
	flags.StringVar(&opts.database, "db", defaultDatabase, "")
	flags.StringVar(&opts.secrets, "secrets", defaultSecrets, "")
	flags.StringVar(&opts.out, "out", "", "")
	flags.BoolVar(&opts.showNames, "show-names", false, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if opts.settings == "" || opts.id < 1 || flags.NArg() > 0 {
		flags.Usage()
		return 2
	}
	toFile := false
	flags.Visit(func(f *flag.Flag) { toFile = toFile || f.Name == "out" })
	if toFile {
		problem := "--out needs a file name"
		if strings.TrimSpace(opts.out) != "" {
			problem = outProblem(opts.out)
		}
		if problem != "" {
			_, _ = fmt.Fprintln(stderr, "enrollwright:", problem)
			return 2
		}
	}

	differences := 0
	err := readPlans(ctx, opts.planOptions, func(settings *config.Settings, view *store.View, plans *planstore.Reader) error {
		report, err := rehearsal(ctx, settings, view, plans, opts, stdout, stderr)
		if err != nil {
			return err
		}
		differences = report.Differences()
		if opts.showNames {
			_, _ = fmt.Fprintln(stderr, privacyReminder)
		}
		if err := report.WriteText(stdout); err != nil {
			return err
		}
		if !toFile {
			return nil
		}
		var text bytes.Buffer
		if err := report.WriteCSV(&text); err != nil {
			return err
		}
		if err := writeNew(opts.out, text.Bytes()); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "\nWrote %s.\n", opts.out)
		return err
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		_, invalid := errors.AsType[config.Problems](err)
		if invalid || errors.Is(err, errNoConnector) || errors.Is(err, errCannotCompare) || errors.Is(err, store.ErrNoPlan) {
			return 2
		}
		return 1
	}
	if differences > 0 {
		return 10
	}
	return 0
}

// rehearsal reads the directories and compares them with the plan. Everything it
// gets can only read.
func rehearsal(ctx context.Context, settings *config.Settings, view *store.View, plans *planstore.Reader, opts rehearseOptions, stdout, stderr io.Writer) (_ *rehearse.Report, err error) {
	p, err := plans.Get(ctx, opts.id)
	if err != nil {
		return nil, err
	}
	made, err := plans.Progress(ctx, p)
	if err != nil {
		return nil, err
	}
	if started := p.State == planstore.StateApplying || p.State == planstore.StatePartial || p.State == planstore.StateApplied; started || len(made) > 0 {
		return nil, fmt.Errorf("%w: Enrollwright has started to apply plan %d, so the directories don't show what staff did", errCannotCompare, p.ID)
	}
	before, err := plans.Snapshots(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	imported, err := view.Import(ctx, p.ImportID)
	if err != nil {
		return nil, err
	}

	readers, err := openReaders(settings, opts.secrets)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	names := map[config.Target]string{}
	for target, name := range p.TargetNames {
		reader := readers[target]
		if reader == nil || reader.Name() != name {
			return nil, fmt.Errorf("%w: plan %d is for %s, and the settings don't name that directory for %s any more", errCannotCompare, p.ID, name, target)
		}
		names[target] = name
	}
	in := rehearse.Input{Settings: settings, Steps: p.Steps, Review: p.Review, Before: before, Now: map[config.Target]plan.Existing{}}
	for _, target := range settings.Targets {
		if names[target] == "" {
			continue // added to the settings later
		}
		in.Targets = append(in.Targets, target)
	}
	if err := preferLastServers(ctx, view, settings, opts.secrets, readers, true); err != nil {
		return nil, err
	}
	for _, target := range in.Targets {
		if in.Now[target], err = preview.ReadTarget(ctx, readers[target]); err != nil {
			return nil, err
		}
		if s, ok := readers[target].(pinned); ok && s.Notice() != "" {
			_, _ = fmt.Fprintf(stderr, "Warning: %s: %s\n", names[target], s.Notice())
		}
	}
	year := p.SchoolYear
	if year == 0 {
		year, _ = rules.SchoolYearEnd(imported.ImportedAt, settings)
	}
	matches, err := preview.FindMatches(ctx, preview.MatchInput{
		Settings: settings, Students: view, Existing: in.Now, Names: names, SchoolYearEnd: year,
	})
	if err != nil {
		return nil, err
	}
	in.Matches, in.Students = matches.List, matches.Students
	found, err := rehearse.Compare(in)
	if err != nil {
		return nil, err
	}

	enabled, err := view.EnabledTargets(ctx)
	if err != nil {
		return nil, err
	}
	on := apply.TargetsOn(enabled, names)
	for _, target := range in.Targets {
		if on[target] {
			_, _ = fmt.Fprintf(stderr, "Warning: %s is turned on, so Enrollwright may have made changes there with another plan. They look like work by staff.\n", names[target])
		}
	}
	header := fmt.Sprintf("Plan %d, made on %s from the import of %s on %s, and the directories on %s.\n", p.ID, localTime(p.CreatedAt, settings),
		imported.Source, localTime(imported.ImportedAt, settings), localTime(time.Now(), settings))
	if p.State == planstore.StateExpired {
		header += "The plan can't be applied any more: " + p.ClosedReason + ".\n"
	}
	if _, err := fmt.Fprintln(stdout, header); err != nil {
		return nil, err
	}
	return rehearse.NewReport(in, found, names, opts.showNames)
}

// takeSnapshots returns what each target held when a preview was made.
func takeSnapshots(ctx context.Context, view *store.View, settings *config.Settings, made *preview.Preview) (map[config.Target]plan.Snapshot, error) {
	saved, err := view.Students(ctx)
	if err != nil {
		return nil, err
	}
	numbers := make([]string, len(saved))
	for i, s := range saved {
		numbers[i] = s.StudentNumber
	}
	snapshots := map[config.Target]plan.Snapshot{}
	for target, existing := range made.Existing {
		if snapshots[target], err = plan.TakeSnapshot(settings, target, existing.Accounts, numbers); err != nil {
			return nil, err
		}
	}
	return snapshots, nil
}
