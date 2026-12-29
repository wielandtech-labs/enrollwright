// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"context"
	"errors"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Lifetime is how long a first password is kept.
const Lifetime = 14 * 24 * time.Hour

// Problem says why one student can't get a password. It has no student data in
// it. Any other error is not about the student.
type Problem string

func (p Problem) Error() string { return string(p) }

const lostKey Problem = "the student's first password can't be read, because the data key was lost or changed, " +
	"and an account may already have it. A new one is made once it has expired, 14 days after it was made"

// Keeper gives each student a first password. Every password is saved before
// anyone gets it.
type Keeper struct {
	db       *store.Store
	keys     *secrets.Store
	settings *config.Settings
	template *tmpl.Template // nil for a passphrase
	now      func() time.Time
}

// NewKeeper returns a Keeper for these settings.
func NewKeeper(db *store.Store, keys *secrets.Store, settings *config.Settings, now func() time.Time) (*Keeper, error) {
	template, err := rules.PasswordTemplate(settings)
	if err != nil {
		return nil, err
	}
	return &Keeper{db: db, keys: keys, settings: settings, template: template, now: now}, nil
}

// Request says who needs a password.
type Request struct {
	PlanID   int64
	Student  core.Student // with GradYear filled in, if it is known
	Username string
	// New asks for a password that the student didn't have before this plan.
	New bool
	// RolloverYear is that of the plan, or zero. An earlier plan for the same
	// rollover may have given the student a password in some targets. The others then
	// get the same one, also if the request says New.
	RolloverYear int
	// NoAccount says for certain that no target has an account for the student.
	NoAccount bool
}

// For returns the student's password and its ID. The same plan always gets the
// same one, and so do the plans for one rollover. Unless the request says New, a
// later plan gets it too if an account has it, so that every target ends up with
// one password even if they are written on different days.
func (k *Keeper) For(ctx context.Context, r Request) (core.Secret, int64, error) {
	number, now := r.Student.StudentNumber, k.now()
	saved, chosen, err := k.db.PlanPassword(ctx, r.PlanID, number, now)
	if err != nil {
		return core.Secret{}, 0, err
	}
	found := chosen
	if !found && r.RolloverYear != 0 {
		if saved, found, err = k.db.RolloverPassword(ctx, r.RolloverYear, r.PlanID, number, now.Add(planstore.Lifetime)); err != nil {
			return core.Secret{}, 0, err
		}
	}
	if !found && !r.New {
		// It has to last until this plan can't be applied any more. Otherwise a
		// resumed run could need another one.
		if saved, found, err = k.db.NewestPassword(ctx, number, now.Add(planstore.Lifetime)); err != nil {
			return core.Secret{}, 0, err
		}
	}
	if found {
		certain, unclear, err := k.db.PasswordUsed(ctx, saved.ID)
		if err != nil {
			return core.Secret{}, 0, err
		}
		used := certain || unclear && !r.NoAccount
		// A password that no account has may be one that a directory refused.
		if chosen || used {
			password, err := k.keys.Decrypt(saved.Ciphertext, number)
			switch {
			case err == nil && !chosen:
				err = k.db.ReusePassword(ctx, r.PlanID, number, saved.ID)
				return password, saved.ID, err
			case err == nil:
				return password, saved.ID, nil
			case !unreadable(err):
				return core.Secret{}, 0, err
			case used:
				return core.Secret{}, 0, lostKey
			}
		}
	}

	password, err := k.make(r)
	if err != nil {
		return core.Secret{}, 0, err
	}
	ciphertext, err := k.keys.Encrypt(password, number)
	if err != nil {
		return core.Secret{}, 0, err
	}
	id, err := k.db.SavePassword(ctx, r.PlanID, number, ciphertext, now, now.Add(Lifetime))
	if err != nil {
		return core.Secret{}, 0, err
	}
	return password, id, nil
}

// unreadable reports whether a saved password can never be read again.
func unreadable(err error) bool {
	return errors.Is(err, secrets.ErrDecrypt) || errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrUnusable)
}

func (k *Keeper) make(r Request) (core.Secret, error) {
	s := r.Student
	if k.template != nil {
		password, err := rules.InitialPassword(k.template, tmpl.Data{Student: s, Username: r.Username}, k.settings.Password.MinLength)
		if err != nil {
			return core.Secret{}, Problem("password.initial: " + err.Error())
		}
		return password, nil
	}
	password, ok := generate(simpleFor(s.Grade), k.settings.Password.MinLength, []string{s.First, s.Middle, s.Last, s.Preferred, r.Username})
	if !ok {
		return core.Secret{}, Problem("no passphrase could be made without a part of the student's name in it")
	}
	return password, nil
}

// simpleFor reports whether a grade is PK to 2.
func simpleFor(g core.Grade) bool {
	grade2, err := core.ParseGrade("2")
	return err == nil && g.Valid() && g.Compare(grade2) <= 0
}
