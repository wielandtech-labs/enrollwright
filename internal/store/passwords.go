// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SavedPassword is a first password that has not expired. Package secrets
// decrypts it.
type SavedPassword struct {
	ID            int64
	StudentNumber string
	Ciphertext    []byte
	ExpiresAt     time.Time
}

// PasswordUse says that an account was given a password.
type PasswordUse struct {
	PasswordID int64
	Connector  string // the name that the connector gives its target
	Username   string
	Email      string
}

// erasePasswords removes the passwords that have expired from the file. Another
// process that reads the database at this moment can keep the old copy alive in
// the write-ahead log or the main file. So the log is emptied on every call, and
// not only after a password was removed.
func erasePasswords(ctx context.Context, db *sql.DB, now time.Time) error {
	if _, err := db.ExecContext(ctx, "DELETE FROM one_time_secrets WHERE expires_at <= ?", formatTime(now)); err != nil {
		return fmt.Errorf("erase expired passwords: %w", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE password_resets SET ciphertext = NULL WHERE ciphertext IS NOT NULL AND expires_at <= ?", formatTime(now)); err != nil {
		return fmt.Errorf("erase expired passwords: %w", err)
	}
	var busy, pages, moved int // busy is not an error: the next call tries again
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &moved); err != nil {
		return fmt.Errorf("erase expired passwords: %w", err)
	}
	return nil
}

// PlanPassword returns the password that a student gets in a plan. It returns
// false if none was chosen yet.
func (v *View) PlanPassword(ctx context.Context, planID int64, studentNumber string, now time.Time) (SavedPassword, bool, error) {
	return v.password(ctx, `
		SELECT s.id, s.student_number, s.ciphertext, s.expires_at
		FROM one_time_secrets s JOIN plan_passwords p ON p.password_id = s.id
		WHERE p.plan_id = ? AND p.student_number = ? AND s.expires_at > ?`, planID, studentNumber, formatTime(now))
}

// NewestPassword returns a student's newest password, if it can still be used at
// the time given.
func (v *View) NewestPassword(ctx context.Context, studentNumber string, at time.Time) (SavedPassword, bool, error) {
	return v.password(ctx, `
		SELECT id, student_number, ciphertext, expires_at FROM (
			SELECT * FROM one_time_secrets WHERE student_number = ? ORDER BY id DESC LIMIT 1)
		WHERE expires_at > ?`, studentNumber, formatTime(at))
}

// RolloverPassword returns the password that an earlier plan of the same year's
// rollover chose for a student, if it can still be used at the time given.
func (v *View) RolloverPassword(ctx context.Context, year int, planID int64, studentNumber string, at time.Time) (SavedPassword, bool, error) {
	return v.password(ctx, `
		SELECT s.id, s.student_number, s.ciphertext, s.expires_at
		FROM one_time_secrets s JOIN plan_passwords p ON p.password_id = s.id JOIN plans ON plans.id = p.plan_id
		WHERE plans.rollover_year = ? AND p.plan_id <> ? AND p.student_number = ? AND s.expires_at > ?
		ORDER BY s.id DESC LIMIT 1`, year, planID, studentNumber, formatTime(at))
}

// PasswordGiven says that a student got a password in a target.
type PasswordGiven struct{ Target, StudentNumber string }

// RolloverPasswords returns who already got a password from a plan for the
// rollover of a year. It goes by the changes that were made, so it still knows
// after the passwords were erased. A reset by staff counts too if it came after the
// first started plan that has new passwords.
func (v *View) RolloverPasswords(ctx context.Context, year int) (map[PasswordGiven]bool, error) {
	list, err := queryAll(ctx, v.db, `
		SELECT c.target, c.student_number
		FROM plans p JOIN plan_changes c ON c.plan_id = p.id JOIN plan_progress m ON m.plan_id = c.plan_id AND m.position = c.position
		WHERE p.rollover_year = ?1 AND c.kind IN ('create', 'set_password')
		UNION
		SELECT a.target, r.student_number
		FROM password_resets r JOIN password_reset_accounts a ON a.reset_id = r.id
		WHERE r.at >= (SELECT min(created_at) FROM plans WHERE rollover_year = ?1 AND reset_grades <> '' AND started_at <> '')`, []any{year},
		func(scan func(...any) error) (g PasswordGiven, err error) {
			err = scan(&g.Target, &g.StudentNumber)
			return g, err
		})
	given := make(map[PasswordGiven]bool, len(list))
	for _, g := range list {
		given[g] = true
	}
	return given, wrapped("read who got a new password in the rollover", err)
}

func (v *View) password(ctx context.Context, query string, args ...any) (SavedPassword, bool, error) {
	var p SavedPassword
	var expires string
	err := v.db.QueryRowContext(ctx, query, args...).Scan(&p.ID, &p.StudentNumber, &p.Ciphertext, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedPassword{}, false, nil
	}
	if err == nil {
		p.ExpiresAt, err = ParseTime(expires)
	}
	if err != nil {
		return SavedPassword{}, false, fmt.Errorf("read a first password: %w", err)
	}
	return p, true, nil
}

