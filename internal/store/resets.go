// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// PasswordReset is a reset of one student's password by staff.
type PasswordReset struct {
	ID            int64 // set by AddPasswordReset
	StudentNumber string
	Person        string
	At            time.Time
	// Ciphertext is the password, until every account has it. It is empty once it
	// was erased. Package secrets decrypts it.
	Ciphertext []byte
	ExpiresAt  time.Time
	Accounts   []ResetAccount // in the order that they are written
}

// ResetAccount is an account that a reset is for.
type ResetAccount struct {
	Target    string // its name in the settings
	Connector string // the name that the connector gives its target
	TargetID  string
	Done      bool   // the account has the password
	Version   string // of the account just after that
}

// Done reports whether every account has the password.
func (r PasswordReset) Done() bool {
	for _, a := range r.Accounts {
		if !a.Done {
			return false
		}
	}
	return true
}

// AddPasswordReset saves a reset before anything is sent. The student's earlier
// reset and first password stay until SettlePasswordReset.
func (s *Store) AddPasswordReset(ctx context.Context, r PasswordReset) (id int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO password_resets (student_number, person, at, ciphertext, expires_at) VALUES (?, ?, ?, ?, ?)",
			r.StudentNumber, r.Person, formatTime(r.At), r.Ciphertext, formatTime(r.ExpiresAt))
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		for i, a := range r.Accounts {
			if _, err := tx.ExecContext(ctx, "INSERT INTO password_reset_accounts (reset_id, position, target, connector, target_id) VALUES (?, ?, ?, ?, ?)",
				id, i, a.Target, a.Connector, a.TargetID); err != nil {
				return err
			}
		}
		return nil
	})
	return id, wrapped("save a password reset", err)
}

// DropPasswordReset forgets a reset that changed nothing. The one before it
// counts again.
func (s *Store) DropPasswordReset(ctx context.Context, id int64) error {
	return wrapped("save a password reset", s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM password_resets WHERE id = ?", id)
		return err
	}))
}

// SaveResetAccount saves that an account has the new password. After the last
// one, the password is erased.
func (s *Store) SaveResetAccount(ctx context.Context, id int64, target, version string) error {
	return wrapped("save a password reset", s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE password_reset_accounts SET done = 1, version = ? WHERE reset_id = ? AND target = ?",
			version, id, target); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE password_resets SET ciphertext = NULL
			WHERE id = ? AND NOT EXISTS (SELECT 1 FROM password_reset_accounts WHERE reset_id = id AND done = 0)`, id); err != nil {
			return err
		}
		return settleReset(ctx, tx, id)
	}))
}

// EraseResetPassword gives up on the accounts that don't have the password yet.
// The student stays out of step until another reset.
func (s *Store) EraseResetPassword(ctx context.Context, id int64) error {
	return wrapped("save a password reset", s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE password_resets SET ciphertext = NULL WHERE id = ?", id); err != nil {
			return err
		}
		return settleReset(ctx, tx, id)
	}))
}

// settleReset removes what a reset replaces, now that an account has the new
// password or could have it: earlier resets, and the first password.
func settleReset(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM password_resets WHERE id < ?1 AND student_number = (SELECT student_number FROM password_resets WHERE id = ?1)`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM one_time_secrets WHERE EXISTS (SELECT 1 FROM password_resets r
			WHERE r.id = ? AND r.student_number = one_time_secrets.student_number AND r.at >= one_time_secrets.created_at)`, id)
	return err
}

// replaceReset notes that a plan gave an account a newer password than the
// student's reset did. The one from the reset must not be sent any more. The other
// accounts of the reset are out of step until the plan reaches them too, or until
// another reset.
func replaceReset(ctx context.Context, tx *sql.Tx, passwordID int64, connector, targetID string) error {
	const theirs = "(SELECT r.id FROM password_resets r JOIN one_time_secrets s ON s.student_number = r.student_number WHERE s.id = ?1)"
	if _, err := tx.ExecContext(ctx, "DELETE FROM password_reset_accounts WHERE reset_id IN "+theirs+" AND connector = ?2 AND target_id = ?3",
		passwordID, connector, targetID); err != nil {
		return err
	}
	for _, query := range []string{
		"UPDATE password_reset_accounts SET done = 0, version = '' WHERE reset_id IN " + theirs,
		"UPDATE password_resets SET ciphertext = NULL WHERE id IN " + theirs,
		"DELETE FROM password_resets WHERE id IN " + theirs + " AND id NOT IN (SELECT reset_id FROM password_reset_accounts)",
	} {
		if _, err := tx.ExecContext(ctx, query, passwordID); err != nil {
			return err
		}
	}
	return nil
}

// PasswordResets returns the newest reset of each student, in student number order.
func (v *View) PasswordResets(ctx context.Context) ([]PasswordReset, error) {
	const what = "read the password resets"
	rows, err := v.db.QueryContext(ctx, `
		SELECT r.id, r.student_number, r.person, r.at, r.ciphertext, r.expires_at,
			a.target, a.connector, a.target_id, a.done, a.version
		FROM password_resets r JOIN password_reset_accounts a ON a.reset_id = r.id
		WHERE r.id = (SELECT max(id) FROM password_resets n WHERE n.student_number = r.student_number)
		ORDER BY r.student_number, a.position`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var list []PasswordReset
	for rows.Next() {
		var r PasswordReset
		var a ResetAccount
		var at, expires string
		if err := rows.Scan(&r.ID, &r.StudentNumber, &r.Person, &at, &r.Ciphertext, &expires,
			&a.Target, &a.Connector, &a.TargetID, &a.Done, &a.Version); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if r.At, err = ParseTime(at); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if r.ExpiresAt, err = ParseTime(expires); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if len(list) == 0 || list[len(list)-1].ID != r.ID {
			list = append(list, r)
		}
		last := &list[len(list)-1]
		last.Accounts = append(last.Accounts, a)
	}
	return list, wrapped(what, rows.Err())
}
