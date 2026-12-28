// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const targetUsage = `Usage: enrollwright target <command> --config PATH [--db PATH] [--secrets PATH]

Commands:
  list          Show which targets may be changed
  enable NAME   Let "apply" change a target. Look at some previews first
  disable NAME  Stop "apply" from changing a target
  check NAME    Sign in to a real directory and list missing permissions and
                roles. It changes nothing, and it doesn't need the database

Every target starts turned off. A target that was a CSV file when it was turned on
must be turned on again once it is a real directory. The audit log records who
turned a target on or off.

  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key and the credentials of the
                  directories (default "` + defaultSecrets + `" in the current folder)

Exit codes: 0 done, 2 the settings or arguments were rejected, 1 any other error,
such as a problem that "check" found.
`

// The events in the audit log for turning a target on or off.
const (
	kindEnableTarget  audit.Kind = "enable_target"
	kindDisableTarget audit.Kind = "disable_target"
)

func runTarget(args []string, stdout, stderr io.Writer) int {
	return targetCommand(context.Background(), args, stdout, stderr)
}

func targetCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrongUsage := func(problem string) int {
		if problem != "" {
			_, _ = fmt.Fprintf(stderr, "enrollwright: %s\n\n", problem)
		}
		_, _ = fmt.Fprint(stderr, targetUsage)
		return 2
	}
	if len(args) == 0 || !slices.Contains([]string{"list", "enable", "disable", "check"}, args[0]) {
		return wrongUsage("")
	}
	command := args[0]
	flags := flag.NewFlagSet("target "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, targetUsage) }
	path := flags.String("config", "", "")
	database := flags.String("db", defaultDatabase, "")
	folder := flags.String("secrets", defaultSecrets, "")
	others, err := parseAnywhere(flags, args[1:])
	if err != nil {
		return 2
	}
	switch {
	case *path == "":
		return wrongUsage("--config is required")
	case command == "list" && len(others) > 0:
		return wrongUsage("")
	case command != "list" && len(others) != 1:
		return wrongUsage("give the name of one target, as it is in the settings")
	}
	failed := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, errNoConnector) {
			return 2
		}
		return 1
	}
	settings, err := config.Load(*path)
	if err != nil {
		return failed(err)
	}
	if command == "list" {
		err = targetList(ctx, settings, *database, *folder, stdout)
	} else {
		target := config.Target(others[0])
		if !slices.Contains(settings.Targets, target) {
			return wrongUsage(fmt.Sprintf("%q is not one of the targets in the settings", others[0]))
		}
		if command == "check" {
			err = targetCheck(ctx, settings, *folder, target, stdout)
		} else {
			err = targetSwitch(ctx, settings, *database, *folder, target, command == "enable", stdout)
		}
	}
	if err != nil {
		return failed(err)
	}
	return 0
}

// errCheckFailed means that "target check" printed at least one problem.
var errCheckFailed = errors.New("the check found problems")

// accessChecker is a connection to a directory that can say what it may do there.
type accessChecker interface {
	// CheckAccess changes nothing. Problems must be fixed before a run, and notes
	// are for a person to consider.
	CheckAccess(ctx context.Context) (notes, problems []string, err error)
}

func targetCheck(ctx context.Context, settings *config.Settings, folder string, target config.Target, stdout io.Writer) error {
	reader, err := openReader(settings, target, folder)
	if err != nil {
		return err
	}
	checker, ok := reader.(accessChecker)
	if !ok {
		_, err := fmt.Fprintf(stdout, "%s has no permissions to check.\n", reader.Name())
		return err
	}
	notes, problems, err := checker.CheckAccess(ctx)
	if err != nil {
		return fmt.Errorf("check %s: %w", reader.Name(), err)
	}
	text := reader.Name() + "\n"
	for _, note := range notes {
		text += "  " + note + "\n"
	}
	if len(problems) == 0 {
		text += "No problems found. Nothing was changed.\n"
	}
	for _, problem := range problems {
		text += "  Problem: " + problem + "\n"
	}
	if _, err := io.WriteString(stdout, text); err != nil {
		return err
	}
	if len(problems) > 0 {
		return errCheckFailed
	}
	return nil
}

func targetList(ctx context.Context, settings *config.Settings, database, folder string, stdout io.Writer) (err error) {
	view, err := store.OpenReadOnly(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	enabled, err := view.EnabledTargets(ctx)
	if err != nil {
		return err
	}
	readers, err := openReaders(settings, folder)
	if err != nil {
		return err
	}
	names := map[config.Target]string{}
	for target, reader := range readers {
		names[target] = reader.Name()
	}
	on := apply.TargetsOn(enabled, names)
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "TARGET\tCHANGES\tTURNED ON BY\tON") // Flush reports any failure
	for _, target := range settings.Targets {
		if !on[target] {
			_, _ = fmt.Fprintf(t, "%s\toff\t-\t-\n", names[target])
			continue
		}
		i := slices.IndexFunc(enabled, func(e store.EnabledTarget) bool { return e.Target == string(target) })
		_, _ = fmt.Fprintf(t, "%s\ton\t%s\t%s\n", names[target], enabled[i].Person, localTime(enabled[i].At, settings))
	}
	return t.Flush()
}

func targetSwitch(ctx context.Context, settings *config.Settings, database, folder string, target config.Target, on bool, stdout io.Writer) (err error) {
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
	event := audit.Event{Kind: kindDisableTarget, Target: string(target), Person: person, Result: audit.ResultStarted}
	save := func() error { return db.DisableTarget(ctx, string(target)) }
	done := fmt.Sprintf("Turned off %s. \"enrollwright apply\" no longer changes it.", target)
	if on {
		readers, err := openReaders(settings, folder)
		if err != nil {
			return err
		}
		name := readers[target].Name()
		event.Kind, event.Target = kindEnableTarget, name
		save = func() error {
			return db.EnableTarget(ctx, store.EnabledTarget{Target: string(target), Connector: name, Person: person, At: time.Now()})
		}
		done = fmt.Sprintf("Turned on %s. \"enrollwright apply\" can change it from now on.", name)
	}

	log, err := audit.Open(ctx, db, keys, time.Now)
	if err != nil {
		return err
	}
	if err := log.Record(ctx, event); err != nil {
		return err
	}
	event.Result = audit.ResultOK
	if err = save(); err != nil {
		event.Result = audit.ResultFailed
	}
	if logErr := log.Record(ctx, event); logErr != nil || err != nil {
		return errors.Join(err, logErr)
	}
	_, err = fmt.Fprintln(stdout, done)
	return err
}
