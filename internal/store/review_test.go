// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLatestReview(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if items, at, err := db.LatestReview(t.Context()); err != nil || len(items) != 0 || !at.IsZero() {
		t.Errorf("before the first run: %v, %v, %v", items, at, err)
	}
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	for i, want := range [][]ReviewItem{
		{{"0001", "name_changed", "look"}, {"", "unlinked_accounts", "3 accounts"}},
		{{"0002", "no_username", "all are taken"}},
		nil, // the last run had nothing to look at
	} {
		at := now.AddDate(0, 0, i)
		if err := db.SaveLatestReview(t.Context(), want, at); err != nil {
			t.Fatal(err)
		}
		if got, when, err := db.LatestReview(t.Context()); err != nil || !slices.Equal(got, want) || !when.Equal(at) {
			t.Errorf("got %v at %v, %v; want %v", got, when, err, want)
		}
	}
}

func TestAuditEventsNewestFirst(t *testing.T) {
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	day := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := range 6 { // two a day, for students 0 and 1
		e := AuditEvent{ID: int64(i + 1), Format: 1, At: FormatTime(day.AddDate(0, 0, i/2)), StudentNumber: string(rune('0' + i%2)),
			Kind: "x", Fields: "[]", Before: "{}", After: "{}", Person: "p", Result: "ok", KeyID: "k", MAC: []byte{1}}
		if err := db.AppendAuditEvent(t.Context(), func(*AuditEvent) (AuditEvent, error) { return e, nil }); err != nil {
			t.Fatal(err)
		}
	}
	for name, tt := range map[string]struct {
		search AuditSearch
		want   []int64
	}{
		"all":       {AuditSearch{Limit: 10}, []int64{6, 5, 4, 3, 2, 1}},
		"limit":     {AuditSearch{Limit: 2}, []int64{6, 5}},
		"next page": {AuditSearch{Limit: 2, BeforeID: 5}, []int64{4, 3}},
		"student":   {AuditSearch{Limit: 10, StudentNumber: "1"}, []int64{6, 4, 2}},
		"one day":   {AuditSearch{Limit: 10, Since: day.AddDate(0, 0, 1), Until: day.AddDate(0, 0, 2)}, []int64{4, 3}},
		"nobody":    {AuditSearch{Limit: 10, StudentNumber: "2"}, nil},
	} {
		events, err := db.AuditEvents(t.Context(), tt.search)
		var got []int64
		for _, e := range events {
			got = append(got, e.ID)
		}
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, tt.want)
		}
	}
}
