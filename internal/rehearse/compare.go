// SPDX-License-Identifier: AGPL-3.0-or-later

package rehearse

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// Result says how a planned change compares with what staff did.
type Result string

// The results.
const (
	Same    Result = "same"     // the directory has what the plan would have set
	Differs Result = "differs"  // staff did something else
	Extra   Result = "extra"    // staff did something that is not in the plan
	NotDone Result = "not_done" // everything is as it was before the plan
)

// What can differ besides the kinds of change that a plan has. Everything else in a
// Difference uses those.
const (
	ChangeUsername = "username" // the account has another username
	ChangeLink     = "link"     // the account has no student number, or got one
	ChangeDelete   = "delete"   // the account is gone
)

// Value is one value of an account. A nil pointer means there is nothing to say,
// such as the planned value of a change that is not in the plan.
type Value struct {
	Key                    string // as in core.Change
	Before, Planned, Found *string
}

// Difference is a planned change that was not made as planned, or a change by staff
// that is not in the plan.
type Difference struct {
	Result        Result // never Same
	Target        config.Target
	StudentNumber string // empty if it isn't known whose account it is
	TargetID      string // empty if there is no account
	Change        string // a core.ChangeKind or one of the constants above
	Values        []Value
	Note          string // has no names in it
}

// CountKey is what the counts are for.
type CountKey struct {
	Target config.Target
	School string // empty for OUs, and for accounts of nobody known
	Change string
}

// Comparison is what Compare found.
type Comparison struct {
	Counts      map[CountKey]map[Result]int
	Differences []Difference // sorted
	// Passwords counts the new passwords in the plan. No directory shows them.
	Passwords int
	// NoExtra holds the targets where extra work can't be found, because what they
	// held was not saved with the plan.
	NoExtra []config.Target
}

// Input is what a plan is compared with.
type Input struct {
	Settings *config.Settings
	Targets  []config.Target // those of the plan
	Steps    []plan.Step
	Review   []rules.ReviewItem
	Before   map[config.Target]plan.Snapshot // when the plan was made
	Now      map[config.Target]plan.Existing
	// Matches holds the accounts that aren't linked, but may belong to a student. See
	// rules.MatchAccounts.
	Matches  []rules.Match
	Students map[string]core.Student // everyone ever imported, by student number
}

type studentKey struct {
	target config.Target
	number string
}

type accountKey struct {
	target config.Target
	id     string
}

type comparer struct {
	Input
	out Comparison

	accounts map[accountKey]core.Account // as they are now
	linked   map[studentKey][]core.Account
	matches  map[studentKey][]rules.Match
	claims   map[accountKey]int // how many students each match is for
	left     map[string]string  // why the plan left out something for a student

	// planned holds the keys that the plan has a change for, by account. A group's
	// key has its name in it.
	planned map[accountKey]map[string]bool
	// found holds the account of each student for whom the plan creates one.
	found map[studentKey]rules.Pair
}

