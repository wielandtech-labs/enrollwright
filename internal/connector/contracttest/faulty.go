// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Fault is one thing that goes wrong during an Apply. The zero Fault does
// nothing.
type Fault struct {
	before func(context.Context, core.Connector, core.Change) error
	after  func() error
}

// Fail returns err without writing anything.
func Fail(err error) Fault {
	return Fault{before: func(context.Context, core.Connector, core.Change) error { return err }}
}

// RateLimit refuses the change and asks for a wait, without writing anything.
func RateLimit(wait time.Duration) Fault {
	return Fail(&core.RetryableError{Err: errors.New("rate limit reached"), After: wait})
}

// TimeoutAfterWrite makes the change but loses the response.
func TimeoutAfterWrite() Fault {
	return Fault{after: func() error {
		return &core.RetryableError{Err: context.DeadlineExceeded}
	}}
}

// ChangeFirst updates the same account just before the change, as if a
// technician had edited it after the plan was made. It can't be used with a
// create, which has no account yet.
func ChangeFirst(after map[string]string) Fault {
	return Fault{before: func(ctx context.Context, conn core.Connector, c core.Change) error {
		acct, err := conn.Get(ctx, c.TargetID)
		if err != nil {
			return fmt.Errorf("change the account first: %w", err)
		}
		_, err = conn.Apply(ctx, core.Change{
			ID:            "change-first-" + c.ID,
			Kind:          core.ChangeUpdate,
			StudentNumber: acct.StudentNumber,
			TargetID:      acct.TargetID,
			After:         after,
			BaseVersion:   acct.Version,
			Reason:        "injected fault",
		})
		if err != nil {
			return fmt.Errorf("change the account first: %w", err)
		}
		return nil
	}}
}

// faulty wraps a connector and makes it fail on purpose.
type faulty struct {
	core.Connector
	mu     sync.Mutex
	faults []Fault
}

// NewFaulty returns a connector whose first calls to Apply meet these faults,
// one each. Later calls work normally. It lists OUs or groups only if conn does,
// and never has a search by student number.
func NewFaulty(conn core.Connector, faults ...Fault) core.Connector {
	f := &faulty{Connector: conn, faults: faults}
	ous, hasOUs := conn.(core.OULister)
	groups, hasGroups := conn.(core.GroupLister)
	switch {
	case hasOUs && hasGroups:
		return struct {
			*faulty
			core.OULister
			core.GroupLister
		}{f, ous, groups}
	case hasOUs:
		return struct {
			*faulty
			core.OULister
		}{f, ous}
	case hasGroups:
		return struct {
			*faulty
			core.GroupLister
		}{f, groups}
	default:
		return f
	}
}

// Apply applies the change, with the next fault if any are left.
func (f *faulty) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	f.mu.Lock()
	var fault Fault
	if len(f.faults) > 0 {
		fault, f.faults = f.faults[0], f.faults[1:]
	}
	f.mu.Unlock()

	if fault.before != nil {
		if err := fault.before(ctx, f.Connector, c); err != nil {
			return core.Result{}, err
		}
	}
	res, err := f.Connector.Apply(ctx, c)
	if err == nil && fault.after != nil {
		return core.Result{}, fault.after()
	}
	return res, err
}
