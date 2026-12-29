// SPDX-License-Identifier: AGPL-3.0-or-later

package plan

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// The reasons for a review that only a comparison with the directory can find.
const (
	// ReviewDuplicateAccounts means one target has several accounts with the
	// student's number. Nothing is changed for the student in any target.
	ReviewDuplicateAccounts rules.ReviewKind = "duplicate_accounts"
	// ReviewUnknownStudent means an account has a student number that was never
	// imported.
	ReviewUnknownStudent rules.ReviewKind = "unknown_student"
	// ReviewUnlinkedAccounts counts the accounts in a target that have no
	// student number. The item has none either.
	ReviewUnlinkedAccounts rules.ReviewKind = "unlinked_accounts"
	// ReviewProtectedAccount means an account needs changes, but has an admin
	// role or is managed by another system.
	ReviewProtectedAccount rules.ReviewKind = "protected_account"
	// ReviewAccountDisabled means the account of a student who should have one
	// is off, and Enrollwright may not turn it on.
	ReviewAccountDisabled rules.ReviewKind = "account_disabled"
	// ReviewMissingGroup means students should be added to a group that the
	// target doesn't have. The item has no student number. Don't log its Detail:
	// the group's name can contain a student's name.
	ReviewMissingGroup rules.ReviewKind = "missing_group"
)

// Existing is what a target holds now.
type Existing struct {
	Accounts     []core.Account // every account
	OUs          []string       // from core.OULister; not nil if the target can create OUs
	Groups       []string       // from core.GroupLister; nil if the target can't list groups, empty if it has none
	Capabilities core.Capabilities
	// OtherNumbers holds the student numbers that are not in the target's own place
	// for them, by target ID. Only the search for matches uses them.
	OtherNumbers map[string]string
}

// Input is what a plan is made from. The order of the lists, other than
// Targets, makes no difference.
type Input struct {
	Targets  []config.Target // in the order of the settings
	Existing map[config.Target]Existing

	// Desired comes from rules.DesiredAccounts. An account that is not in it
	// stays as it is.
	Desired []core.DesiredAccount
	// Review holds the items found while working out Desired. The plan repeats
	// them.
	Review []rules.ReviewItem

	// Students holds the number of every student ever imported.
	Students []string
	// Groups holds the names that Enrollwright may remove a student from, as
	// well as the groups in Desired. See rules.GroupNames.
	Groups []string
	// KeepGroups holds names that no student is removed from now, even if they are
	// in Groups. It doesn't apply to an account that is turned on or off.
	KeepGroups []string
	// Enable holds, for each target, the students whose account there was turned
	// off, or created turned off, by Enrollwright. Only these are turned on
	// again, or moved while they are off. The targets can differ, because staff may
	// have turned off just one.
	Enable map[config.Target][]string
	// CreateOff holds the students whose desired accounts are not enabled, but are
	// to be created all the same.
	CreateOff []string
	// SetPassword holds, for each target, the students who need a new password.
	// Only accounts that exist and should be on get one.
	SetPassword map[config.Target][]string
	// MustChange holds, for each target, the students who have to choose a new
	// password at the next sign-in once they have been given one.
	MustChange map[config.Target][]string
	// Reasons says, by student number, why an account is turned on or off. A
	// general reason is used for a student who is not in it. A reason must be
	// safe to log.
	Reasons map[string]string
}

// Step is one change in one target.
type Step struct {
	Target config.Target
	Change core.Change
}

// Plan is what a run would do. Changes for new accounts and set_password have
// no password yet.
type Plan struct {
	Steps  []Step // in the order to carry them out
	Review []rules.ReviewItem
}

// order gives the place of each kind of change in a plan. A new password comes
// before enable, so that an old one never works on an account that is on.
var order = map[core.ChangeKind]int{
	core.ChangeCreateOU:    0,
	core.ChangeCreate:      1,
	core.ChangeUpdate:      2,
	core.ChangeMove:        3,
	core.ChangeAddGroup:    4,
	core.ChangeRemoveGroup: 5,
	core.ChangeSetPassword: 6,
	core.ChangeEnable:      7,
	core.ChangeDisable:     8,
}

// place returns where a change goes in a plan. An account that is to be off is
// disabled before it is taken out of its groups and moved. If one of those fails,
// it is off already.
func (p *planner) place(s Step) int {
	n := order[s.Change.Kind]
	if p.leaving[linkKey{s.Target, s.Change.StudentNumber}] {
		switch s.Change.Kind {
		case core.ChangeRemoveGroup:
			n = len(order)
		case core.ChangeMove:
			n = len(order) + 1
		}
	}
	return n
}

