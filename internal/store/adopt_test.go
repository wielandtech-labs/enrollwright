// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestAdoptScans(t *testing.T) {
	s, _ := newStore(t)
	if _, found, err := s.LastAdoptScan(t.Context()); found || err != nil {
		t.Fatalf("a new database has a scan: %v, %v", found, err)
	}
	save := func(wantID int64, scan AdoptScan, failure error) {
		t.Helper()
		err := s.SaveAdoptScan(t.Context(), func(id int64) (AdoptScan, error) {
			if id != wantID {
				t.Errorf("the ID is %d, want %d", id, wantID)
			}
			return scan, failure
		})
		if !errors.Is(err, failure) {
			t.Fatal(err)
		}
	}
	row := func(position int64, id, number string) AdoptRow {
		return AdoptRow{Position: position, Target: "google", Connector: "google (C0a)", TargetID: id, StudentNumber: number, Result: "proposed", Cells: "c", Account: "a"}
	}
	first := AdoptScan{ID: 1, FinishedAt: testTime, Person: "tester", SchoolYear: 2027, Rows: []AdoptRow{row(1, "a", "001"), row(2, "b", "")}}
	in := first
	in.Targets = map[string]string{"google (C0a)": "google", "entra (x)": "entra"}
	save(1, in, nil)
	if got, found, err := s.LastAdoptScan(t.Context()); err != nil || !found || !reflect.DeepEqual(got, first) {
		t.Errorf("got %+v, %v, %v", got, found, err)
	}

	save(2, AdoptScan{Targets: map[string]string{"other": "google"}}, errors.New("the disk is full"))
	if got, _, _ := s.LastAdoptScan(t.Context()); got.ID != 1 {
		t.Errorf("a scan that failed counts: %+v", got)
	}

	save(2, AdoptScan{FinishedAt: testTime, Person: "tester", Targets: map[string]string{"google (C0b)": "google"}, Rows: []AdoptRow{row(1, "c", "002")}}, nil)
	got, _, err := s.LastAdoptScan(t.Context())
	if err != nil || got.ID != 2 || len(got.Rows) != 1 || count(t, s.db, "adopt_rows") != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
	// Each tenant counts for itself, and one that an earlier scan read still counts.
	scanned, err := s.ScannedConnectors(t.Context())
	if err != nil || !reflect.DeepEqual(scanned, map[string]bool{"google (C0a)": true, "google (C0b)": true, "entra (x)": true}) {
		t.Errorf("got %v, %v", scanned, err)
	}
}

func TestAdoptRejections(t *testing.T) {
	s, _ := newStore(t)
	one := AdoptRejection{Connector: "google (C0a)", TargetID: "a", StudentNumber: "001", Person: "tester", At: testTime}
	two := one
	two.StudentNumber = "002"
	again := one
	again.Person = "someone else"
	for _, r := range []AdoptRejection{two, one, again} {
		if err := s.RejectAdoption(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	want := func(want ...AdoptRejection) {
		t.Helper()
		if got, err := s.AdoptRejections(t.Context()); err != nil || !slices.Equal(got, want) {
			t.Errorf("got %+v, %v", got, err)
		}
	}
	want(one, two)
	for range 2 {
		if err := s.UnrejectAdoption(t.Context(), one.Connector, one.TargetID, one.StudentNumber); err != nil {
			t.Fatal(err)
		}
	}
	want(two)
}
