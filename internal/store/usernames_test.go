// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func reservation(username, number string) Reservation {
	return Reservation{Username: username, StudentNumber: number, First: "Alex", Last: "Smith", ReservedAt: testTime}
}

func TestUsernameHasOneOwner(t *testing.T) {
	s, _ := newStore(t)
	reserve := func(r ...Reservation) error { return s.ReserveUsernames(t.Context(), r) }

	first, accented := reservation("30ASmith", "001001"), reservation("josé", "001003")
	if err := reserve(first, accented); err != nil {
		t.Fatal(err)
	}
	if err := reserve(reservation("30asmith", "001001")); err != nil {
		t.Errorf("reserving again for the same student: %v", err)
	}
	for _, taken := range []string{"30ASmith", "30asmith", "JOSÉ"} {
		// The free name comes first, to show that it is not kept either.
		err := reserve(reservation("free", "001002"), reservation(taken, "001002"))
		if !errors.Is(err, ErrUsernameTaken) {
			t.Errorf("reserving %q for a second student = %v, want ErrUsernameTaken", taken, err)
		} else if strings.Contains(err.Error(), taken) {
			t.Errorf("the error contains the username: %v", err)
		}
	}
	for _, r := range []Reservation{reservation("", "1"), reservation("a", ""), {Username: "a", StudentNumber: "1", ReservedAt: testTime}} {
		if err := reserve(r); err == nil {
			t.Errorf("reserving %+v succeeded", r)
		}
	}
	got, err := s.ReservedUsernames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []Reservation{first, accented}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestReservationKeepsTheFirstName(t *testing.T) {
	s, _ := newStore(t)
	first := reservation("30asmith", "1")
	again, second := first, reservation("asmith", "1")
	again.Last, second.Last = "Jones", "Jones"
	for _, r := range []Reservation{first, again, second} {
		if err := s.ReserveUsernames(t.Context(), []Reservation{r}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ReservedUsernames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second.Last = "Smith"
	if want := []Reservation{first, second}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// The database holds these rules by itself, whatever the Go code does.
func TestDatabaseProtectsRows(t *testing.T) {
	s, _ := newStore(t)
	if err := s.ReserveUsernames(t.Context(), []Reservation{reservation("asmith", "1"), reservation("é", "1")}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.db, `INSERT INTO audit_events (at, target, student_number, kind, reason, approver, result)
		VALUES ('', 'google', '1', 'disable', '', '', 'ok')`)

	const insert = "INTO reserved_usernames (username, username_key, student_number, reserved_at) VALUES "
	for _, query := range []string{
		"INSERT " + insert + "('ASMITH', 'other key', '2', '')", // the NOCASE index
		"INSERT " + insert + "('É', '" + core.FoldCase("é") + "', '2', '')",
		"INSERT OR REPLACE " + insert + "('asmith', '" + core.FoldCase("asmith") + "', '2', '')",
		"UPDATE reserved_usernames SET student_number = '2'",
		"DELETE FROM reserved_usernames",
		"UPDATE audit_events SET result = 'changed'",
		"DELETE FROM audit_events",
		"INSERT OR REPLACE INTO audit_events SELECT * FROM audit_events",
	} {
		if _, err := s.db.ExecContext(t.Context(), query); err == nil {
			t.Errorf("the database allowed: %s", query)
		}
	}
	if u, a := count(t, s.db, "reserved_usernames"), count(t, s.db, "audit_events"); u != 2 || a != 1 {
		t.Errorf("usernames = %d and events = %d, want 2 and 1", u, a)
	}
}