// Compare works out what staff did like the plan, and what not.
func Compare(in Input) (*Comparison, error) {
	c := &comparer{
		Input: in, out: Comparison{Counts: map[CountKey]map[Result]int{}},
		accounts: map[accountKey]core.Account{}, linked: map[studentKey][]core.Account{},
		matches: map[studentKey][]rules.Match{}, claims: map[accountKey]int{}, left: map[string]string{},
		planned: map[accountKey]map[string]bool{}, found: map[studentKey]rules.Pair{},
	}
	for _, target := range in.Targets {
		now, ok := in.Now[target]
		if !ok {
			return nil, fmt.Errorf("compare the plan: the accounts in %s are missing", target)
		}
		for _, a := range now.Accounts {
			c.accounts[accountKey{target, a.TargetID}] = a
			if a.StudentNumber != "" {
				key := studentKey{target, a.StudentNumber}
				c.linked[key] = append(c.linked[key], a)
			}
		}
	}
	for _, m := range in.Matches {
		key := studentKey{m.Target, m.StudentNumber}
		c.matches[key] = append(c.matches[key], m)
		c.claims[accountKey{m.Target, m.TargetID}]++
	}
	for _, item := range in.Review {
		// Those of a rollover only explain a student's grade.
		if item.StudentNumber != "" && !strings.HasPrefix(string(item.Kind), "rollover_") && c.left[item.StudentNumber] == "" {
			c.left[item.StudentNumber] = string(item.Kind)
		}
	}

	// Creates first, because the groups of a new account come with its create.
	for _, step := range in.Steps {
		if step.Change.Kind == core.ChangeCreate {
			c.create(step)
		}
	}
	for _, step := range in.Steps {
		switch step.Change.Kind {
		case core.ChangeCreate:
		case core.ChangeCreateOU:
			c.createOU(step)
		case core.ChangeSetPassword:
			c.out.Passwords++
			c.plan(accountKey{step.Target, step.Change.TargetID}, "")
		default:
			c.change(step)
		}
	}
	for _, target := range in.Targets {
		if err := c.extra(target); err != nil {
			return nil, fmt.Errorf("compare the plan: %w", err)
		}
	}
	rank := map[config.Target]int{}
	for i, target := range in.Targets {
		rank[target] = i
	}
	slices.SortStableFunc(c.out.Differences, func(x, y Difference) int {
		return cmp.Or(cmp.Compare(x.Result, y.Result), cmp.Compare(rank[x.Target], rank[y.Target]),
			cmp.Compare(x.StudentNumber, y.StudentNumber), cmp.Compare(x.TargetID, y.TargetID))
	})
	return &c.out, nil
}

func (c *comparer) count(result Result, target config.Target, number, change string) {
	key := CountKey{target, c.Students[number].School, change}
	if c.out.Counts[key] == nil {
		c.out.Counts[key] = map[Result]int{}
	}
	c.out.Counts[key][result]++
}

func (c *comparer) add(d Difference) {
	c.count(d.Result, d.Target, d.StudentNumber, d.Change)
	c.out.Differences = append(c.out.Differences, d)
}

func (c *comparer) plan(account accountKey, key string) {
	if c.planned[account] == nil {
		c.planned[account] = map[string]bool{}
	}
	c.planned[account][key] = true
}

func groupKey(name string) string { return core.KeyGroup + "=" + core.FoldCase(name) }

// equal compares two values as the planner does.
func equal(key, x, y string) bool {
	switch key {
	case core.KeyUsername, core.KeyEmail, core.KeyPlacement, core.KeyGroup:
		return core.FoldCase(x) == core.FoldCase(y)
	}
	return x == y
}

func valueOf(a core.Account, key string) string {
	switch key {
	case core.KeyUsername:
		return a.Username
	case core.KeyEmail:
		return a.Email
	case core.KeyEnabled:
		return strconv.FormatBool(a.Enabled)
	case core.KeyPlacement:
		return a.Placement
	}
	return a.Fields[strings.TrimPrefix(key, core.FieldKey(""))]
}

func inGroup(a core.Account, name string) bool {
	return slices.ContainsFunc(a.Groups, func(g string) bool { return equal(core.KeyGroup, g, name) })
}

func (c *comparer) createOU(step plan.Step) {
	path := step.Change.After[core.KeyPlacement]
	kind := string(core.ChangeCreateOU)
	if slices.ContainsFunc(c.Now[step.Target].OUs, func(ou string) bool { return equal(core.KeyPlacement, ou, path) }) {
		c.count(Same, step.Target, "", kind)
		return
	}
	c.add(Difference{Result: NotDone, Target: step.Target, Change: kind, Values: []Value{{Key: core.KeyPlacement, Planned: &path}}})
}

