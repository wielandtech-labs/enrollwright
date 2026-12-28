// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Sign-ins are saved while a run holds the store's lock and writes events of
// its own, and the log stays in one piece.
func TestSignInsDuringARun(t *testing.T) {
	f := newFixture(t)
	run := f.open(t)
	db, err := store.OpenSignIns(t.Context(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	signIns, err := OpenSignIns(t.Context(), db, f.keys, clock)
	if err != nil {
		t.Fatal(err)
	}
	const each = 25
	done := make(chan error)
	go func() {
		var err error
		for range each {
			if err == nil {
				err = signIns.Record(t.Context(), Event{Kind: "sign_in", Person: "tech", Result: ResultOK})
			}
		}
		done <- err
	}()
	fill(t, run, each)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	report, err := Verify(t.Context(), &f.db.View, f.keys, nil)
	if err != nil || report.Events != 3*each {
		t.Errorf("Verify = %+v, %v; want %d events", report, err, 3*each)
	}
}
