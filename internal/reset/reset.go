// SPDX-License-Identifier: AGPL-3.0-or-later

package reset

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Lifetime is how long a password is kept for another try.
const Lifetime = passwords.Lifetime

const reason = "Staff reset the password."

// order is the one that targets are written in. The first is where a student's own
// password changes start, so it must never be behind Google.
var order = []config.Target{config.TargetAD, config.TargetEntra, config.TargetGoogle}

// Refusal says why a password can't be reset. Nothing was changed. It has no
// student's name in it.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Input is what a reset needs. The database's lock must be held.
type Input struct {
	Settings *config.Settings
	DB       *store.Store
	Keys     *secrets.Store
	Log      *audit.Log
	// Readers holds every target in the settings.
	Readers map[config.Target]core.Reader
	// Connectors holds the targets that are turned on. See apply.TargetsOn.
	Connectors map[config.Target]core.Connector
	Person     string // who asked for it
	Now        func() time.Time
}

// Account is what happened to one of the student's accounts.
type Account struct {
	Target   config.Target
	Name     string // the connector's name for the target
	Username string
	Done     bool // it has the new password
	// Why says why not, without a student's name in it.
	Why string
	// Detail is the connector's own error, without the password. It can contain
	// names, so it must not be logged.
	Detail string
}

// Result is what a reset did.
type Result struct {
	Student core.Student
	// Password is empty unless at least one account has it for certain. Show it
	// once, and never save or log it.
	Password core.Secret
	// Unclear means that the first account may or may not have a new password that
	// nobody knows. The student needs another reset.
	Unclear    bool
	MustChange bool      // the student has to choose another one at the next sign-in
	Accounts   []Account // in the order they were written; those after a failed first one are left out
	Missing    []string  // the names of the targets where the student has no account
}

// Done reports whether every account has the new password.
func (r *Result) Done() bool {
	return !r.Password.IsZero() && !slices.ContainsFunc(r.Accounts, func(a Account) bool { return !a.Done })
}

// Reset gives a student a new passphrase in every target. A Refusal means that
// nothing was sent.
//
// There can be both a result and an error, if something could not be saved. The
// password in the result works all the same.
func Reset(ctx context.Context, in Input, studentNumber string) (*Result, error) {
	d, err := read(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("reset the password: %w", err)
	}
	if _, err := d.student(studentNumber); err != nil {
		return nil, err
	}
	if err := d.find(ctx, studentNumber, nil); err != nil {
		return nil, fmt.Errorf("reset the password: %w", err)
	}
	steps, missing, err := d.steps(studentNumber)
	if err != nil {
		return nil, err
	}
	r := &Result{Student: d.students[studentNumber]}
	for _, target := range missing {
		r.Missing = append(r.Missing, in.Readers[target].Name())
	}
	var usernames []string
	saved := store.PasswordReset{StudentNumber: studentNumber, Person: in.Person, At: in.Now(), ExpiresAt: in.Now().Add(Lifetime)}
	for _, step := range steps {
		usernames = append(usernames, d.username(step))
		saved.Accounts = append(saved.Accounts, store.ResetAccount{
			Target: string(step.Target), Connector: in.Connectors[step.Target].Name(), TargetID: step.Change.TargetID,
		})
	}
	password, err := passwords.Passphrase(r.Student, usernames, in.Settings.Password.MinLength)
	if err != nil {
		return nil, Refusal(err.Error())
	}
	if saved.Ciphertext, err = in.Keys.Encrypt(password, studentNumber); err != nil {
		return nil, fmt.Errorf("reset the password: %w", err)
	}
	if saved.ID, err = in.DB.AddPasswordReset(ctx, saved); err != nil {
		return nil, err
	}

	s := sender{Input: in, by: audit.By{Run: audit.NewRunID(in.Now()), Person: in.Person}}
	// Ctrl+C ends the waits between tries, but what was done is always saved.
	saving := context.WithoutCancel(ctx)
	for i, step := range steps {
		account, sent, err := s.send(ctx, saved.ID, step, password)
		account.Username = usernames[i]
		r.Accounts = append(r.Accounts, account)
		switch {
		case account.Done:
			r.Password = password
			r.MustChange = r.MustChange || step.Change.After[core.KeyMustChangePassword] != ""
		case i == 0 && !sent:
			return r, errors.Join(err, in.DB.DropPasswordReset(saving, saved.ID))
		case i == 0:
			r.Unclear = true
			return r, errors.Join(err, in.DB.EraseResetPassword(saving, saved.ID))
		}
		if err != nil {
			return r, err
		}
	}
	return r, nil
}