var signText = map[rules.Sign]string{
	rules.SignNumber:   "its student number is not in the place that Enrollwright writes it to",
	rules.SignEmail:    "it has no student number and was found by its email",
	rules.SignUsername: "it has no student number and was found by its username",
	rules.SignName:     "it has no student number, and only the name fits, so a person has to check that it is the student's",
}

// owned returns the one match of a student, if it is for no other student.
func (c *comparer) owned(key studentKey) (rules.Match, bool) {
	if m := c.matches[key]; len(m) == 1 && c.claims[accountKey{key.target, m[0].TargetID}] == 1 {
		return m[0], true
	}
	return rules.Match{}, false
}

// create compares a planned account with the one that staff made. Each thing about
// it that differs is counted by itself.
func (c *comparer) create(step plan.Step) {
	after, target := step.Change.After, step.Target
	number := step.Change.StudentNumber
	key := studentKey{target, number}
	d := Difference{Target: target, StudentNumber: number, Change: string(core.ChangeCreate)}
	linked := c.linked[key]
	var a core.Account
	link := ""
	switch match, ok := c.owned(key); {
	case len(linked) == 1:
		a = linked[0]
	case len(linked) > 1:
		d.Result, d.Note = Differs, fmt.Sprintf("%d accounts have this student number", len(linked))
		c.add(d)
		for _, a := range linked {
			c.plan(accountKey{target, a.TargetID}, "")
		}
		return
	case ok:
		a, link = c.accounts[accountKey{target, match.TargetID}], signText[match.Sign]
	default:
		d.Result = NotDone
		if len(c.matches[key]) > 0 {
			d.Note = "an account may be the student's, but it is not certain which one or whose it is, so a person has to look"
		}
		username := after[core.KeyUsername]
		d.Values = []Value{{Key: core.KeyUsername, Planned: &username}}
		c.add(d)
		return
	}

	account := accountKey{target, a.TargetID}
	c.found[key] = rules.Pair{Target: target, TargetID: a.TargetID, StudentNumber: number}
	c.count(Same, target, number, string(core.ChangeCreate))
	d.Result, d.TargetID = Differs, a.TargetID
	if link != "" {
		d := d
		d.Change, d.Note = ChangeLink, link
		c.add(d)
	}
	differ := map[string][]Value{} // by the type of change
	renamed := !equal(core.KeyUsername, after[core.KeyUsername], a.Username)
	for _, key := range slices.Sorted(maps.Keys(after)) {
		c.plan(account, key)
		change := ""
		switch key {
		case core.KeyStudentNumber, core.KeyMustChangePassword:
			continue
		case core.KeyUsername:
			change = ChangeUsername
		case core.KeyPlacement:
			change = string(core.ChangeMove)
		case core.KeyEnabled:
			change = string(core.ChangeEnable)
			if after[key] == "false" {
				change = string(core.ChangeDisable)
			}
		case core.KeyEmail:
			change = string(core.ChangeUpdate)
			if renamed { // the email usually follows from the username
				change = ChangeUsername
			}
		default:
			change = string(core.ChangeUpdate)
		}
		planned, now := after[key], valueOf(a, key)
		if !equal(key, planned, now) {
			differ[change] = append(differ[change], Value{Key: key, Planned: &planned, Found: &now})
		}
	}
	for _, change := range slices.Sorted(maps.Keys(differ)) {
		d.Change, d.Values = change, differ[change]
		c.add(d)
	}
	// Staff can have added more groups than the plan has.
	wanted := map[string]bool{}
	for _, s := range c.Steps {
		if s.Target == target && s.Change.StudentNumber == number && s.Change.Kind == core.ChangeAddGroup {
			wanted[groupKey(s.Change.After[core.KeyGroup])] = true
		}
	}
	for _, name := range slices.Sorted(slices.Values(a.Groups)) {
		if !wanted[groupKey(name)] {
			c.extraGroup(d, core.ChangeAddGroup, name, c.why(number))
		}
	}
}

