// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"errors"
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// Link is an account that a person has said belongs to a student.
type Link struct {
	ID            string // the same on every retry
	Target        config.Target
	TargetID      string
	StudentNumber string
	Reason        string
}

// LinkInput is what NewLinks needs, as it is now.
type LinkInput struct {
	Existing   map[config.Target]plan.Existing
	Students   []string   // the number of every student ever imported
	ManagedOUs [][]string // config.Placement.ManagedOUs
}

// CheckedLink is a change that gives an account its student number and does nothing
// else. Only Links.Check can fill one.
type CheckedLink struct{ step plan.Step }

// Step returns the change.
func (l CheckedLink) Step() plan.Step { return l.step }

// Links checks one link after another. A student gets at most one account in each
// target, so it remembers the ones that it allowed.
type Links struct{ c *checker }

// NewLinks fails only if the input itself is wrong.
func NewLinks(in LinkInput) (*Links, error) {
	c, err := newChecker(Input{Existing: in.Existing, Students: in.Students, ManagedOUs: in.ManagedOUs})
	if err != nil {
		return nil, fmt.Errorf("check the links: %w", err)
	}
	return &Links{c}, nil
}

// Check returns the change that makes a link. If Enrollwright must not make it, the
// error matches Refusal.
func (l *Links) Check(link Link) (CheckedLink, error) {
	if link.ID == "" || link.StudentNumber == "" || link.Reason == "" {
		return CheckedLink{}, errors.New("check a link: it is not complete")
	}
	id := key{link.Target, link.TargetID}
	a, ok := l.c.accounts[id]
	if !ok {
		return CheckedLink{}, Refusal{ReviewNotLinked, "the account no longer exists"}
	}
	if a.StudentNumber != "" {
		return CheckedLink{}, Refusal{ReviewNotLinked, "the account already has a student number"}
	}
	after := a
	after.StudentNumber = link.StudentNumber
	if kind, why := l.c.untouchable(link.Target, after); kind != "" {
		return CheckedLink{}, Refusal{kind, "the account " + why}
	}
	student := key{link.Target, link.StudentNumber}
	if len(l.c.linked[student]) > 0 {
		return CheckedLink{}, Refusal{plan.ReviewDuplicateAccounts, "the student already has an account there"}
	}
	l.c.accounts[id], l.c.linked[student] = after, []core.Account{after}
	return CheckedLink{plan.Step{Target: link.Target, Change: core.Change{
		ID: link.ID, Kind: core.ChangeUpdate, StudentNumber: link.StudentNumber, TargetID: a.TargetID, BaseVersion: a.Version,
		Before: map[string]string{core.KeyStudentNumber: ""}, After: map[string]string{core.KeyStudentNumber: link.StudentNumber},
		Reason: link.Reason,
	}}}, nil
}

// Refusal says why a link must not be made. It has no names in it.
type Refusal struct {
	Kind rules.ReviewKind
	Why  string
}

func (r Refusal) Error() string { return string(r.Kind) + ": " + r.Why }
