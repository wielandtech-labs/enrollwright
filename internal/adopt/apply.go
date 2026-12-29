// SPDX-License-Identifier: AGPL-3.0-or-later

package adopt

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ApplyInput is what linking needs. The database's lock must be held.
type ApplyInput struct {
	Settings *config.Settings
	DB       *store.Store
	Log      *audit.Log
	// Connectors holds the targets that are turned on. See apply.TargetsOn.
	Connectors map[config.Target]core.Connector
	Person     string
	Now        func() time.Time
}

// ApplyReport is what was done with a file.
type ApplyReport struct {
	Linked    int
	Earlier   int // links that were there already
	Rejected  int
	Undecided int
	Skipped   []Skip
	Stopped   string // why it ended early, or empty
}

// Skip says why an accepted account was not linked, or a "no" could not be saved.
type Skip struct {
	Target        config.Target
	StudentNumber string
	Why           string // has no names in it
}

type linker struct {
	ApplyInput
	report   *ApplyReport
	by       audit.By
	existing map[config.Target]plan.Existing
	accounts map[config.Target]map[string]core.Account // by target ID
	matches  *preview.Matches
	problems map[rules.Pair]string // of each match; empty if it can be linked
	links    *guard.Links
}

// Apply links the accounts that a person accepted and remembers those they
// rejected. If there are both a report and an error, it was cut short. Applying the
// same file again goes on from there.
func Apply(ctx context.Context, in ApplyInput, d *Decisions) (*ApplyReport, error) {
	l := &linker{
		ApplyInput: in, report: &ApplyReport{Undecided: d.undecided},
		by:       audit.By{Run: audit.NewRunID(in.Now()), Person: in.Person},
		existing: map[config.Target]plan.Existing{}, accounts: map[config.Target]map[string]core.Account{},
	}
	if err := l.read(ctx, d); err != nil {
		return nil, fmt.Errorf("link accounts: %w", err)
	}
	if err := l.saveRejections(ctx, d); err != nil {
		return l.report, fmt.Errorf("link accounts: %w", err)
	}
	if err := l.prepare(ctx, d); err != nil {
		return l.report, fmt.Errorf("link accounts: %w", err)
	}
	if err := l.linkAll(ctx, d); err != nil {
		return l.report, fmt.Errorf("link accounts: %w", err)
	}
	return l.report, nil
}

func (l *linker) skip(row store.AdoptRow, why string) {
	l.report.Skipped = append(l.report.Skipped, Skip{config.Target(row.Target), row.StudentNumber, why})
}

// connector returns nil if the target is off, or not the one that was scanned.
func (l *linker) connector(row store.AdoptRow) core.Connector {
	if c := l.Connectors[config.Target(row.Target)]; c != nil && c.Name() == row.Connector {
		return c
	}
	return nil
}

// read lists the accounts of each target that the file decides about.
func (l *linker) read(ctx context.Context, d *Decisions) error {
	for _, item := range d.list {
		target, c := config.Target(item.Target), l.connector(item.AdoptRow)
		if _, done := l.existing[target]; done || c == nil {
			continue
		}
		var e plan.Existing
		err := apply.RetryReading(ctx, func(ctx context.Context) (err error) {
			e, err = preview.ReadTarget(ctx, c)
			return err
		})
		if err != nil {
			return err
		}
		l.existing[target], l.accounts[target] = e, map[string]core.Account{}
		for _, a := range e.Accounts {
			l.accounts[target][a.TargetID] = a
		}
	}
	return nil
}

func (l *linker) isLinked(row store.AdoptRow) bool {
	return l.accounts[config.Target(row.Target)][row.TargetID].StudentNumber == row.StudentNumber
}

