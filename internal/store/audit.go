// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// AuditEvent is one row of the audit log, exactly as saved. Package audit gives
// the columns their meaning, and MAC covers all the others.
type AuditEvent struct {
	ID            int64 // 1, 2, 3 and so on, without gaps
	Format        int64
	At            string // see FormatTime
	Run           string
	PlanID        int64 // zero if there is no plan
	ChangeID      string
	Target        string
	StudentNumber string
	Kind          string
	Fields        string // a JSON list
	Before, After string // JSON objects
	Reason        string
	Person        string
	Approver      string
	Result        string
	KeyID         string
	MAC           []byte
}

const auditColumns = `id, format, at, run, coalesce(plan_id, 0), change_id, target, student_number,
	kind, fields, before_values, after_values, reason, person, approver, result, key_id, mac`

func scanAuditEvent(scan func(...any) error) (AuditEvent, error) {
	var e AuditEvent
	err := scan(&e.ID, &e.Format, &e.At, &e.Run, &e.PlanID, &e.ChangeID, &e.Target, &e.StudentNumber,
		&e.Kind, &e.Fields, &e.Before, &e.After, &e.Reason, &e.Person, &e.Approver, &e.Result, &e.KeyID, &e.MAC)
	return e, err
}

// AppendAuditEvent adds the event that next returns. It passes next the newest
// event, or nil if the log is empty, and nothing can be added in between.
func (s *Store) AppendAuditEvent(ctx context.Context, next func(last *AuditEvent) (AuditEvent, error)) error {
	return appendAuditEvent(ctx, s.inTx, next)
}

// The transaction takes SQLite's own write lock before it reads the newest
// event. So it is safe even from SignIns, which does not hold the Store's lock.
func appendAuditEvent(ctx context.Context, inTx func(context.Context, func(*sql.Tx) error) error,
	next func(last *AuditEvent) (AuditEvent, error),
) error {
	err := inTx(ctx, func(tx *sql.Tx) error {
		last, err := lastAuditEvent(ctx, tx)
		if err != nil {
			return err
		}
		e, err := next(last)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO audit_events (id, format, at, run, plan_id, change_id, target, student_number,
				kind, fields, before_values, after_values, reason, person, approver, result, key_id, mac)
			VALUES (?, ?, ?, ?, nullif(?, 0), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.ID, e.Format, e.At, e.Run, e.PlanID, e.ChangeID, e.Target, e.StudentNumber,
			e.Kind, e.Fields, e.Before, e.After, e.Reason, e.Person, e.Approver, e.Result, e.KeyID, e.MAC)
		if err != nil {
			return err
		}
		// A trigger that someone added to the database could drop or change the
		// event without an error.
		saved, err := lastAuditEvent(ctx, tx)
		if err != nil {
			return err
		}
		if saved == nil || !reflect.DeepEqual(*saved, e) {
			return errors.New("the event was not saved as written: someone may have changed the database")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("write to the audit log: %w", err)
	}
	return nil
}

// LastAuditEvent returns the newest event, or nil if the log is empty.
func (v *View) LastAuditEvent(ctx context.Context) (*AuditEvent, error) {
	last, err := lastAuditEvent(ctx, v.db)
	if err != nil {
		return nil, fmt.Errorf("read the audit log: %w", err)
	}
	return last, nil
}

func lastAuditEvent(ctx context.Context, db interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (*AuditEvent, error) {
	e, err := scanAuditEvent(db.QueryRowContext(ctx,
		"SELECT "+auditColumns+" FROM audit_events ORDER BY id DESC LIMIT 1").Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// AuditKeyUsed reports whether any event was made with the key.
func (v *View) AuditKeyUsed(ctx context.Context, keyID string) (bool, error) {
	var used bool
	err := v.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM audit_events WHERE key_id = ?)", keyID).Scan(&used)
	if err != nil {
		return false, fmt.Errorf("read the audit log: %w", err)
	}
	return used, nil
}

// EachAuditEvent calls fn for each event, oldest first, until fn fails. An empty
// student number means every event, and a zero since means from the start.
func (v *View) EachAuditEvent(ctx context.Context, studentNumber string, since time.Time, fn func(AuditEvent) error) error {
	// Without the index, a search reads the same rows that a check does. A
	// damaged or altered index could hide some of them.
	query, args := "SELECT "+auditColumns+" FROM audit_events NOT INDEXED WHERE true", []any(nil)
	if studentNumber != "" {
		query, args = query+" AND student_number = ?", append(args, studentNumber)
	}
	if !since.IsZero() {
		query, args = query+" AND at >= ?", append(args, FormatTime(since))
	}
	rows, err := v.db.QueryContext(ctx, query+" ORDER BY id", args...)
	if err != nil {
		return fmt.Errorf("read the audit log: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	for rows.Next() {
		e, err := scanAuditEvent(rows.Scan)
		if err != nil {
			return fmt.Errorf("read the audit log: %w", err)
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the audit log: %w", err)
	}
	return nil
}

// AuditSearch says which events AuditEvents returns. Zero values leave a condition out.
type AuditSearch struct {
	StudentNumber string
	Since         time.Time
	Until         time.Time // not included
	BeforeID      int64     // for the next page: the ID of the last event so far
	Limit         int       // required
}

// AuditEvents returns the newest events first.
func (v *View) AuditEvents(ctx context.Context, search AuditSearch) ([]AuditEvent, error) {
	// NOT INDEXED is for the reason that EachAuditEvent has.
	query, args := "SELECT "+auditColumns+" FROM audit_events NOT INDEXED WHERE true", []any(nil)
	add := func(condition string, value any) { query, args = query+" AND "+condition, append(args, value) }
	if search.StudentNumber != "" {
		add("student_number = ?", search.StudentNumber)
	}
	if !search.Since.IsZero() {
		add("at >= ?", FormatTime(search.Since))
	}
	if !search.Until.IsZero() {
		add("at < ?", FormatTime(search.Until))
	}
	if search.BeforeID != 0 {
		add("id < ?", search.BeforeID)
	}
	events, err := queryAll(ctx, v.db, query+" ORDER BY id DESC LIMIT ?", append(args, search.Limit), scanAuditEvent)
	return events, wrapped("read the audit log", err)
}

// FormatTime writes a time the way the database holds it: in UTC, and so that
// text sorts by time.
func FormatTime(t time.Time) string { return formatTime(t) }

// ParseTime reads what FormatTime wrote.
func ParseTime(s string) (time.Time, error) { return time.Parse(timeFormat, s) }
