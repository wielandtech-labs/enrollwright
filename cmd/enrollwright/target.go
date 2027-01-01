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
	"slices"
	"text/tabwriter"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const targetUsage = `Usage: enrollwright target <command> --config PATH [--db PATH] [--secrets PATH]

Commands:
  list          Show which targets may be changed
  enable NAME   Let "apply" change a target. Look at some previews first
  disable NAME  Stop "apply" from changing a target
  check NAME    Test the sign-in to a real directory and each permission it needs.
                To test the right to make changes, Google gets requests that can't
                succeed, such as a new account without a name

Every target starts turned off. A target that was a CSV file when it was turned on
must be turned on again once it is a real directory. The audit log records who
turned a target on or off.

  --config PATH   The settings file
  --db PATH       The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH  The folder with the audit key and the credentials (default
                  "` + defaultSecrets + `" in the current folder)

Exit codes: 0 done, 2 the settings or arguments were rejected, 1 any other error or
a permission that "check" found missing.
`

// The events in the audit log for turning a target on or off.
const (
	kindEnableTarget  audit.Kind = "enable_target"
	kindDisableTarget audit.Kind = "disable_target"
)

func runTarget(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return targetCommand(ctx, args, stdout, stderr)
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
			ok, err := targetCheck(ctx, settings, *folder, target, stdout)
			if err != nil {
				return failed(err)
			}
			if !ok {
				return 1
			}
			return 0
		}
		var who actor
		if who, err = commandActor(); err == nil {
			err = targetSwitch(ctx, settings, *database, *folder, target, command == "enable", "", who, stdout)
		}
	}
	if err != nil {
		return failed(err)
	}
	return 0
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

// errOtherTarget means that the settings name another directory now than the one that
// a person was shown.
var errOtherTarget = errors.New("the settings name another directory now")

// targetSwitch turns a target on or off. Seen is the name of the directory that the
// person looked at, or empty for whatever the settings have.
func targetSwitch(ctx context.Context, settings *config.Settings, database, folder string, target config.Target, on bool, seen string, who actor, stdout io.Writer) (err error) {
	keys, err := secrets.Open(folder)
	if err != nil {
		return err
	}
	db, err := who.open(ctx, database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	event := audit.Event{Kind: kindDisableTarget, Target: string(target), Person: who.person, Result: audit.ResultStarted}
	save := func() error { return db.DisableTarget(ctx, string(target)) }
	done := fmt.Sprintf("Turned off %s. \"enrollwright apply\" no longer changes it.", target)
	if on {
		readers, err := openReaders(settings, folder)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, closeReaders(readers)) }()
		name := readers[target].Name()
		if seen != "" && seen != name {
			return errOtherTarget
		}
		event.Kind, event.Target = kindEnableTarget, name
		save = func() error {
			return db.EnableTarget(ctx, store.EnabledTarget{Target: string(target), Connector: name, Person: who.person, At: time.Now()})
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

// targetCheck tests the access to a real directory. It returns false if something
// is missing.
func targetCheck(ctx context.Context, settings *config.Settings, folder string, target config.Target, stdout io.Writer) (ok bool, err error) {
	if _, isFile := settings.FileTargets[target]; isFile {
		_, err := fmt.Fprintf(stdout, "%s is a CSV file, so there are no permissions to check.\n", target)
		return true, err
	}
	name, checks, err := checksOf(ctx, settings, folder, target)
	if err != nil {
		return false, err
	}
	return printChecks(name, checks, stdout)
}

// checksOf tests the access to a real directory, and returns its name.
func checksOf(ctx context.Context, settings *config.Settings, folder string, target config.Target) (name string, checks []connector.Check, err error) {
	conn, closer, err := openConnector(settings, folder, target)
	if err != nil {
		return "", nil, err
	}
	if closer != nil {
		defer func() { err = errors.Join(err, closer.Close()) }()
	}
	checker, can := conn.(connector.Checker)
	if !can {
		return "", nil, fmt.Errorf("%s has no check", conn.Name())
	}
	checks, err = checker.Check(ctx)
	return conn.Name(), checks, err
}

func printChecks(name string, checks []connector.Check, stdout io.Writer) (ok bool, err error) {
	t := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "RESULT\tPERMISSION\tDETAIL") // Flush reports any failure
	missing, unconfirmed := 0, 0
	for _, c := range checks {
		switch c.State {
		case connector.CheckMissing:
			missing++
		case connector.CheckUnconfirmed:
			unconfirmed++
		}
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\n", c.State, c.Permission, c.Detail)
	}
	if err := t.Flush(); err != nil {
		return false, err
	}
	switch {
	case missing > 0:
		_, err = fmt.Fprintf(stdout, "\n%s: %d missing. Nothing was changed.\n", name, missing)
	case unconfirmed > 0:
		_, err = fmt.Fprintf(stdout, "\n%s: nothing is known to be missing, but %d could not be confirmed. Nothing was changed.\n", name, unconfirmed)
	default:
		_, err = fmt.Fprintf(stdout, "\n%s: nothing is missing. Nothing was changed.\n", name)
	}
	return missing == 0, err
}