func (c *comparer) extraGroup(d Difference, kind core.ChangeKind, name, note string) {
	d.Result, d.Change, d.Values, d.Note = Extra, string(kind), []Value{{Key: core.KeyGroup, Found: &name}}, note
	if kind == core.ChangeRemoveGroup {
		d.Values = []Value{{Key: core.KeyGroup, Before: &name}}
	}
	c.add(d)
}

// change compares a planned change to an account that existed, or a group of a new
// one.
func (c *comparer) change(step plan.Step) {
	ch := step.Change
	d := Difference{Target: step.Target, StudentNumber: ch.StudentNumber, TargetID: ch.TargetID, Change: string(ch.Kind)}
	if ch.TargetID == "" {
		d.TargetID = c.found[studentKey{step.Target, ch.StudentNumber}].TargetID
	}
	account := accountKey{step.Target, d.TargetID}
	a, exists := c.accounts[account]

	var changed []Value // what is not as planned
	asBefore := true    // all of it is as it was
	keys := maps.Clone(ch.Before)
	if keys == nil {
		keys = map[string]string{}
	}
	maps.Copy(keys, ch.After)
	made := false
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		before, hadBefore := ch.Before[key]
		after, hasAfter := ch.After[key]
		v := Value{Key: key}
		if hadBefore {
			v.Before = &before
		}
		if hasAfter {
			v.Planned = &after
		}
		if key == core.KeyGroup {
			c.plan(account, groupKey(before+after)) // only one is set
			if exists && inGroup(a, before+after) == hasAfter {
				made = true
				continue
			}
			if exists && hadBefore {
				v.Found = &before
			}
			changed = append(changed, v)
			continue
		}
		c.plan(account, key)
		now := valueOf(a, key)
		if exists && equal(key, now, after) {
			made = true
			continue
		}
		if exists {
			v.Found = &now
		}
		asBefore = asBefore && equal(key, now, before)
		changed = append(changed, v)
	}

	switch {
	case !exists && ch.TargetID == "":
		d.Result, d.Note = NotDone, "the student has no account"
		if len(c.linked[studentKey{step.Target, ch.StudentNumber}]) > 1 {
			d.Note = "the student has several accounts"
		}
	case !exists:
		d.Result, d.Note = Differs, "the account is gone"
		if len(c.linked[studentKey{step.Target, ch.StudentNumber}]) > 0 {
			d.Note = "the account is gone, and another one has the student number"
		}
	case len(changed) == 0:
		c.count(Same, step.Target, ch.StudentNumber, d.Change)
		return
	case !asBefore:
		d.Result = Differs
	default:
		d.Result = NotDone
		if made {
			d.Note = "only a part of this change was made"
		}
	}
	d.Values = changed
	c.add(d)
}

// why says that the plan left something out for a student, if it did.
func (c *comparer) why(number string) string {
	if kind := c.left[number]; kind != "" {
		return "the plan has the review item " + kind + " for this student"
	}
	return ""
}

// extra looks for changes that are not in the plan.
func (c *comparer) extra(target config.Target) error {
	before, saved := c.Before[target]
	if !saved {
		c.out.NoExtra = append(c.out.NoExtra, target)
		return nil
	}
	watched, err := plan.Watched(c.Settings, target, slices.Collect(maps.Keys(c.Students)))
	if err != nil {
		return err
	}
	others := make(map[string]bool, len(before.Others))
	for _, id := range before.Others {
		others[id] = true
	}
	earlier := make(map[string]bool, len(before.Accounts))
	for _, old := range before.Accounts {
		earlier[old.TargetID] = true
		c.compareOld(target, old)
	}
	claimed := map[string]bool{}
	for key, pair := range c.found {
		if key.target == target {
			claimed[pair.TargetID] = true
		}
	}
	for _, a := range c.Now[target].Accounts {
		if earlier[a.TargetID] || claimed[a.TargetID] || !watched(a) || c.planned[accountKey{target, a.TargetID}] != nil {
			continue
		}
		d := c.unplanned(target, a.TargetID, a.StudentNumber)
		if others[a.TargetID] {
			d.Change = string(core.ChangeMove)
			d.Note = join("the account was not a student account before. Now it has a student number or is in a managed OU", d.Note)
			d.Values = []Value{{Key: core.KeyPlacement, Found: &a.Placement}}
		} else {
			d.Change = string(core.ChangeCreate)
			d.Values = []Value{{Key: core.KeyPlacement, Found: &a.Placement}, {Key: core.KeyUsername, Found: &a.Username}}
		}
		c.add(d)
	}
	return nil
}