// Make compares the desired accounts with the existing ones. Accounts are
// matched by student number only.
//
// The same input always gives the same plan. Make fails only if the input
// itself is wrong.
func Make(in Input) (Plan, error) {
	p, err := newPlanner(in)
	if err != nil {
		return Plan{}, fmt.Errorf("make a plan: %w", err)
	}
	p.reviewAccounts(in)

	desired := slices.Clone(in.Desired)
	slices.SortStableFunc(desired, func(x, y core.DesiredAccount) int {
		return cmp.Compare(x.StudentNumber, y.StudentNumber)
	})
	for _, want := range desired {
		if !p.duplicated[want.StudentNumber] {
			p.compare(want)
		}
	}
	p.reviewGroups()

	rank := make(map[config.Target]int, len(in.Targets))
	for i, target := range in.Targets {
		rank[target] = i
	}
	// Stable, so that OUs stay behind their parents.
	slices.SortStableFunc(p.steps, func(x, y Step) int {
		return cmp.Or(
			cmp.Compare(p.place(x), p.place(y)),
			cmp.Compare(rank[x.Target], rank[y.Target]),
			cmp.Compare(x.Change.StudentNumber, y.Change.StudentNumber),
			cmp.Compare(group(x.Change), group(y.Change)),
		)
	})
	for i := range p.steps {
		step := &p.steps[i]
		if !in.Existing[step.Target].Capabilities.Supports(step.Change.Kind) {
			return Plan{}, fmt.Errorf("make a plan: %s does not support %s", step.Target, step.Change.Kind)
		}
		step.Change.ID = changeID(*step)
	}
	SortReview(p.review)
	return Plan{Steps: p.steps, Review: p.review}, nil
}

// SortReview puts review items in the order that a plan has them in.
func SortReview(items []rules.ReviewItem) {
	slices.SortStableFunc(items, func(x, y rules.ReviewItem) int {
		return cmp.Or(
			cmp.Compare(x.StudentNumber, y.StudentNumber),
			cmp.Compare(x.Kind, y.Kind),
			cmp.Compare(x.Detail, y.Detail),
		)
	})
}

func group(c core.Change) string {
	return c.After[core.KeyGroup] + c.Before[core.KeyGroup] // only one is set
}

