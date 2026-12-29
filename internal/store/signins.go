// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SignIns writes what signing in to the dashboard needs: audit events and
// emergency links. It does not take the Store's lock, so that people can sign in
// during a long run. It can't change students, accounts or plans.
type SignIns struct {
	View
	turns turns
}

// OpenSignIns opens an existing database that is up to date.
func OpenSignIns(ctx context.Context, path string) (*SignIns, error) {
	path, err := resolve(path)
	if err != nil {
		return nil, err
	}
	options := writeOptions()
	options.Set("mode", "rw") // never create it
	view, version, err := openAs(ctx, path, options)
	if err != nil {
		return nil, err
	}
	if err := checkLatest(view, version); err != nil {
		return nil, err
	}
	return &SignIns{*view, turnsFor(path)}, nil
}

// inTx is like Store.inTx, but goes before the writes of a run.
func (s *SignIns) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	defer s.turns.ask(ctx)()
	return inTx(ctx, s.db, fn)
}

// AppendAuditEvent is like Store.AppendAuditEvent.
func (s *SignIns) AppendAuditEvent(ctx context.Context, next func(last *AuditEvent) (AuditEvent, error)) error {
	return appendAuditEvent(ctx, s.inTx, next)
}

// ErrLinkNotValid means an emergency link does not exist, was used or expired.
var ErrLinkNotValid = errors.New("this link was already used, has expired or never existed")

// SaveSignInLink saves an emergency link that holds the token. Only a hash of the
// token is kept. It also removes links that have expired.
func (s *SignIns) SaveSignInLink(ctx context.Context, token, createdBy string, now, expires time.Time) error {
	hash := sha256.Sum256([]byte(token))
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sign_in_links WHERE expires_at <= ?", formatTime(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO sign_in_links (token_hash, created_by, expires_at) VALUES (?, ?, ?)",
			hash[:], createdBy, formatTime(expires))
		return err
	})
	if err != nil {
		return fmt.Errorf("save the emergency link: %w", err)
	}
	return nil
}

// UseSignInLink marks the link as used and returns who created it. A second call
// with the same token returns ErrLinkNotValid.
func (s *SignIns) UseSignInLink(ctx context.Context, token string, now time.Time) (createdBy string, err error) {
	hash := sha256.Sum256([]byte(token))
	at := formatTime(now)
	// Anyone who can reach the dashboard can send a made-up token. Reading first
	// keeps them from holding up the writes of a run.
	var live bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sign_in_links
		WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?)`, hash[:], at).Scan(&live)
	if err != nil {
		return "", fmt.Errorf("find the emergency link: %w", err)
	}
	if !live {
		return "", ErrLinkNotValid
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `UPDATE sign_in_links SET used_at = ?
			WHERE token_hash = ? AND used_at IS NULL AND expires_at > ? RETURNING created_by`, at, hash[:], at).Scan(&createdBy)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrLinkNotValid
	}
	if err != nil {
		return "", fmt.Errorf("use the emergency link: %w", err)
	}
	return createdBy, nil
}