// directory is the students, and the accounts of one of them as they are now.
type directory struct {
	Input
	students map[string]core.Student
	numbers  []string
	known    []store.KnownAccount
	existing map[config.Target]plan.Existing
	// listed holds every account of the targets that had to be listed.
	listed map[config.Target][]core.Account
}

func read(ctx context.Context, in Input) (*directory, error) {
	d := &directory{Input: in, students: map[string]core.Student{}, listed: map[config.Target][]core.Account{}}
	students, err := in.DB.Students(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range students {
		d.students[s.StudentNumber] = s.Student
		d.numbers = append(d.numbers, s.StudentNumber)
	}
	d.known, err = in.DB.KnownAccounts(ctx)
	return d, err
}

// find reads the student's accounts in every target. Saved holds those of an
// earlier reset.
func (d *directory) find(ctx context.Context, number string, saved []store.ResetAccount) error {
	d.existing = map[config.Target]plan.Existing{}
	for _, target := range d.Settings.Targets {
		// The connector remembers which server it read from, and writes there.
		reader := d.Readers[target]
		if conn := d.Connectors[target]; conn != nil {
			reader = conn
		}
		var ids []string
		for _, a := range saved {
			if a.Target == string(target) && a.Connector == reader.Name() {
				ids = append(ids, a.TargetID)
			}
		}
		for _, a := range d.known {
			if a.StudentNumber == number && a.Connector == reader.Name() {
				ids = append(ids, a.TargetID)
			}
		}
		accounts, err := d.accounts(ctx, target, reader, number, ids)
		if err != nil {
			return err
		}
		d.existing[target] = plan.Existing{Accounts: accounts, Capabilities: reader.Capabilities()}
	}
	return nil
}

// accounts returns the student's accounts in one target, or every account there if
// it had to be listed. A search can miss an account that was linked a short time
// ago. So it also reads those with these IDs, which the student had before, and
// lists the target rather than say that the student has none.
func (d *directory) accounts(ctx context.Context, target config.Target, reader core.Reader, number string, ids []string) ([]core.Account, error) {
	if all, ok := d.listed[target]; ok {
		return all, nil
	}
	if finder, ok := reader.(core.StudentFinder); ok {
		var accounts []core.Account
		err := apply.Retry(ctx, func(ctx context.Context) (err error) {
			accounts, err = finder.FindStudent(ctx, number)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("find the student's accounts in %s: %w", reader.Name(), err)
		}
		for _, id := range ids {
			if slices.ContainsFunc(accounts, func(a core.Account) bool { return a.TargetID == id }) {
				continue
			}
			var a core.Account
			err := apply.Retry(ctx, func(ctx context.Context) (err error) {
				a, err = reader.Get(ctx, id)
				return err
			})
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return nil, fmt.Errorf("read the student's account in %s: %w", reader.Name(), err)
			}
			if err == nil && a.StudentNumber == number {
				accounts = append(accounts, a)
			}
		}
		if len(accounts) > 0 {
			return accounts, nil
		}
	}
	var all []core.Account
	err := apply.RetryReading(ctx, func(ctx context.Context) (err error) {
		all, err = reader.List(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list the accounts in %s: %w", reader.Name(), err)
	}
	d.listed[target] = all
	return all, nil
}

// student returns a Refusal if the student must not get a password.
func (d *directory) student(number string) (core.Student, error) {
	student, ok := d.students[number]
	switch {
	case !ok:
		return student, Refusal("no student with this number was ever imported")
	case student.Status != core.StatusActive:
		return student, Refusal("the student is not active in the latest import")
	}
	return student, nil
}

// steps returns the change to each of the student's accounts, in order, and the
// targets without one. If any account must not be changed, it returns a Refusal,
// because the passwords would differ.
func (d *directory) steps(number string) (steps []plan.Step, missing []config.Target, err error) {
	student, err := d.student(number)
	if err != nil {
		return nil, nil, err
	}
	for _, target := range order {
		existing, ok := d.existing[target]
		if !ok {
			continue
		}
		found := false
		for _, a := range existing.Accounts {
			if a.StudentNumber != number {
				continue
			}
			found = true
			switch {
			case d.Connectors[target] == nil:
				return nil, nil, Refusal(fmt.Sprintf("the student has an account in %s, which is turned off as a target. "+
					"Its password would then be another one. To turn it on, run \"enrollwright target enable %s\"", target, target))
			case !a.Enabled:
				return nil, nil, Refusal(fmt.Sprintf("the student's account in %s is turned off", target))
			case !existing.Capabilities.Supports(core.ChangeSetPassword):
				return nil, nil, Refusal(fmt.Sprintf("%s can't set passwords", target))
			}
			change := core.Change{
				Kind: core.ChangeSetPassword, StudentNumber: number, TargetID: a.TargetID, BaseVersion: a.Version, Reason: reason,
			}
			if rules.MustChangeAfterReset(d.Settings, target, student.Grade) {
				change.After = map[string]string{core.KeyMustChangePassword: "true"}
			}
			steps = append(steps, plan.Step{Target: target, Change: change})
		}
		if !found {
			missing = append(missing, target)
		}
	}
	if len(steps) == 0 {
		return nil, nil, Refusal("no account is linked to the student")
	}
	checked, err := guard.Check(guard.Input{
		Plan: plan.Plan{Steps: steps}, Existing: d.existing, Students: d.numbers,
		ManagedOUs: d.Settings.Placement.ManagedOUs, MaxDisablePercent: d.Settings.Limits.MaxDisablePercent,
	})
	if err != nil {
		return nil, nil, err
	}
	allowed := checked.Steps()
	if len(allowed) != len(steps) || checked.NeedsApproval() {
		why := "Enrollwright must not touch one of the student's accounts"
		if review := checked.Review(); len(review) > 0 {
			why = string(review[0].Kind) + ": " + review[0].Detail
		}
		return nil, nil, Refusal(why)
	}
	return allowed, missing, nil
}

func (d *directory) account(target config.Target, id string) (core.Account, bool) {
	accounts := d.existing[target].Accounts
	i := slices.IndexFunc(accounts, func(a core.Account) bool { return a.TargetID == id })
	if i < 0 {
		return core.Account{}, false
	}
	return accounts[i], true
}

func (d *directory) username(step plan.Step) string {
	a, _ := d.account(step.Target, step.Change.TargetID)
	return a.Username
}

type sender struct {
	Input
	by audit.By
}

// send sets the password of one account and saves that it did. Sent is false only
// if it is certain that the account still has its old password. An error means that
// something could not be saved, so nothing more may be sent.
func (s sender) send(ctx context.Context, id int64, step plan.Step, password core.Secret) (account Account, sent bool, _ error) {
	target, c := s.Connectors[step.Target], step.Change
	account = Account{Target: step.Target, Name: target.Name()}
	// The same on every try, so that a connector can recognize it.
	c.ID, c.Password = fmt.Sprintf("reset-%d-%s", id, step.Target), password
	var result core.Result
	err := apply.Retry(ctx, func(ctx context.Context) (err error) {
		result, err = s.Log.Change(ctx, s.by, target, c)
		// Once one try had no clear answer, a refusal of the next doesn't settle it.
		sent = sent || !notMade(err)
		return err
	})
	if err == nil {
		account.Done = true
		return account, true, s.DB.SaveResetAccount(context.WithoutCancel(ctx), id, string(step.Target), result.Version)
	}
	switch {
	case errors.Is(err, audit.ErrNotSent):
		account.Why = "it could not be saved in the audit log"
		return account, sent, audit.ErrNotSent
	case errors.Is(err, audit.ErrResultNotSaved):
		account.Why = "its result could not be saved in the audit log"
		return account, sent, audit.ErrResultNotSaved
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		account.Why = "it was interrupted"
	case errors.Is(err, core.ErrStaleVersion):
		account.Why = "the account changed at the same moment"
	case errors.Is(err, core.ErrNewPlan):
		account.Why = "the directory is not the one that was just read"
	default:
		account.Why = apply.ReasonFor(err)
	}
	account.Detail = strings.ReplaceAll(err.Error(), password.Reveal(), "[redacted]")
	return account, sent, nil
}

// notMade reports whether an error says for certain that a change was not made.
func notMade(err error) bool {
	return errors.Is(err, audit.ErrNotSent) || errors.Is(err, core.ErrStaleVersion) || errors.Is(err, core.ErrRefused) ||
		errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrNewPlan)
}
