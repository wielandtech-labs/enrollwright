// SPDX-License-Identifier: AGPL-3.0-or-later

package reset

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// OutOfStep is a student whose accounts may have different passwords, because a
// reset did not reach all of them.
type OutOfStep struct {
	store.PasswordReset
	// Waiting means that the password is still saved, so Retry can finish the
	// reset. Otherwise the student needs another one.
	Waiting bool
}

// Status returns the active students who are out of step, in student number order.
func Status(ctx context.Context, view *store.View) ([]OutOfStep, error) {
	resets, err := view.PasswordResets(ctx)
	if err != nil {
		return nil, err
	}
	students, err := view.Students(ctx)
	if err != nil {
		return nil, err
	}
	active := map[string]bool{}
	for _, s := range students {
		active[s.StudentNumber] = s.Status == core.StatusActive
	}
	var list []OutOfStep
	for _, r := range resets {
		if !r.Done() && active[r.StudentNumber] {
			// If the first one isn't done, the reset was cut off, and nobody was
			// shown the password.
			list = append(list, OutOfStep{r, len(r.Ciphertext) > 0 && r.Accounts[0].Done})
		}
	}
	return list, nil
}

// Retried is what Retry did for one student.
type Retried struct {
	StudentNumber string
	Accounts      []Account // those that were written, or tried
	// Why says why nothing more was tried, or is empty. It has no student's name.
	Why string
	// NewReset means that the password was given up, so the student needs another
	// reset.
	NewReset bool
}

// Done reports whether every account has the password now.
func (r Retried) Done() bool {
	return r.Why == "" && !slices.ContainsFunc(r.Accounts, func(a Account) bool { return !a.Done })
}

// Retry sends the passwords that earlier resets could not write everywhere. It
// gives up on a password if an account that has it was changed since, because that
// can be a newer password. An error means that something could not be read or saved;
// what was done until then is returned too.
func Retry(ctx context.Context, in Input) ([]Retried, error) {
	resets, err := in.DB.PasswordResets(ctx)
	if err != nil {
		return nil, err
	}
	now := in.Now()
	resets = slices.DeleteFunc(resets, func(r store.PasswordReset) bool {
		return r.Done() || len(r.Ciphertext) == 0 || !now.Before(r.ExpiresAt)
	})
	if len(resets) == 0 {
		return nil, nil
	}
	d, err := read(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("try the password resets again: %w", err)
	}
	s := sender{Input: in, by: audit.By{Run: audit.NewRunID(now), Person: in.Person}}
	var list []Retried
	for _, r := range resets {
		if ctx.Err() != nil {
			return list, ctx.Err()
		}
		if err := d.find(ctx, r.StudentNumber, r.Accounts); err != nil {
			return list, fmt.Errorf("try the password resets again: %w", err)
		}
		done, err := s.retry(ctx, d, r)
		list = append(list, done)
		if err != nil {
			return list, err
		}
	}
	return list, nil
}

func (s sender) retry(ctx context.Context, d *directory, r store.PasswordReset) (Retried, error) {
	out := Retried{StudentNumber: r.StudentNumber}
	giveUp := func(why string) (Retried, error) {
		out.Why, out.NewReset = why, true
		return out, s.DB.EraseResetPassword(context.WithoutCancel(ctx), r.ID)
	}
	if !r.Accounts[0].Done {
		return giveUp("the reset was cut off, so nobody was shown the password")
	}
	for _, saved := range r.Accounts {
		target := config.Target(saved.Target)
		reader := s.Readers[target]
		if reader == nil || reader.Name() != saved.Connector {
			out.Why = fmt.Sprintf("the settings no longer name the same directory for %s", target)
			return out, nil
		}
		if a, ok := d.account(target, saved.TargetID); saved.Done && (!ok || a.Version != saved.Version) {
			return giveUp(fmt.Sprintf("the account in %s changed since the reset, so it may have a newer password", target))
		}
	}
	steps, _, err := d.steps(r.StudentNumber)
	if refusal, ok := errors.AsType[Refusal](err); ok {
		out.Why = refusal.Error()
		return out, nil
	}
	if err != nil {
		return out, err
	}
	password, err := s.Keys.Decrypt(r.Ciphertext, r.StudentNumber)
	if passwords.Unreadable(err) {
		return giveUp("the data key was lost or changed, so the password can't be read")
	}
	if err != nil {
		return out, err
	}
	for _, saved := range r.Accounts {
		if saved.Done {
			continue
		}
		for _, step := range steps {
			if string(step.Target) != saved.Target || step.Change.TargetID != saved.TargetID {
				continue
			}
			account, _, err := s.send(ctx, r.ID, step, password)
			account.Username = d.username(step)
			out.Accounts = append(out.Accounts, account)
			if err != nil {
				return out, err
			}
			saved.Done = true // it was tried
		}
		if !saved.Done {
			return giveUp(fmt.Sprintf("the account in %s is not the student's any more", saved.Target))
		}
	}
	return out, nil
}
