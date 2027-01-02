// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// AlertSent is what was sent about one problem.
type AlertSent struct {
	Kind, Credential string
	SentAt           time.Time
	Open             bool
}

// AlertsSent returns what was sent, by channel.
func (v *View) AlertsSent(ctx context.Context) (map[string][]AlertSent, error) {
	type row struct {
		channel string
		AlertSent
	}
	rows, err := queryAll(ctx, v.db, "SELECT channel, kind, credential, sent_at, open FROM alerts_sent ORDER BY channel, kind, credential", nil,
		func(scan func(...any) error) (r row, err error) {
			var at string
			if err = scan(&r.channel, &r.Kind, &r.Credential, &at, &r.Open); err == nil {
				r.SentAt, err = time.Parse(timeFormat, at)
			}
			return r, err
		})
	sent := map[string][]AlertSent{}
	for _, r := range rows {
		sent[r.channel] = append(sent[r.channel], r.AlertSent)
	}
	return sent, wrapped("read the alerts that were sent", err)
}

// SaveAlertsSent replaces what was sent through a channel. An empty list forgets the
// channel. It is here because alerts are sent during runs too.
func (s *SignIns) SaveAlertsSent(ctx context.Context, channel string, sent []AlertSent) error {
	return wrapped("save the alerts that were sent", s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM alerts_sent WHERE channel = ?", channel); err != nil {
			return err
		}
		for _, a := range sent {
			if _, err := tx.ExecContext(ctx, "INSERT INTO alerts_sent (channel, kind, credential, sent_at, open) VALUES (?, ?, ?, ?, ?)",
				channel, a.Kind, a.Credential, formatTime(a.SentAt), a.Open); err != nil {
				return err
			}
		}
		return nil
	}))
}

// ExportSeen is the last export that arrived.
type ExportSeen struct {
	Fingerprint string
	ArrivedAt   time.Time
}

// LastExport returns the last export that arrived, or false if nobody has looked yet.
func (v *View) LastExport(ctx context.Context) (seen ExportSeen, found bool, err error) {
	var at string
	err = v.db.QueryRowContext(ctx, "SELECT fingerprint, arrived_at FROM last_export").Scan(&seen.Fingerprint, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return ExportSeen{}, false, nil
	}
	if err == nil {
		seen.ArrivedAt, err = time.Parse(timeFormat, at)
	}
	return seen, err == nil, wrapped("read when the last export arrived", err)
}

// SaveLastExport saves that an export arrived.
func (s *SignIns) SaveLastExport(ctx context.Context, seen ExportSeen) error {
	return wrapped("save when the last export arrived", s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO last_export (id, fingerprint, arrived_at) VALUES (1, ?, ?)
			ON CONFLICT (id) DO UPDATE SET fingerprint = excluded.fingerprint, arrived_at = excluded.arrived_at`,
			seen.Fingerprint, formatTime(seen.ArrivedAt))
		return err
	}))
}

// LatestEventOf returns when the newest audit event of a kind was saved, among those
// after an ID, or a zero time. Last is the newest event of any kind, to go on from.
func (v *View) LatestEventOf(ctx context.Context, kind string, after int64) (at time.Time, last int64, err error) {
	var text string
	err = v.db.QueryRowContext(ctx, `SELECT coalesce((SELECT max(id) FROM audit_events), 0),
		coalesce((SELECT at FROM audit_events NOT INDEXED WHERE id > ? AND kind = ? ORDER BY id DESC LIMIT 1), '')`, after, kind).Scan(&last, &text)
	if err == nil && text != "" {
		at, err = time.Parse(timeFormat, text)
	}
	return at, last, wrapped("read the audit log", err)
}