// SavePassword saves a new password for a student and chooses it for a plan.
func (s *Store) SavePassword(ctx context.Context, planID int64, studentNumber string, ciphertext []byte, now, expires time.Time) (id int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT INTO one_time_secrets (student_number, ciphertext, created_at, expires_at) VALUES (?, ?, ?, ?)",
			studentNumber, ciphertext, formatTime(now), formatTime(expires))
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return choosePassword(ctx, tx, planID, studentNumber, id)
	})
	if err != nil {
		return 0, fmt.Errorf("save a first password: %w", err)
	}
	return id, nil
}

// ReusePassword chooses a password from an earlier plan for this one.
func (s *Store) ReusePassword(ctx context.Context, planID int64, studentNumber string, id int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error { return choosePassword(ctx, tx, planID, studentNumber, id) })
	if err != nil {
		return fmt.Errorf("save a first password: %w", err)
	}
	return nil
}

func choosePassword(ctx context.Context, tx *sql.Tx, planID int64, studentNumber string, id int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO plan_passwords (plan_id, student_number, password_id) VALUES (?, ?, ?)
		ON CONFLICT (plan_id, student_number) DO UPDATE SET password_id = excluded.password_id`, planID, studentNumber, id)
	return err
}

func savePasswordUse(ctx context.Context, tx *sql.Tx, u PasswordUse) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO password_uses (password_id, connector, username, email) VALUES (?, ?, ?, ?)
		ON CONFLICT (password_id, connector) DO UPDATE SET username = excluded.username, email = excluded.email`,
		u.PasswordID, u.Connector, u.Username, u.Email)
	return err
}

// maybeUsed finds changes that were sent with password s.id, but whose result was
// lost or unclear. It goes by the audit log, as MayHaveMade does.
const maybeUsed = `EXISTS (
	SELECT 1 FROM plan_passwords p JOIN audit_events e ON e.plan_id = p.plan_id AND e.student_number = p.student_number
	WHERE p.password_id = s.id AND e.kind IN ('create', 'set_password')
		AND e.result IN ('started', 'ok', 'temporary_failure', 'failed')
		AND e.id = (SELECT max(id) FROM audit_events l
			WHERE l.student_number = e.student_number AND l.plan_id = e.plan_id AND l.change_id = e.change_id)
		AND NOT EXISTS (SELECT 1 FROM plan_progress m WHERE m.plan_id = e.plan_id AND m.change_id = e.change_id))`

// PasswordUsed reports whether an account has this password for certain, or
// could have it because the result of a change is not clear.
func (v *View) PasswordUsed(ctx context.Context, id int64) (certain, unclear bool, err error) {
	err = v.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM password_uses u WHERE u.password_id = s.id), `+maybeUsed+`
		FROM one_time_secrets s WHERE s.id = ?`, id).Scan(&certain, &unclear)
	if err != nil {
		return false, false, fmt.Errorf("read a first password: %w", err)
	}
	return certain, unclear, nil
}

// HandOut is a password to give to a student.
type HandOut struct {
	SavedPassword
	Uses []PasswordUse // sorted by connector
	// Unclear means that another account may have the password too, because the
	// result of a change was lost.
	Unclear bool
}

// HandOuts returns the newest password of each student that an account has, or
// could have, in student number order. One from before a reset by staff is left
// out.
func (v *View) HandOuts(ctx context.Context, now time.Time) ([]HandOut, error) {
	fail := func(err error) ([]HandOut, error) { return nil, fmt.Errorf("read the first passwords: %w", err) }
	rows, err := v.db.QueryContext(ctx, `
		SELECT id, student_number, ciphertext, expires_at, unclear, coalesce(connector, ''), coalesce(username, ''), coalesce(email, '')
		FROM (
			SELECT s.*, `+maybeUsed+` AS unclear, row_number() OVER (PARTITION BY student_number ORDER BY id DESC) AS place
			FROM one_time_secrets s
			WHERE expires_at > ? AND NOT EXISTS (SELECT 1 FROM password_resets r
					WHERE r.student_number = s.student_number AND r.at >= s.created_at)
				AND (EXISTS (SELECT 1 FROM password_uses u WHERE u.password_id = s.id) OR `+maybeUsed+`))
		LEFT JOIN password_uses ON password_id = id
		WHERE place = 1 ORDER BY student_number, connector`, formatTime(now))
	if err != nil {
		return fail(err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var list []HandOut
	for rows.Next() {
		var h HandOut
		var u PasswordUse
		var expires string
		if err := rows.Scan(&h.ID, &h.StudentNumber, &h.Ciphertext, &expires, &h.Unclear, &u.Connector, &u.Username, &u.Email); err != nil {
			return fail(err)
		}
		if h.ExpiresAt, err = ParseTime(expires); err != nil {
			return fail(err)
		}
		if len(list) == 0 || list[len(list)-1].ID != h.ID {
			list = append(list, h)
		}
		if u.Connector != "" {
			u.PasswordID = h.ID
			last := &list[len(list)-1]
			last.Uses = append(last.Uses, u)
		}
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return list, nil
}