func (l *linker) saveRejections(ctx context.Context, d *Decisions) error {
	saved, err := l.DB.AdoptRejections(ctx)
	if err != nil {
		return err
	}
	for _, item := range d.list {
		isIt := func(r store.AdoptRejection) bool {
			return r.Connector == item.Connector && r.TargetID == item.TargetID && r.StudentNumber == item.StudentNumber
		}
		was := slices.ContainsFunc(saved, isIt)
		switch {
		case item.yes && was:
			err = l.DB.UnrejectAdoption(ctx, item.Connector, item.TargetID, item.StudentNumber)
		case item.yes:
		case l.isLinked(item.AdoptRow):
			l.skip(item.AdoptRow, "the account is linked to the student already. Remove the student number in the directory to undo that")
		case was:
			l.report.Rejected++
		default:
			if err = l.reject(ctx, item.AdoptRow); err == nil {
				l.report.Rejected++
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (l *linker) reject(ctx context.Context, row store.AdoptRow) error {
	event := audit.Event{
		Kind: KindReject, Run: l.by.Run, Target: row.Connector, StudentNumber: row.StudentNumber, Person: l.Person,
		Reason: fmt.Sprintf("Account %s is not this student's.", row.TargetID), Result: audit.ResultStarted,
	}
	if err := l.Log.Record(ctx, event); err != nil {
		return err
	}
	err := l.DB.RejectAdoption(ctx, store.AdoptRejection{
		Connector: row.Connector, TargetID: row.TargetID, StudentNumber: row.StudentNumber, Person: l.Person, At: l.Now(),
	})
	event.Result = audit.ResultOK
	if err != nil {
		event.Result = audit.ResultFailed
	}
	return errors.Join(err, l.Log.Record(context.WithoutCancel(ctx), event))
}

// prepare looks for matches again, with the accounts and students as they are now.
func (l *linker) prepare(ctx context.Context, d *Decisions) error {
	year, err := schoolYear(ctx, &l.DB.View, l.Settings, l.Now(), 0)
	if err != nil {
		return err
	}
	names := map[config.Target]string{}
	for target := range l.existing {
		names[target] = l.Connectors[target].Name()
	}
	l.matches, err = preview.FindMatches(ctx, preview.MatchInput{
		Settings: l.Settings, Students: &l.DB.View, Existing: l.existing, Names: names, SchoolYearEnd: cmp.Or(year, d.scan.SchoolYear),
	})
	if err != nil {
		return err
	}
	l.problems = make(map[rules.Pair]string, len(l.matches.List))
	for _, m := range l.matches.List {
		l.problems[m.Pair] = m.Problem
	}
	var numbers []string
	for number := range l.matches.Students {
		numbers = append(numbers, number)
	}
	l.links, err = guard.NewLinks(guard.LinkInput{Existing: l.existing, Students: numbers, ManagedOUs: l.Settings.Placement.ManagedOUs})
	return err
}

func (l *linker) linkAll(ctx context.Context, d *Decisions) error {
	failures := 0
	for _, item := range d.list {
		row := item.AdoptRow
		if !item.yes {
			continue
		}
		if ctx.Err() != nil {
			l.report.Stopped = "it was interrupted"
			return nil
		}
		target := config.Target(row.Target)
		switch {
		case l.connector(row) == nil:
			l.skip(row, fmt.Sprintf("the target is turned off, or is not the one that was scanned. Run \"enrollwright target enable %s\"", target))
			continue
		case l.isLinked(row):
			l.report.Earlier++
			continue
		}
		if why := l.changed(row); why != "" {
			l.skip(row, why+". Scan again")
			continue
		}
		link, err := l.links.Check(guard.Link{
			ID: fmt.Sprintf("adopt-%d-%d", d.scan.ID, row.Position), Target: target, TargetID: row.TargetID, StudentNumber: row.StudentNumber,
			Reason: fmt.Sprintf("A person accepted this match from scan %d.", d.scan.ID),
		})
		if refusal, ok := errors.AsType[guard.Refusal](err); ok {
			l.skip(row, refusal.Error())
			continue
		}
		if err != nil {
			return err
		}
		if err := l.reserve(ctx, row); errors.Is(err, store.ErrUsernameTaken) {
			l.skip(row, "the account's username was saved for another student")
			continue
		} else if err != nil {
			return err
		}
		err = apply.Retry(ctx, func(ctx context.Context) error {
			_, err := l.Log.Change(ctx, l.by, l.connector(row), link.Step().Change)
			return err
		})
		switch {
		case err == nil:
			l.report.Linked++
			failures = 0
			continue
		case errors.Is(err, audit.ErrNotSent):
			return audit.ErrNotSent
		case errors.Is(err, audit.ErrResultNotSaved):
			return fmt.Errorf("%w. Check that the disk is not full, then apply the file again", audit.ErrResultNotSaved)
		case errors.Is(err, context.Canceled) && ctx.Err() != nil:
			l.report.Stopped = "it was interrupted"
			return nil
		}
		l.skip(row, apply.ReasonFor(err))
		if failures++; failures >= l.Settings.Limits.StopAfterFailures {
			l.report.Stopped = fmt.Sprintf("%d changes in a row failed", failures)
			return nil
		}
	}
	return nil
}

// changed says why a match that was accepted is no longer good, or nothing.
func (l *linker) changed(row store.AdoptRow) string {
	target := config.Target(row.Target)
	a, ok := l.accounts[target][row.TargetID]
	if !ok {
		return "the account no longer exists"
	}
	if accountHash(a) != row.Account {
		return "the account changed after the scan"
	}
	problem, ok := l.problems[rules.Pair{Target: target, TargetID: row.TargetID, StudentNumber: row.StudentNumber}]
	if !ok {
		return "the account and the student no longer fit each other"
	}
	if problem != "" {
		return "it is a conflict now: " + problem
	}
	return ""
}

// reserve saves the username before the account is linked, so that nobody else can
// get it in between.
func (l *linker) reserve(ctx context.Context, row store.AdoptRow) error {
	username := l.accounts[config.Target(row.Target)][row.TargetID].Username
	if username == "" {
		return nil
	}
	s := l.matches.Students[row.StudentNumber]
	return l.DB.ReserveUsernames(ctx, []store.Reservation{{
		Username: username, StudentNumber: s.StudentNumber, First: s.First, Last: s.Last, ReservedAt: l.Now(),
	}})
}
