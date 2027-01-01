// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// KindPrint is the audit event for a sheet that someone opened.
const KindPrint audit.Kind = "print_passwords"

var (
	// ErrNothing means that the school has no password to print.
	ErrNothing = errors.New("the school has no first passwords to print")
	// ErrNotRecorded means that nobody got the sheet, because that could not be
	// saved in the audit log.
	ErrNotRecorded = errors.New("no password was shown, because the audit log could not be written")
)

// Opening is who opens the sheet of which school.
type Opening struct {
	Person, School string
	// Dashboard is the person's ID from the sign-in provider, if the sheet is opened
	// there.
	Dashboard string
}

// OpenedSheet is a sheet that the audit log already has an event for. Record
// Result's event once it was shown or not.
type OpenedSheet struct {
	*Sheet
	Page  []byte
	event audit.Event
}

// Result is the second event for the sheet.
func (o *OpenedSheet) Result(shown bool) audit.Event {
	e := o.event
	e.Result = audit.ResultOK
	if !shown {
		e.Result = audit.ResultFailed
	}
	return e
}

// OpenSheet makes a school's sheet for a person. It first records that the person
// gets it. With ErrNothing it still returns the sheet, which says who was left out.
func OpenSheet(ctx context.Context, db *store.Store, keys *secrets.Store, o Opening, now func() time.Time) (*OpenedSheet, error) {
	sheet, err := ReadSheet(ctx, &db.View, keys, o.School, now())
	if err != nil {
		return nil, err
	}
	sheet.InBrowser = o.Dashboard != ""
	opened := &OpenedSheet{Sheet: sheet}
	count := sheet.Count()
	if count == 0 {
		return opened, ErrNothing
	}
	page, err := sheet.HTML()
	if err != nil {
		return nil, err
	}
	opened.event = audit.Event{
		Kind: KindPrint, Person: o.Person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("First passwords of school %s, %d in all.", o.School, count),
	}
	if o.Dashboard != "" {
		opened.event.Reason += " Opened on the dashboard, " + o.Dashboard
	}
	log, err := audit.Open(ctx, db, keys, now)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotRecorded, err)
	}
	if err := log.Record(ctx, opened.event); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotRecorded, err)
	}
	opened.Page = page
	return opened, nil
}

// SchoolCount is what there is to print for one school.
type SchoolCount struct {
	School   string
	Students int       // whose password is on the sheet, if it can be decrypted
	Expires  time.Time // when the first of the passwords is erased; zero without any
	Unclear  []string  // students who are left out, as in Sheet
}

// Schools returns the schools that have something to print, sorted by code. It
// decrypts nothing.
func Schools(ctx context.Context, db *store.View, now time.Time) ([]SchoolCount, error) {
	_, handOuts, err := given(ctx, db, now)
	if err != nil {
		return nil, err
	}
	var list []SchoolCount
	for _, h := range handOuts {
		i := slices.IndexFunc(list, func(c SchoolCount) bool { return c.School == h.student.School })
		if i < 0 {
			i = len(list)
			list = append(list, SchoolCount{School: h.student.School})
		}
		c := &list[i]
		if len(h.Uses) == 0 {
			c.Unclear = append(c.Unclear, h.StudentNumber)
			continue
		}
		c.Students++
		if c.Expires.IsZero() || h.ExpiresAt.Before(c.Expires) {
			c.Expires = h.ExpiresAt
		}
	}
	slices.SortFunc(list, func(a, b SchoolCount) int { return strings.Compare(a.School, b.School) })
	return list, nil
}

// OpenedBy says that someone opened a sheet.
type OpenedBy struct {
	Person, What string
	At           time.Time
}

// OpenedSince returns who opened sheets since then, newest first. It has those of the
// command line too.
func OpenedSince(ctx context.Context, db *store.View, since time.Time) ([]OpenedBy, error) {
	var list []OpenedBy
	err := db.EachAuditEvent(ctx, "", since, func(e store.AuditEvent) error {
		// Each sheet has one such event, also if its result could not be saved.
		if e.Kind != string(KindPrint) || e.Result != string(audit.ResultStarted) {
			return nil
		}
		at, err := store.ParseTime(e.At)
		if err != nil {
			return err
		}
		list = append(list, OpenedBy{e.Person, e.Reason, at})
		return nil
	})
	slices.Reverse(list)
	return list, err
}
