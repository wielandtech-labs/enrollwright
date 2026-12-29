// SPDX-License-Identifier: AGPL-3.0-or-later

package apply

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	maxTries       = 6
	firstWait      = time.Second // doubles after each try
	longestWait    = time.Minute
	longestAsked   = 10 * time.Minute // a target that asks for more has failed
	timeForOneCall = 2 * time.Minute
	// A large Google Workspace takes thousands of requests to list.
	timeForReading = 30 * time.Minute
)

// Retry calls fn until it succeeds, fails for good or has been tried often
// enough. It returns the last error of fn, or the context's if that ended a wait.
//
// Fn is never interrupted, so that a change isn't cut off halfway. It gets a
// context that ends only when the call takes too long.
func Retry(ctx context.Context, fn func(context.Context) error) error {
	return retryWithin(ctx, timeForOneCall, fn)
}

// RetryReading is Retry for listing a whole target, which can take long.
func RetryReading(ctx context.Context, fn func(context.Context) error) error {
	return retryWithin(ctx, timeForReading, fn)
}

// retryWithin is Retry with another limit for each call.
func retryWithin(ctx context.Context, limit time.Duration, fn func(context.Context) error) error {
	for try := 1; ; try++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		err := fn(call)
		cancel()
		asked, again := temporary(err)
		if !again || try == maxTries || asked > longestAsked {
			return err
		}
		timer := time.NewTimer(waitAfter(try, asked))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// temporary reports whether a call may work later, and how long the target asked
// to wait.
func temporary(err error) (asked time.Duration, ok bool) {
	if errors.Is(err, audit.ErrNotSent) || errors.Is(err, audit.ErrResultNotSaved) {
		return 0, false // nothing may be sent if it can't be recorded
	}
	if retryable, ok := errors.AsType[*core.RetryableError](err); ok {
		return retryable.After, true
	}
	return 0, errors.Is(err, context.DeadlineExceeded)
}

// waitAfter returns how long to wait after a failed try. The random part keeps
// several clients from coming back at the same moment. It is never less than the
// target asked for.
func waitAfter(try int, asked time.Duration) time.Duration {
	wait := min(firstWait<<(try-1), longestWait)
	wait = wait/2 + rand.N(wait/2+1)
	if asked > 0 {
		return max(wait, asked+rand.N(firstWait))
	}
	return wait
}