// changeID depends on nothing but the change, so planning the same change again
// gives the same ID.
func changeID(s Step) string {
	c := s.Change
	// Maps are written with sorted keys, and strings never fail.
	b, _ := json.Marshal([]any{s.Target, c.Kind, c.StudentNumber, c.TargetID, c.Before, c.After, c.BaseVersion})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

type linkKey struct {
	target        config.Target
	studentNumber string
}

type groupKey struct {
	target config.Target
	name   string // folded with core.FoldCase
}

type missingGroup struct {
	name     string // as the settings first gave it
	students int
}

type planner struct {
	linked     map[linkKey][]core.Account
	duplicated map[string]bool // student numbers with two accounts in one target
	managed    map[string]bool // groups, folded with core.FoldCase
	keep       map[string]bool // the same
	enable     map[linkKey]bool
	leaving    map[linkKey]bool // whose account is disabled, or was before
	createOff  map[string]bool
	password   map[linkKey]bool
	mustChange map[linkKey]bool
	reasons    map[string]string
	ous        map[config.Target]*ouTree // only targets that can create OUs
	// existing holds the spellings of each group in the directory, sorted. A
	// target that can't list groups is not in it.
	existing map[config.Target]map[string][]string // the inner key is folded
	missing  map[groupKey]*missingGroup

	steps  []Step
	review []rules.ReviewItem
}

func newPlanner(in Input) (*planner, error) {
	p := &planner{
		linked:     map[linkKey][]core.Account{},
		duplicated: map[string]bool{},
		managed:    map[string]bool{},
		keep:       map[string]bool{},
		enable:     map[linkKey]bool{},
		leaving:    map[linkKey]bool{},
		createOff:  set(in.CreateOff),
		password:   map[linkKey]bool{},
		mustChange: map[linkKey]bool{},
		reasons:    in.Reasons,
		ous:        map[config.Target]*ouTree{},
		existing:   map[config.Target]map[string][]string{},
		missing:    map[groupKey]*missingGroup{},
		review:     slices.Clone(in.Review),
	}
	if len(in.Targets) == 0 {
		return nil, errors.New("there are no targets")
	}
	for i, target := range in.Targets {
		if slices.Contains(in.Targets[:i], target) {
			return nil, fmt.Errorf("target %s appears twice", target)
		}
		existing, ok := in.Existing[target]
		if !ok {
			return nil, fmt.Errorf("the accounts in %s are missing, so students could get a second one", target)
		}
		for _, a := range existing.Accounts {
			if a.StudentNumber == "" {
				continue
			}
			key := linkKey{target, a.StudentNumber}
			p.linked[key] = append(p.linked[key], a)
			if len(p.linked[key]) > 1 {
				p.duplicated[a.StudentNumber] = true
			}
		}
		for _, number := range in.SetPassword[target] {
			p.password[linkKey{target, number}] = true
		}
		for _, number := range in.MustChange[target] {
			p.mustChange[linkKey{target, number}] = true
		}
		for _, number := range in.Enable[target] {
			p.enable[linkKey{target, number}] = true
		}
		if existing.Capabilities.Supports(core.ChangeCreateOU) {
			if existing.OUs == nil {
				return nil, fmt.Errorf("the OUs in %s are missing, so every one of them would look new", target)
			}
			p.ous[target] = newOUTree(target, existing.OUs)
		}
		if existing.Groups != nil {
			names := make(map[string][]string, len(existing.Groups))
			// Sorted, so that the order of the list makes no difference.
			for _, name := range slices.Sorted(slices.Values(existing.Groups)) {
				key := core.FoldCase(name)
				names[key] = append(names[key], name)
			}
			p.existing[target] = names
		}
	}
	for _, name := range in.Groups {
		p.managed[core.FoldCase(name)] = true
	}

	for _, name := range in.KeepGroups {
		p.keep[core.FoldCase(name)] = true
	}

	known := set(in.Students)
	seen := map[linkKey]bool{}
	for _, want := range in.Desired {
		key := linkKey{config.Target(want.Target), want.StudentNumber}
		switch {
		case !slices.Contains(in.Targets, key.target):
			return nil, fmt.Errorf("student number %q has a desired account in %q, which is not a target", want.StudentNumber, want.Target)
		case !known[want.StudentNumber]:
			return nil, fmt.Errorf("student number %q has a desired account, but is not in the list of students", want.StudentNumber)
		case seen[key]:
			return nil, fmt.Errorf("student number %q has two desired accounts in %s", want.StudentNumber, want.Target)
		}
		seen[key] = true
		// A disabled student's groups are only a copy of what the account has,
		// so they are not Enrollwright's to remove.
		if want.Enabled || p.createOff[want.StudentNumber] {
			for _, name := range want.Groups {
				p.managed[core.FoldCase(name)] = true
			}
		}
	}
	return p, nil
}

func set(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, s := range list {
		m[s] = true
	}
	return m
}

func (p *planner) flag(number string, kind rules.ReviewKind, format string, args ...any) {
	p.review = append(p.review, rules.ReviewItem{StudentNumber: number, Kind: kind, Detail: fmt.Sprintf(format, args...)})
}

// reviewAccounts reports the accounts that match no student, or that share one.
func (p *planner) reviewAccounts(in Input) {
	known := set(in.Students)
	for _, target := range in.Targets {
		unlinked := 0
		for _, a := range in.Existing[target].Accounts {
			switch {
			case a.StudentNumber == "":
				unlinked++
			case !known[a.StudentNumber]:
				p.flag(a.StudentNumber, ReviewUnknownStudent,
					"account %q in %s has student number %q, which was never imported", a.TargetID, target, a.StudentNumber)
			}
		}
		if unlinked > 0 {
			p.flag("", ReviewUnlinkedAccounts, "%d accounts in %s have no student number", unlinked, target)
		}
	}
	for key, accounts := range p.linked {
		if len(accounts) < 2 {
			continue
		}
		ids := make([]string, len(accounts))
		for i, a := range accounts {
			ids[i] = strconv.Quote(a.TargetID)
		}
		slices.Sort(ids)
		p.flag(key.studentNumber, ReviewDuplicateAccounts,
			"accounts %s in %s all have student number %q, so nothing is changed for this student in any target",
			strings.Join(ids, ", "), key.target, key.studentNumber)
	}
}

// compare plans what turns the student's account into the one they should have.
func (p *planner) compare(want core.DesiredAccount) {
	target := config.Target(want.Target)
	accounts := p.linked[linkKey{target, want.StudentNumber}]
	if len(accounts) == 0 {
		if want.Enabled || p.createOff[want.StudentNumber] {
			p.create(target, want)
		}
		return
	}

	a := accounts[0]
	protected := a.Privileged || a.ReadOnly
	e := edit{planner: p, target: target, account: a}
	switch {
	case !want.Enabled:
		if p.createOff[want.StudentNumber] {
			break
		}
		if a.Enabled {
			e.setEnabled(false)
		}
		// One that staff turned off stays as it is.
		if key := (linkKey{target, want.StudentNumber}); a.Enabled || p.enable[key] {
			p.leaving[key] = true
			e.leaveGroups()
			e.move(want)
		}
	case core.FoldCase(a.Username) != core.FoldCase(want.Username):
		p.flag(want.StudentNumber, rules.ReviewUsernamesDisagree,
			"the username of student number %q is not the one on their account in %s, and Enrollwright never renames an account",
			want.StudentNumber, target)
	case !a.Enabled && !p.enable[linkKey{target, want.StudentNumber}] && !protected:
		p.flag(want.StudentNumber, ReviewAccountDisabled,
			"the account of student number %q in %s is off, but Enrollwright did not turn it off, so it is left as it is",
			want.StudentNumber, target)
	default:
		e.update(want)
		e.move(want)
		e.groups(want)
		if p.password[linkKey{target, want.StudentNumber}] {
			var after map[string]string
			if p.mustChange[linkKey{target, want.StudentNumber}] {
				after = map[string]string{core.KeyMustChangePassword: "true"}
			}
			e.add(core.ChangeSetPassword, nil, after, "The student needs a new password.")
		}
		if !a.Enabled {
			e.setEnabled(true)
		}
	}
	if len(e.steps) == 0 {
		return
	}
	if protected {
		// AD brings its own changes to the accounts it syncs to Entra.
		synced := a.ReadOnly && !a.Privileged && target == config.TargetEntra &&
			len(p.linked[linkKey{config.TargetAD, want.StudentNumber}]) > 0
		if !synced {
			why := "has an admin role"
			if !a.Privileged {
				why = "is managed by another system"
				if target == config.TargetEntra {
					why = "is synced from Active Directory and can only be changed there, through the active_directory target"
				}
			}
			p.flag(want.StudentNumber, ReviewProtectedAccount,
				"the account of student number %q in %s needs changes, but it %s, so Enrollwright does not touch it",
				want.StudentNumber, target, why)
		}
		return
	}
	// Only now, so that an account that isn't touched creates no OUs and isn't
	// counted for a missing group.
	for i := range e.steps {
		if c := &e.steps[i].Change; c.Kind == core.ChangeMove {
			c.After[core.KeyPlacement] = p.needOU(target, c.After[core.KeyPlacement])
		}
	}
	p.steps = append(p.steps, p.checkGroups(target, e.steps)...)
}

func (p *planner) create(target config.Target, want core.DesiredAccount) {
	after := map[string]string{
		core.KeyStudentNumber: want.StudentNumber,
		core.KeyUsername:      want.Username,
		core.KeyEnabled:       strconv.FormatBool(want.Enabled),
		core.KeyPlacement:     p.needOU(target, want.Placement),
	}
	if want.Email != "" {
		after[core.KeyEmail] = want.Email
	}
	if p.mustChange[linkKey{target, want.StudentNumber}] {
		after[core.KeyMustChangePassword] = "true"
	}
	for name, value := range want.Fields {
		if value != "" {
			after[core.FieldKey(name)] = value
		}
	}
	e := edit{planner: p, target: target, account: core.Account{StudentNumber: want.StudentNumber}}
	reason := fmt.Sprintf("The student has no account in %s.", target)
	if !want.Enabled {
		reason = fmt.Sprintf("The student is pre-enrolled and has no account in %s, so one is created that is turned off.", target)
	}
	e.add(core.ChangeCreate, nil, after, reason)
	e.groups(want)
	p.steps = append(p.steps, p.checkGroups(target, e.steps)...)
}

// checkGroups leaves out each add_group for a group that doesn't exist, and
// counts it. A name that is spelled differently in the directory gets the
// spelling from there.
func (p *planner) checkGroups(target config.Target, steps []Step) []Step {
	existing, ok := p.existing[target]
	if !ok {
		return steps
	}
	return slices.DeleteFunc(steps, func(s Step) bool {
		if s.Change.Kind != core.ChangeAddGroup {
			return false
		}
		name := s.Change.After[core.KeyGroup]
		key := groupKey{target, core.FoldCase(name)}
		if spellings := existing[key.name]; len(spellings) > 0 {
			if !slices.Contains(spellings, name) {
				s.Change.After[core.KeyGroup] = spellings[0]
			}
			return false
		}
		if p.missing[key] == nil {
			p.missing[key] = &missingGroup{name: name}
		}
		p.missing[key].students++
		return true
	})
}

// reviewGroups reports each missing group once, however many students need it.
func (p *planner) reviewGroups() {
	for key, group := range p.missing {
		p.flag("", ReviewMissingGroup,
			"group %q does not exist in %s, and Enrollwright never creates groups; students waiting to be added: %d",
			group.name, key.target, group.students)
	}
}

// needOU plans the OUs that are missing for a placement. It returns the
// placement in the spelling of the OUs that exist.
func (p *planner) needOU(target config.Target, placement string) string {
	tree := p.ous[target]
	if tree == nil {
		return placement
	}
	path, missing := tree.need(placement)
	for _, ou := range missing {
		p.steps = append(p.steps, Step{target, core.Change{
			Kind:   core.ChangeCreateOU,
			After:  map[string]string{core.KeyPlacement: ou},
			Reason: "The OU does not exist, and this plan puts a student in it or in an OU below it.",
		}})
	}
	return path
}

// edit collects the changes to one account.
type edit struct {
	*planner
	target  config.Target
	account core.Account // only a student number, if it is still to be created
	steps   []Step
}

func (e *edit) add(kind core.ChangeKind, before, after map[string]string, reason string) {
	e.steps = append(e.steps, Step{e.target, core.Change{
		Kind:          kind,
		StudentNumber: e.account.StudentNumber,
		TargetID:      e.account.TargetID,
		Before:        before,
		After:         after,
		BaseVersion:   e.account.Version,
		Reason:        reason,
	}})
}

// update sets the email and the fields in want. It never looks at any other
// field.
func (e *edit) update(want core.DesiredAccount) {
	before, after := map[string]string{}, map[string]string{}
	var names []string
	// An empty email means none was worked out, not that it should be cleared.
	if want.Email != "" && want.Email != e.account.Email {
		before[core.KeyEmail], after[core.KeyEmail] = e.account.Email, want.Email
		names = append(names, core.KeyEmail)
	}
	for _, name := range slices.Sorted(maps.Keys(want.Fields)) {
		if have := e.account.Fields[name]; have != want.Fields[name] {
			key := core.FieldKey(name)
			before[key], after[key] = have, want.Fields[name]
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		e.add(core.ChangeUpdate, before, after,
			"The account does not match the student's record and the settings: "+strings.Join(names, ", ")+".")
	}
}

func (e *edit) move(want core.DesiredAccount) {
	if core.FoldCase(want.Placement) != core.FoldCase(e.account.Placement) {
		reason := "The student's record and the settings put the account in another OU."
		if !want.Enabled {
			reason = "Disabled accounts go to the holding OU."
		}
		e.add(core.ChangeMove,
			map[string]string{core.KeyPlacement: e.account.Placement},
			map[string]string{core.KeyPlacement: want.Placement}, reason)
	}
}

func (e *edit) groups(want core.DesiredAccount) {
	have, wanted := map[string]bool{}, map[string]bool{}
	for _, name := range e.account.Groups {
		have[core.FoldCase(name)] = true
	}
	for _, name := range want.Groups {
		key := core.FoldCase(name)
		if !have[key] && !wanted[key] {
			e.add(core.ChangeAddGroup, nil, map[string]string{core.KeyGroup: name},
				"The student's record and the settings put the student in this group.")
		}
		wanted[key] = true
	}
	for _, name := range e.account.Groups {
		// An account that is off has the groups from when the student left.
		if key := core.FoldCase(name); e.managed[key] && (!e.keep[key] || !e.account.Enabled) && !wanted[key] {
			e.add(core.ChangeRemoveGroup, map[string]string{core.KeyGroup: name}, nil,
				"The student's record and the settings no longer put the student in this group.")
		}
	}
}

// leaveGroups takes a disabled account out of the groups that Enrollwright manages.
func (e *edit) leaveGroups() {
	for _, name := range e.account.Groups {
		if e.managed[core.FoldCase(name)] {
			e.add(core.ChangeRemoveGroup, map[string]string{core.KeyGroup: name}, nil,
				"Disabled accounts are not in the groups from the settings.")
		}
	}
}

func (e *edit) setEnabled(on bool) {
	kind, reason := core.ChangeDisable, "The student should no longer have an active account."
	if on {
		kind, reason = core.ChangeEnable, "The student should have an active account again."
	}
	if given := e.reasons[e.account.StudentNumber]; given != "" {
		reason = given
	}
	e.add(kind,
		map[string]string{core.KeyEnabled: strconv.FormatBool(!on)},
		map[string]string{core.KeyEnabled: strconv.FormatBool(on)}, reason)
}
