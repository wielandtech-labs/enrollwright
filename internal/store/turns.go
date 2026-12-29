// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"time"

	"github.com/gofrs/flock"
)

// SQLite does not queue writers. One that finds the database busy sleeps for up
// to 100 ms and tries again, while a run writes again at once. So a sign-in could
// miss every gap between a run's writes until it gives up.
//
// To take turns, a sign-in holds a shared lock on a file beside the database
// while it waits and writes. The Store looks at that lock before each write, and
// waits until no sign-in holds it. A file is needed because the dashboard and the
// run can be two processes.
//
// This only decides who goes first. SQLite's own lock keeps the data safe, so
// every problem with the file is ignored, and the write goes on without a turn.

const (
	// maxYield is how long a write of the Store waits for sign-ins. A sign-in that
	// hangs, or a stream of them, must not stop a run.
	maxYield = time.Second
	// maxAsk is how long a sign-in tries to take the shared lock. The Store holds
	// the file only for a moment.
	maxAsk   = time.Second
	turnPoll = 5 * time.Millisecond
)

// turns is the path of the file.
type turns string

func turnsFor(databasePath string) turns { return turns(databasePath + ".turns") }

func (t turns) file() *flock.Flock {
	return flock.New(string(t), flock.SetPermissions(0o600))
}

// ask makes the Store let this sign-in go first, until done is called.
func (t turns) ask(ctx context.Context) (done func()) {
	ctx, cancel := context.WithTimeout(ctx, maxAsk)
	defer cancel()
	// Each sign-in needs its own, because a Flock counts as one holder.
	f := t.file()
	_, _ = f.TryRLockContext(ctx, turnPoll)
	return func() { _ = f.Unlock() }
}

// yield waits until no sign-in is waiting or writing, or until maxYield is over.
func (t turns) yield(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, maxYield)
	defer cancel()
	f := t.file()
	_, _ = f.TryLockContext(ctx, turnPoll)
	_ = f.Unlock()
}
