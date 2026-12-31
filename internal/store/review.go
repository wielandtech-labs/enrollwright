// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ReviewItem is something that a run could not decide. See rules.ReviewItem.
type ReviewItem struct {
	StudentNumber string // empty if it is about no student
	Kind, Detail  string
}

// SaveLatestReview replaces the review items with those of the newest run or preview.
func (s *Store) SaveLatestReview(ctx context.Context, items []ReviewItem, now time.Time) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM latest_review"); err != nil {
			return err
		}
		insert, err := tx.PrepareContext(ctx, "INSERT INTO latest_review (position, student_number, kind, detail) VALUES (?, ?, ?, ?)")
		if err != nil {
			return err
		}
		defer func() { _ = insert.Close() }() // the transaction reports any failure
		for i, item := range items {
			if _, err := insert.ExecContext(ctx, i+1, item.StudentNumber, item.Kind, item.Detail); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO latest_review_run (id, made_at) VALUES (1, ?)
			ON CONFLICT (id) DO UPDATE SET made_at = excluded.made_at`, formatTime(now))
		return err
	})
	return wrapped("save the review items", err)
}

// LatestReview returns the review items of the newest run or preview, and when that
// was. The time is zero if there was none yet.
func (v *View) LatestReview(ctx context.Context) (items []ReviewItem, at time.Time, err error) {
	var text string
	err = v.db.QueryRowContext(ctx, "SELECT made_at FROM latest_review_run").Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err == nil {
		at, err = time.Parse(timeFormat, text)
	}
	if err == nil {
		items, err = queryAll(ctx, v.db, "SELECT student_number, kind, detail FROM latest_review ORDER BY position", nil,
			func(scan func(...any) error) (item ReviewItem, err error) {
				return item, scan(&item.StudentNumber, &item.Kind, &item.Detail)
			})
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("read the review items: %w", err)
	}
	return items, at, nil
}
