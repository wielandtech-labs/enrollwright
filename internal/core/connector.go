// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Capabilities says what a target supports.
type Capabilities struct {
	Changes []ChangeKind
}

// Supports reports whether the target can carry out this kind of change.
func (c Capabilities) Supports(kind ChangeKind) bool {
	return slices.Contains(c.Changes, kind)
}

// Reader reads a target directory. Preview and rehearsal code accepts a Reader,
// so it cannot write.
type Reader interface {
	Name() string
	Capabilities() Capabilities
	List(ctx context.Context) ([]Account, error)
	// Get returns ErrNotFound if there is no such account.
	Get(ctx context.Context, targetID string) (Account, error)
}

// OULister is implemented by a Reader whose target has OUs. A Reader without
// them, such as a flat file, leaves it out.
type OULister interface {
	// ListOUs returns the path of every OU, including empty ones, in the same
	// form as Account.Placement.
	ListOUs(ctx context.Context) ([]string, error)
}

// GroupLister is implemented by a Reader that can list the target's groups. A
// Reader that can't, such as a flat file, leaves it out.
type GroupLister interface {
	// ListGroups returns the name of every group, including empty ones, in the
	// same form as Account.Groups. If there are none, the list is empty, not nil.
	ListGroups(ctx context.Context) ([]string, error)
}

// StudentFinder is implemented by a Reader that can look up one student's accounts
// without listing all of them.
type StudentFinder interface {
	// FindStudent returns every account with exactly this student number, as Get
	// returns it. If there are none, the list is empty. A directory's search can lag
	// behind, so an account that was linked a short time ago can be missing.
	FindStudent(ctx context.Context, studentNumber string) ([]Account, error)
}

// Connector reads and changes a target directory.
type Connector interface {
	Reader
	// Apply must be safe to call twice with the same Change.
	Apply(ctx context.Context, c Change) (Result, error)
}

// Errors that every connector reports the same way. Connectors may wrap them,
// so check with errors.Is.
var (
	// ErrNotFound means the account does not exist.
	ErrNotFound = errors.New("account not found")
	// ErrStaleVersion means the account changed after the plan was made.
	ErrStaleVersion = errors.New("account changed after the plan was made")
	// ErrRefused means Enrollwright must not touch the account.
	ErrRefused = errors.New("refused to change this account")
	// ErrNewPlan means that the directory can't be compared with the plan any
	// more, so none of the plan's changes may be made. Return it only for a
	// change that was not made.
	ErrNewPlan = errors.New("the plan no longer fits the directory, so make a new one")
)

// RetryableError wraps a temporary failure, such as a rate limit. Check for it
// with errors.As.
type RetryableError struct {
	Err   error
	After time.Duration // how long the target asked to wait; zero if it didn't say
}

// Error returns the message of the wrapped error.
func (e *RetryableError) Error() string {
	if e.Err == nil {
		return "temporary failure"
	}
	return "temporary failure: " + e.Err.Error()
}

// Unwrap returns the wrapped error.
func (e *RetryableError) Unwrap() error { return e.Err }
