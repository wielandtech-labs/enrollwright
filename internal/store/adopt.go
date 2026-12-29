// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// AdoptScan is a finished scan for accounts that aren't linked to a student.
type AdoptScan struct {
	ID         int64
	FinishedAt time.Time
	Person     string
	SchoolYear int               // the year it ends in, or zero if it was not known
	Targets    map[string]string // each target that was read: the connector's name to its name in the settings
	Rows       []AdoptRow
}

// AdoptRow is one row of the file that a scan writes. Package adopt gives Result,
// Cells and Account their meaning.
type AdoptRow struct {
	Position      int64
	Target        string // its name in the settings
	Connector     string // the name that the connector gives its target
	TargetID      string
	StudentNumber string // empty if no student fits
	Result        string
	Cells         string
	Account       string
}

// SaveAdoptScan saves a finished scan. Its rows replace those of the last one. Fill
// gets the new scan's ID and returns the scan. If fill fails, nothing is saved.
func (s *Store) SaveAdoptScan(ctx context.Context, fill func(id int64) (AdoptScan, error)) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		// The one that AUTOINCREMENT would give.
		if err := tx.QueryRowContext(ctx,
			"SELECT coalesce((SELECT seq FROM sqlite_sequence WHERE name = 'adopt_scans'), 0) + 1").Scan(&id); err != nil {
			return err
		}
		scan, err := fill(id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO adopt_scans (id, finished_at, person, school_year) VALUES (?, ?, ?, ?)",
			id, formatTime(scan.FinishedAt), scan.Person, scan.SchoolYear); err != nil {
			return err
		}
		for connector, target := range scan.Targets {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO adopt_targets (connector, target, scan_id) VALUES (?, ?, ?)
				ON CONFLICT (connector) DO UPDATE SET target = excluded.target, scan_id = excluded.scan_id`,
				connector, target, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM adopt_rows"); err != nil {
			return err
		}
		for _, r := range scan.Rows {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO adopt_rows (scan_id, position, target, connector, target_id, student_number, result, cells, account)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, r.Position, r.Target, r.Connector, r.TargetID, r.StudentNumber, r.Result, r.Cells, r.Account); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save the scan: %w", err)
	}
	return nil
}

// LastAdoptScan returns the last finished scan with its rows, but without Targets.
// It returns false if there is none.
func (v *View) LastAdoptScan(ctx context.Context) (scan AdoptScan, found bool, err error) {
	scans, err := queryAll(ctx, v.db, "SELECT id, finished_at, person, school_year FROM adopt_scans ORDER BY id DESC LIMIT 1", nil,
		func(scan func(...any) error) (s AdoptScan, err error) {
			var at string
			if err := scan(&s.ID, &at, &s.Person, &s.SchoolYear); err != nil {
				return s, err
			}
			s.FinishedAt, err = ParseTime(at)
			return s, err
		})
	if err != nil || len(scans) == 0 {
		return AdoptScan{}, false, wrapped("read the last scan", err)
	}
	scan = scans[0]
	scan.Rows, err = queryAll(ctx, v.db, `
		SELECT position, target, connector, target_id, student_number, result, cells, account
		FROM adopt_rows WHERE scan_id = ? ORDER BY position`, []any{scan.ID},
		func(scan func(...any) error) (r AdoptRow, err error) {
			err = scan(&r.Position, &r.Target, &r.Connector, &r.TargetID, &r.StudentNumber, &r.Result, &r.Cells, &r.Account)
			return r, err
		})
	return scan, true, wrapped("read the last scan", err)
}

// ScannedConnectors returns the name that the connector gave each target that a
// finished scan has read.
func (v *View) ScannedConnectors(ctx context.Context) (map[string]bool, error) {
	names, err := queryAll(ctx, v.db, "SELECT connector FROM adopt_targets", nil,
		func(scan func(...any) error) (name string, err error) { return name, scan(&name) })
	scanned := make(map[string]bool, len(names))
	for _, name := range names {
		scanned[name] = true
	}
	return scanned, wrapped("read which targets were scanned", err)
}

// AdoptRejection says that an account doesn't belong to a student.
type AdoptRejection struct {
	Connector     string // the name that the connector gives its target
	TargetID      string
	StudentNumber string
	Person        string // who said so
	At            time.Time
}

// AdoptRejections returns every rejection, sorted.
func (v *View) AdoptRejections(ctx context.Context) ([]AdoptRejection, error) {
	list, err := queryAll(ctx, v.db, `
		SELECT connector, target_id, student_number, person, at FROM adopt_rejections
		ORDER BY connector, target_id, student_number`, nil,
		func(scan func(...any) error) (r AdoptRejection, err error) {
			var at string
			if err := scan(&r.Connector, &r.TargetID, &r.StudentNumber, &r.Person, &at); err != nil {
				return r, err
			}
			r.At, err = ParseTime(at)
			return r, err
		})
	return list, wrapped("read which matches were rejected", err)
}

// RejectAdoption saves that an account doesn't belong to a student.
func (s *Store) RejectAdoption(ctx context.Context, r AdoptRejection) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO adopt_rejections (connector, target_id, student_number, person, at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (connector, target_id, student_number) DO NOTHING`,
		r.Connector, r.TargetID, r.StudentNumber, r.Person, formatTime(r.At))
	return wrapped("reject a match", err)
}

// UnrejectAdoption forgets such a rejection. It is no error if there is none.
func (s *Store) UnrejectAdoption(ctx context.Context, connector, targetID, studentNumber string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM adopt_rejections WHERE connector = ? AND target_id = ? AND student_number = ?",
		connector, targetID, studentNumber)
	return wrapped("take back the rejection of a match", err)
}

func wrapped(what string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// queryAll reads every row of a query.
func queryAll[T any](ctx context.Context, db *sql.DB, query string, args []any, read func(scan func(...any) error) (T, error)) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var list []T
	for rows.Next() {
		item, err := read(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}