func join(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "; ")
}

// unplanned begins a Difference for an account that the plan doesn't change. If the
// account isn't linked, its one match says whose it probably is.
func (c *comparer) unplanned(target config.Target, id, number string) Difference {
	d := Difference{Result: Extra, Target: target, TargetID: id, StudentNumber: number}
	if number == "" && c.claims[accountKey{target, id}] == 1 {
		for _, m := range c.Matches {
			if m.Target != target || m.TargetID != id {
				continue
			}
			if _, ok := c.owned(studentKey{target, m.StudentNumber}); ok {
				d.StudentNumber, d.Note = m.StudentNumber, signText[m.Sign]
			}
		}
	}
	d.Note = join(d.Note, c.why(d.StudentNumber))
	return d
}

// compareOld reports what changed about an account since the plan was made, apart
// from what the plan has a change for.
func (c *comparer) compareOld(target config.Target, old plan.SnapshotAccount) {
	key := accountKey{target, old.TargetID}
	planned := c.planned[key]
	a, exists := c.accounts[key]
	if !exists {
		if planned == nil { // otherwise its changes say so
			d := c.unplanned(target, old.TargetID, old.StudentNumber)
			d.Change = ChangeDelete
			c.add(d)
		}
		return
	}
	number := a.StudentNumber
	if number == "" {
		number = old.StudentNumber
	}
	d := c.unplanned(target, old.TargetID, number)
	report := func(change string, values ...Value) {
		d := d
		d.Change, d.Values = change, values
		c.add(d)
	}
	if a.StudentNumber != old.StudentNumber {
		report(ChangeLink, Value{Key: core.KeyStudentNumber, Before: &old.StudentNumber, Found: &a.StudentNumber})
	}
	was := core.Account{Username: old.Username, Email: old.Email, Enabled: old.Enabled, Placement: old.Placement, Fields: old.Fields}
	differs := func(key string) (Value, bool) {
		x, y := valueOf(was, key), valueOf(a, key)
		return Value{Key: key, Before: &x, Found: &y}, !planned[key] && !equal(key, x, y)
	}
	if v, ok := differs(core.KeyUsername); ok {
		report(ChangeUsername, v)
	}
	var updated []Value
	fields := []string{core.KeyEmail}
	for _, name := range plan.WrittenFields(c.Settings) {
		fields = append(fields, core.FieldKey(name))
	}
	for _, key := range fields {
		if v, ok := differs(key); ok {
			updated = append(updated, v)
		}
	}
	if len(updated) > 0 {
		report(string(core.ChangeUpdate), updated...)
	}
	if v, ok := differs(core.KeyPlacement); ok {
		report(string(core.ChangeMove), v)
	}
	if v, ok := differs(core.KeyEnabled); ok {
		change := core.ChangeDisable
		if a.Enabled {
			change = core.ChangeEnable
		}
		report(string(change), v)
	}
	for _, name := range slices.Sorted(slices.Values(a.Groups)) {
		if !planned[groupKey(name)] && !inGroup(core.Account{Groups: old.Groups}, name) {
			c.extraGroup(d, core.ChangeAddGroup, name, d.Note)
		}
	}
	for _, name := range old.Groups {
		if !planned[groupKey(name)] && !inGroup(a, name) {
			c.extraGroup(d, core.ChangeRemoveGroup, name, d.Note)
		}
	}
}
