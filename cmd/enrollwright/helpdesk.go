// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

const (
	// lockWait is how long a reset on the dashboard waits for a run that has the
	// database.
	lockWait = 30 * time.Second
	lockPoll = 250 * time.Millisecond
)

// deskWork does the work of the dashboard's password pages. It opens everything
// anew each time, so that changed settings and credentials apply at once.
type deskWork struct {
	files serviceFiles
	log   *log.Logger
}

var (
	_ web.HelpDesk = deskWork{}
	_ web.Sheets   = deskWork{}
)

func (d deskWork) view(ctx context.Context, use func(*store.View) error) (err error) {
	view, err := store.OpenReadOnly(ctx, d.files.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	return use(view)
}

func (d deskWork) Search(ctx context.Context, scope helpdesk.Scope, text string) (found []core.Student, more bool, err error) {
	err = d.view(ctx, func(view *store.View) error {
		found, more, err = helpdesk.Search(ctx, view, scope, text)
		return err
	})
	return found, more, err
}

func (d deskWork) Find(ctx context.Context, scope helpdesk.Scope, number string) (student core.Student, err error) {
	err = d.view(ctx, func(view *store.View) error {
		student, err = helpdesk.Find(ctx, view, scope, number)
		return err
	})
	return student, err
}

func (d deskWork) LimitsReached(ctx context.Context, since time.Time) (limits []helpdesk.Limit, err error) {
	settings, err := config.Load(d.files.settings)
	if err != nil {
		return nil, err
	}
	err = d.view(ctx, func(view *store.View) error {
		limits, err = helpdesk.LimitsReached(ctx, view, since)
		return err
	})
	for i := range limits {
		limits[i].At = limits[i].At.In(settings.District.Timezone)
	}
	return limits, err
}

// withReset opens what a reset needs, and closes it again.
func (d deskWork) withReset(ctx context.Context, person string, use func(reset.Input) error) (err error) {
	settings, err := config.Load(d.files.settings)
	if err != nil {
		return err
	}
	if settings.Dashboard == nil {
		return errNoDashboard
	}
	keys, err := secrets.Open(d.files.secrets)
	if err != nil {
		return err
	}
	db, err := openWhenFree(ctx, d.files.database)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return resetIn(ctx, db, keys, settings, d.files.secrets, person, d.log.Writer(), use)
}

func (d deskWork) Reset(ctx context.Context, who helpdesk.Person, number string) (r *reset.Result, err error) {
	err = d.withReset(ctx, who.Name, func(in reset.Input) error {
		r, err = helpdesk.Reset(ctx, in, who, in.Settings.Dashboard.ResetsPerHour, number)
		return err
	})
	if err = single(err); err == nil {
		return r, nil
	}
	// The page explains these. No directory's message is ever joined to them.
	for _, known := range []error{web.ErrBusy, helpdesk.ErrLimit, helpdesk.ErrNotFound, helpdesk.ErrOtherSchool} {
		if errors.Is(err, known) {
			return r, err
		}
	}
	if _, refused := errors.AsType[reset.Refusal](err); refused {
		return r, err
	}
	return r, errors.New(deskProblem(err))
}

// single takes an error out of joins that hold nothing else. The dashboard logs a
// refusal only if something else went wrong too.
func single(err error) error {
	for {
		joined, ok := err.(interface{ Unwrap() []error }) //nolint:errorlint // only the outermost one counts
		if !ok || len(joined.Unwrap()) != 1 {
			return err
		}
		err = joined.Unwrap()[0]
	}
}

var errNoDashboard = errors.New("the settings have no dashboard section")

// deskProblem says why a reset failed.
func deskProblem(err error) string {
	if text, known := knownProblem(err); known {
		return text
	}
	return "something went wrong with a directory or the database. To see what, run \"enrollwright passwords reset\" as the user that the dashboard runs as"
}

// knownProblem returns the text of an error that can't have a student in it. A
// directory's own message can hold a name.
func knownProblem(err error) (text string, known bool) {
	if problems, ok := errors.AsType[config.Problems](err); ok {
		return problems.Error(), true
	}
	for _, known := range []error{audit.ErrNotSent, audit.ErrResultNotSaved, errNoDashboard} {
		if errors.Is(err, known) {
			return known.Error(), true
		}
	}
	for _, known := range []error{secrets.ErrExposed, secrets.ErrNotFound, secrets.ErrUnusable, errNoConnector} {
		if errors.Is(err, known) {
			return err.Error(), true
		}
	}
	if file, ok := errors.AsType[*fs.PathError](err); ok {
		return file.Error(), true
	}
	return "", false
}

// openWhenFree waits a while for a command that is using the database.
func openWhenFree(ctx context.Context, path string) (*store.Store, error) {
	deadline := time.Now().Add(lockWait)
	for {
		db, err := store.OpenExisting(ctx, path)
		if !errors.Is(err, store.ErrAlreadyRunning) {
			return db, err
		}
		if time.Now().After(deadline) {
			return nil, web.ErrBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}
