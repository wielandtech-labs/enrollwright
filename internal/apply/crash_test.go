// SPDX-License-Identifier: AGPL-3.0-or-later

package apply

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

const (
	crashFolder = "ENROLLWRIGHT_TEST_CRASH_FOLDER"
	crashAt     = "ENROLLWRIGHT_TEST_CRASH_AT"
	crashCode   = 86
)

// TestCrashingRun is not a test of its own. TestResumeAfterEveryStep starts it in
// another process, where it dies at the step that it is told to.
func TestCrashingRun(t *testing.T) {
	folder := os.Getenv(crashFolder)
	if folder == "" {
		t.Skip("only for TestResumeAfterEveryStep")
	}
	last, err := strconv.Atoi(os.Getenv(crashAt))
	if err != nil {
		t.Fatal(err)
	}
	steps, counting := 0, false
	step := func() {
		if counting {
			if steps++; steps == last {
				os.Exit(crashCode) // nothing gets to clean up
			}
		}
	}
	d := openDistrict(t, folder)
	// Everything that is written to the database asks for the time just before.
	d.now = func() time.Time { step(); return time.Now() }
	d.wrap = func(_ config.Target, conn core.Connector) core.Connector {
		return connector{conn, func(ctx context.Context, c core.Change) (core.Result, error) {
			step()
			result, err := conn.Apply(ctx, c)
			step()
			return result, err
		}}
	}
	d.with(func(in Input) {
		counting = true
		if r, err := Run(t.Context(), in, 1); err != nil || !r.Done() {
			t.Fatalf("%+v, %v", r, err)
		}
		counting = false
	})
}

// However a run dies, going on with it gives what one clean run gives.
func TestResumeAfterEveryStep(t *testing.T) {
	clean := newDistrict(t)
	clean.wantDone(clean.plan(google))
	off := clean.turnedOff()

	clean.with(func(in Input) {
		p, err := in.Plans.Get(t.Context(), 1)
		clean.must(err)
		for _, kind := range []core.ChangeKind{
			core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup, core.ChangeRemoveGroup, core.ChangeEnable, core.ChangeDisable,
		} {
			if !slices.ContainsFunc(p.Steps, func(s plan.Step) bool { return s.Change.Kind == kind }) {
				t.Errorf("the plan has no %s, so the test shows nothing about it", kind)
			}
		}
	})

	// Workers share the steps, because starting a process takes a while.
	workers := runtime.GOMAXPROCS(0)
	for worker := range workers {
		t.Run(strconv.Itoa(worker), func(t *testing.T) {
			t.Parallel()
			crashed := 0
			for at := worker + 1; ; at += workers {
				d := newDistrict(t)
				id := d.plan(google)
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCrashingRun$")
				cmd.Env = append(os.Environ(), crashFolder+"="+d.folder, crashAt+"="+strconv.Itoa(at))
				out, err := cmd.CombinedOutput()
				if err == nil {
					break // the run was over before this step
				}
				if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != crashCode {
					t.Fatalf("step %d: %v\n%s", at, err, out)
				}
				crashed++
				var got []store.TurnedOff
				d.with(func(in Input) { // once, because opening everything takes most of the time
					p, err := in.Plans.Get(t.Context(), id)
					d.must(err)
					if p.State != planstore.StateApplied { // it can die after the last write
						r, err := Run(t.Context(), in, id)
						d.must(err)
						if !r.Done() || len(r.Skipped) != 0 {
							t.Errorf("step %d: not all was done: %+v", at, r)
						}
						p, err = in.Plans.Get(t.Context(), id)
						d.must(err)
					}
					if p.State != planstore.StateApplied {
						t.Errorf("step %d: the plan is %s", at, p.State)
					}
					got, err = in.DB.TurnedOff(t.Context())
					d.must(err)
				})
				if got, want := d.readPlain(google), clean.readPlain(google); got != want {
					t.Errorf("step %d: got\n%s\nwant\n%s", at, got, want)
				}
				if passwords := d.handOuts(); len(passwords) != 2 { // it also checks them
					t.Errorf("step %d: %d first passwords, want 2", at, len(passwords))
				}
				if !reflect.DeepEqual(got, off) {
					t.Errorf("step %d: turned off %+v, want %+v", at, got, off)
				}
			}
			if crashed*workers < 40 {
				t.Errorf("only %d steps were tried", crashed)
			}
		})
	}
}
