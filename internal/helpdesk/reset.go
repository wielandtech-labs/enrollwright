// SPDX-License-Identifier: AGPL-3.0-or-later

package helpdesk

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/reset"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// The kinds of audit events that the page makes, next to those of each directory.
const (
	KindReset audit.Kind = "password_reset"
	KindLimit audit.Kind = "password_reset_limit"
)

// window is the time that the limit is for.
const window = time.Hour

// ErrLimit means that the person has reset as many passwords as they may in an
// hour. Nothing was changed.
var ErrLimit = errors.New("the limit of password resets in an hour is reached")

// Person is a member of staff who is signed in.
type Person struct {
	Name  string // for the audit log
	ID    string // from the sign-in provider; never given to anyone else
	Scope Scope
}

// Reset gives a student in the person's scope a new password, like reset.Reset.
// The person in the input is replaced. It fails with ErrNotFound, ErrOtherSchool
// or ErrLimit, and then nothing was changed.
//
// The scope is checked here once more, because the student can have changed
// schools since the person found them. The database's lock keeps that from
// happening during the reset.
func Reset(ctx context.Context, in reset.Input, who Person, limit int, number string) (*reset.Result, error) {
	in.Person = who.Name
	now := in.Now()
	used, warned := 0, false
	err := in.DB.EachAuditEvent(ctx, "", now.Add(-window), func(e store.AuditEvent) error {
		if e.Person == who.Name {
			// Every reset has one such event, also one that was refused later.
			if e.Kind == string(KindReset) && e.Result == string(audit.ResultStarted) {
				used++
			}
			warned = warned || e.Kind == string(KindLimit)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	warn := func() error {
		if warned {
			return nil
		}
		return in.Log.Record(ctx, audit.Event{Kind: KindLimit, Person: who.Name, Result: audit.ResultRefused,
			Reason: fmt.Sprintf("reached the limit of %d password resets in an hour, %s", limit, who.ID)})
	}
	if used >= limit {
		return nil, with(ErrLimit, warn())
	}

	event := audit.Event{Kind: KindReset, StudentNumber: number, Person: who.Name}
	_, err = Find(ctx, &in.DB.View, who.Scope, number)
	if errors.Is(err, ErrOtherSchool) {
		event.Result, event.Reason = audit.ResultRefused, err.Error()+", "+who.ID
		return nil, with(err, in.Log.Record(ctx, event))
	}
	if err != nil {
		return nil, err
	}
	event.Result, event.Reason = audit.ResultStarted, "asked for a new password on the dashboard, "+who.ID
	if err := in.Log.Record(ctx, event); err != nil {
		return nil, fmt.Errorf("%w: %w", audit.ErrNotSent, err)
	}
	if used+1 >= limit {
		if err := warn(); err != nil {
			return nil, fmt.Errorf("%w: %w", audit.ErrNotSent, err)
		}
	}
	r, err := reset.Reset(ctx, in, number)
	if refusal, refused := errors.AsType[reset.Refusal](err); refused {
		// It has no student's name in it.
		event.Result, event.Reason = audit.ResultRefused, string(refusal)
		err = with(err, in.Log.Record(context.WithoutCancel(ctx), event))
	}
	return r, err
}

// with adds a second problem, if there is one, so that an error alone stays as it is.
func with(err, second error) error {
	if second == nil {
		return err
	}
	return errors.Join(err, second)
}

// Limit says that someone reached the limit.
type Limit struct {
	Person string
	At     time.Time
}

// LimitsReached returns who reached the limit since then, oldest first.
func LimitsReached(ctx context.Context, view *store.View, since time.Time) ([]Limit, error) {
	var limits []Limit
	err := view.EachAuditEvent(ctx, "", since, func(e store.AuditEvent) error {
		if e.Kind != string(KindLimit) {
			return nil
		}
		at, err := store.ParseTime(e.At)
		if err != nil {
			return err
		}
		limits = append(limits, Limit{e.Person, at})
		return nil
	})
	return limits, err
}
