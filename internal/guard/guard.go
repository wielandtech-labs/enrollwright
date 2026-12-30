// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// The reasons for refusing a change, besides plan.ReviewProtectedAccount. No
// setting and no approval turns a refusal off.
const (
	// ReviewOutsideManagedOUs means an account is, or would be put, outside
	// placement.managed_ous.
	ReviewOutsideManagedOUs rules.ReviewKind = "outside_managed_ous"
	// ReviewNotLinked means the account doesn't belong to the student the change
	// is for, or that student was never imported.
	ReviewNotLinked rules.ReviewKind = "not_linked"
	// ReviewScanNeeded counts the new accounts in a target that no finished scan
	// has read. The item has no student number.
	ReviewScanNeeded rules.ReviewKind = "scan_needed"
)

// Up to these many accounts, no percentage makes a plan wait for approval.
// Otherwise a small school would need it every day.
const (
	minDisables = 10
	minCreates  = 25 // also for enables and moves

	maxCreatePercent = 10 // the same
)

// Input is what Check needs. Existing and Students must be as they are now, not
// as they were when the plan was made.
type Input struct {
	Plan     plan.Plan
	Existing map[config.Target]plan.Existing // every target in the plan
	Students []string                        // the number of every student ever imported

	// Started holds the students whose create an earlier run of this plan sent
	// without a clear answer. The account may then be there but still turned off,
	// because a connector turns it on last.
	Started map[config.Target][]string

	// Scanned holds the targets in which a finished scan has looked for accounts
	// that exist but aren't linked. No account is created in the others.
	Scanned map[config.Target]bool
	// Undecided says for each student, by number, which account may be theirs. Until
	// a person has decided, they get no new account in any target. It has no names
	// in it.
	Undecided map[string]string

	// Rollover means that the plan is for the yearly rollover, which moves almost
	// everyone. A person has to approve each of those, so moves don't count.
	Rollover bool

	ManagedOUs        [][]string // config.Placement.ManagedOUs
	MaxDisablePercent float64    // config.Limits.MaxDisablePercent
}

// Checked is a plan without the changes that were refused. Only Check can fill
// one, so code that takes a Checked can't be given an unchecked plan.
type Checked struct {
	steps  []plan.Step
	review []rules.ReviewItem
	trips  []Trip
}

// Steps returns the changes that may be made, in order, once the plan has any
// approval it needs.
func (c Checked) Steps() []plan.Step { return slices.Clone(c.steps) }

// Review returns the plan's review items and one for each refused account or OU.
func (c Checked) Review() []rules.ReviewItem { return slices.Clone(c.review) }

// NeedsApproval reports whether a person has to approve the plan before any of
// it is applied.
func (c Checked) NeedsApproval() bool { return len(c.trips) > 0 }

// Trips returns the limits that the plan is over, in a fixed order.
func (c Checked) Trips() []Trip { return slices.Clone(c.trips) }

// Trip is a limit that a plan is over in one target.
type Trip struct {
	Target config.Target
	Kind   core.ChangeKind // disable, create, enable or move
	Count  int             // accounts
	Active int             // active accounts that Enrollwright may touch

	limit limit
}

// String describes the trip, such as "google: 12 accounts to disable, which is
// over the limit of 2% of 500 active accounts".
func (t Trip) String() string {
	return fmt.Sprintf("%s: %d accounts to %s, which is over the limit of %s%% of %d active accounts",
		t.Target, t.Count, t.Kind, t.limit, t.Active)
}

// Check takes out the changes that Enrollwright must never make, then counts
// the rest against the limits. If one change to an account is refused, so are
// the others in that target. It fails only if the input itself is wrong.
func Check(in Input) (Checked, error) {
	c, err := newChecker(in)
	if err != nil {
		return Checked{}, fmt.Errorf("check the plan: %w", err)
	}
	for _, step := range in.Plan.Steps {
		if step.Change.Kind == core.ChangeCreateOU {
			c.checkOU(step)
		}
	}
	for _, step := range in.Plan.Steps {
		if step.Change.Kind != core.ChangeCreateOU {
			c.checkAccount(step)
		}
	}
	for _, target := range slices.Sorted(maps.Keys(c.waiting)) {
		c.flag("", ReviewScanNeeded, "new accounts in %s are refused (%d in this plan), because nothing has looked yet for accounts that students already have there. "+
			"Run \"enrollwright adopt scan\"", target, c.waiting[target])
	}
	out := Checked{steps: c.allowed(in.Plan.Steps), review: append(slices.Clone(in.Plan.Review), c.review...)}
	plan.SortReview(out.review)
	out.trips = c.trips(out.steps)
	return out, nil
}

type key struct {
	target config.Target
	name   string // a student number, target ID or folded OU path
}

type checker struct {
	accounts map[key]core.Account   // by target ID
	linked   map[key][]core.Account // by student number
	created  map[key]bool           // student numbers that the plan creates an account for
	started  map[key]bool           // the same, if an earlier run may have made it
	scanned  map[config.Target]bool
	unsure   map[string]string     // from Input.Undecided
	waiting  map[config.Target]int // new accounts that wait for a scan
	students map[string]bool
	managed  map[config.Target][]string // folded OU paths
	active   map[config.Target]int
	disable  limit
	create   limit
	rollover bool

	refused    map[key]bool // by student number
	refusedOUs map[key]bool
	review     []rules.ReviewItem
}

func newChecker(in Input) (*checker, error) {
	c := &checker{
		accounts: map[key]core.Account{}, linked: map[key][]core.Account{}, created: map[key]bool{}, started: map[key]bool{}, students: map[string]bool{},
		managed: map[config.Target][]string{}, active: map[config.Target]int{},
		refused: map[key]bool{}, refusedOUs: map[key]bool{},
		scanned: in.Scanned, unsure: in.Undecided, waiting: map[config.Target]int{}, rollover: in.Rollover,
	}
	var err error
	if c.disable, err = newLimit(in.MaxDisablePercent, minDisables); err != nil {
		return nil, err
	}
	if c.create, err = newLimit(maxCreatePercent, minCreates); err != nil {
		return nil, err
	}
	for _, number := range in.Students {
		c.students[number] = true
	}
	for target, numbers := range in.Started {
		for _, number := range numbers {
			c.started[key{target, number}] = true
		}
	}
	if len(in.ManagedOUs) == 0 {
		return nil, errors.New("there are no managed OUs")
	}
	for target, existing := range in.Existing {
		for _, names := range in.ManagedOUs {
			path, err := rules.Placement(target, names) // fails if there are no names
			if err != nil {
				return nil, fmt.Errorf("placement.managed_ous for %s: %w", target, err)
			}
			c.managed[target] = append(c.managed[target], core.FoldCase(path))
		}
		for _, a := range existing.Accounts {
			id := key{target, a.TargetID}
			if _, twice := c.accounts[id]; twice || a.TargetID == "" {
				return nil, fmt.Errorf("%s has accounts without an ID of their own", target)
			}
			c.accounts[id] = a
			if a.StudentNumber != "" {
				id := key{target, a.StudentNumber}
				c.linked[id] = append(c.linked[id], a)
			}
			if kind, _ := c.untouchable(target, a); kind == "" && a.Enabled {
				c.active[target]++
			}
		}
	}
	for _, step := range in.Plan.Steps {
		if _, ok := in.Existing[step.Target]; !ok {
			return nil, fmt.Errorf("the accounts in %s are missing", step.Target)
		}
		if !step.Change.Kind.Valid() {
			return nil, fmt.Errorf("unknown kind of change for %s", step.Target)
		}
		if err := checkValues(step.Change); err != nil {
			return nil, fmt.Errorf("%s for %s: %w", step.Change.Kind, step.Target, err)
		}
		if step.Change.Kind == core.ChangeCreate {
			c.created[key{step.Target, step.Change.StudentNumber}] = true
		}
	}
	return c, nil
}

// values says what a kind of change sets.
type values struct {
	must   []string // every one of these, and not empty
	may    []string
	fields bool // any of accountFields
}

// allowedValues holds what each kind may set in Change.After. Linking an account
// to a student is not in it: an update can't set a student number.
var allowedValues = map[core.ChangeKind]values{
	core.ChangeCreateOU: {must: []string{core.KeyPlacement}},
	core.ChangeCreate: {
		must:   []string{core.KeyStudentNumber, core.KeyUsername, core.KeyEnabled, core.KeyPlacement},
		may:    []string{core.KeyEmail, core.KeyMustChangePassword},
		fields: true,
	},
	core.ChangeUpdate:      {may: []string{core.KeyEmail}, fields: true},
	core.ChangeMove:        {must: []string{core.KeyPlacement}},
	core.ChangeAddGroup:    {must: []string{core.KeyGroup}},
	core.ChangeRemoveGroup: {}, // the group is in Change.Before
	core.ChangeSetPassword: {may: []string{core.KeyMustChangePassword}},
	core.ChangeEnable:      {must: []string{core.KeyEnabled}},
	core.ChangeDisable:     {must: []string{core.KeyEnabled}},
}

// accountFields holds every field that Enrollwright can own. Others could
// control access.
var accountFields = []string{
	core.FieldFirstName, core.FieldLastName, core.FieldDisplayName,
	core.FieldDepartment, core.FieldTitle, core.FieldOffice, core.FieldCompany,
}

// checkValues refuses a change that would do more than its kind says, such as an
// update that turns the account off. It would get past the limits and refusals.
// The planner never makes one. Errors don't repeat any value.
func checkValues(change core.Change) error {
	allowed, ok := allowedValues[change.Kind]
	if !ok {
		return errors.New("nothing says what this kind of change may set")
	}
	for _, key := range allowed.must {
		if change.After[key] == "" {
			return fmt.Errorf("the change does not set the %s", key)
		}
	}
	for key := range change.After {
		if slices.Contains(allowed.must, key) || slices.Contains(allowed.may, key) {
			continue
		}
		isKey := func(field string) bool { return core.FieldKey(field) == key }
		if !allowed.fields || !slices.ContainsFunc(accountFields, isKey) {
			return fmt.Errorf("the change must not set %q", key)
		}
	}
	if !change.Password.IsZero() && change.Kind != core.ChangeCreate && change.Kind != core.ChangeSetPassword {
		return errors.New("the change must not carry a password")
	}
	if value, ok := change.After[core.KeyMustChangePassword]; ok && value != "true" {
		return fmt.Errorf("the change sets %s to something other than true", core.KeyMustChangePassword)
	}

	enabled := change.After[core.KeyEnabled]
	switch change.Kind {
	case core.ChangeCreateOU:
		if change.StudentNumber != "" || change.TargetID != "" {
			return errors.New("the change must not name a student or an account")
		}
	case core.ChangeCreate:
		if change.TargetID != "" {
			return errors.New("the change must not name an account that exists")
		}
		if change.After[core.KeyStudentNumber] != change.StudentNumber {
			return errors.New("the change sets another student's number")
		}
		if enabled != "true" && enabled != "false" {
			return errors.New("the change sets the wrong status")
		}
	case core.ChangeEnable, core.ChangeDisable:
		if enabled != strconv.FormatBool(change.Kind == core.ChangeEnable) {
			return errors.New("the change sets the wrong status")
		}
	case core.ChangeRemoveGroup:
		if change.Before[core.KeyGroup] == "" {
			return errors.New("the change does not say which group")
		}
	}
	return nil
}

// untouchable returns why Enrollwright must not touch an account, or an empty
// kind. The rest completes "the account ...".
func (c *checker) untouchable(target config.Target, a core.Account) (rules.ReviewKind, string) {
	switch {
	case a.Privileged:
		return plan.ReviewProtectedAccount, "has an admin role"
	case a.ReadOnly:
		return plan.ReviewProtectedAccount, "is managed by another system"
	case a.StudentNumber == "":
		return ReviewNotLinked, "has no student number"
	case !c.students[a.StudentNumber]:
		return ReviewNotLinked, "has a student number that was never imported"
	case !c.inManagedOU(target, a.Placement):
		return ReviewOutsideManagedOUs, "is outside placement.managed_ous"
	}
	return "", ""
}

func (c *checker) inManagedOU(target config.Target, placement string) bool {
	return slices.ContainsFunc(ancestors(target, placement), func(ou string) bool {
		return slices.Contains(c.managed[target], ou)
	})
}

// ancestors returns the folded path of an OU and of every OU above it.
func ancestors(target config.Target, placement string) []string {
	var paths []string
	path := ""
	for _, name := range rules.SplitPlacement(target, placement) {
		path = rules.JoinPlacement(target, path, name)
		paths = append(paths, core.FoldCase(path))
	}
	return paths
}

func (c *checker) flag(number string, kind rules.ReviewKind, format string, args ...any) {
	c.review = append(c.review, rules.ReviewItem{StudentNumber: number, Kind: kind, Detail: fmt.Sprintf(format, args...)})
}

func (c *checker) checkOU(step plan.Step) {
	path := step.Change.After[core.KeyPlacement]
	if c.inManagedOU(step.Target, path) {
		return
	}
	id := key{step.Target, core.FoldCase(path)}
	if !c.refusedOUs[id] {
		c.refusedOUs[id] = true
		c.flag("", ReviewOutsideManagedOUs,
			"the OU %q in %s does not exist, and Enrollwright does not create OUs outside placement.managed_ous", path, step.Target)
	}
}

func (c *checker) checkAccount(step plan.Step) {
	id := key{step.Target, step.Change.StudentNumber}
	if c.refused[id] {
		return
	}
	kind, why := c.refuse(step)
	if kind == "" {
		return
	}
	c.refused[id] = true
	if kind == ReviewScanNeeded {
		c.waiting[id.target]++ // all of them have the same reason
		return
	}
	c.flag(id.name, kind, "the changes for student number %q in %s are refused, because %s", id.name, step.Target, why)
}

// refuse returns why a change to an account must not be made, or an empty kind.
func (c *checker) refuse(step plan.Step) (rules.ReviewKind, string) {
	change := step.Change
	linked := c.linked[key{step.Target, change.StudentNumber}]
	// The create was made, but its result was lost. Repeating it finds the account.
	made := change.Kind == core.ChangeCreate && len(linked) == 1 &&
		alreadyCreated(change, linked[0], c.started[key{step.Target, change.StudentNumber}])
	switch {
	case !c.students[change.StudentNumber]:
		return ReviewNotLinked, "the student was never imported"
	case change.Kind == core.ChangeCreate && len(linked) > 0 && !made:
		return plan.ReviewDuplicateAccounts, "the student already has an account there"
	case len(linked) > 1:
		return plan.ReviewDuplicateAccounts, "several accounts have this number"
	case made:
		if kind, why := c.untouchable(step.Target, linked[0]); kind != "" {
			return kind, "the account " + why
		}
	case change.TargetID != "":
		a, ok := c.accounts[key{step.Target, change.TargetID}]
		if !ok {
			return ReviewNotLinked, "the account no longer exists"
		}
		if kind, why := c.untouchable(step.Target, a); kind != "" {
			return kind, "the account " + why
		}
		if a.StudentNumber != change.StudentNumber {
			return ReviewNotLinked, "the account belongs to another student number"
		}
	// Only a new account has no ID yet.
	case !c.created[key{step.Target, change.StudentNumber}]:
		return ReviewNotLinked, "the change does not say which account it is for"
	}
	if change.Kind != core.ChangeCreate && change.Kind != core.ChangeMove {
		return "", ""
	}
	placement := change.After[core.KeyPlacement]
	if !c.inManagedOU(step.Target, placement) {
		return ReviewOutsideManagedOUs, "the account would be put outside placement.managed_ous"
	}
	for _, ou := range ancestors(step.Target, placement) {
		if c.refusedOUs[key{step.Target, ou}] {
			return ReviewOutsideManagedOUs, "an OU above the account's does not exist and can't be created"
		}
	}
	if change.Kind != core.ChangeCreate || made {
		return "", ""
	}
	if why := c.unsure[change.StudentNumber]; why != "" {
		return rules.ReviewAccountMayExist, why
	}
	if !c.scanned[step.Target] {
		return ReviewScanNeeded, "nothing has looked for accounts that exist"
	}
	return "", ""
}

// alreadyCreated reports whether an account has every value that a create would
// set. The student number is the same already. If the create may have been cut off
// halfway, the account can also still be off.
func alreadyCreated(change core.Change, a core.Account, started bool) bool {
	for key, want := range change.After {
		var same bool
		switch key {
		case core.KeyMustChangePassword:
			same = true // an Account can't show it
		case core.KeyStudentNumber:
			same = a.StudentNumber == want
		case core.KeyUsername:
			same = a.Username == want
		case core.KeyEmail:
			same = a.Email == want
		case core.KeyEnabled:
			same = strconv.FormatBool(a.Enabled) == want || started && !a.Enabled
		case core.KeyPlacement:
			same = core.FoldCase(a.Placement) == core.FoldCase(want)
		default:
			same = slices.ContainsFunc(accountFields, func(name string) bool {
				return core.FieldKey(name) == key && a.Fields[name] == want
			})
		}
		if !same {
			return false
		}
	}
	return true
}

// allowed returns the steps that were not refused, without the new OUs that
// nothing needs any more.
func (c *checker) allowed(steps []plan.Step) []plan.Step {
	needed := map[key]bool{}
	for _, step := range steps {
		change := step.Change
		moves := change.Kind == core.ChangeCreate || change.Kind == core.ChangeMove
		if moves && !c.refused[key{step.Target, change.StudentNumber}] {
			for _, ou := range ancestors(step.Target, change.After[core.KeyPlacement]) {
				needed[key{step.Target, ou}] = true
			}
		}
	}
	var kept []plan.Step
	for _, step := range steps {
		change := step.Change
		if change.Kind == core.ChangeCreateOU {
			ou := key{step.Target, core.FoldCase(change.After[core.KeyPlacement])}
			if needed[ou] && !c.refusedOUs[ou] {
				kept = append(kept, step)
			}
		} else if !c.refused[key{step.Target, change.StudentNumber}] {
			kept = append(kept, step)
		}
	}
	return kept
}

// trips counts accounts, not changes, for each target on its own. A district
// with one broken target would otherwise be averaged out by the others.
func (c *checker) trips(steps []plan.Step) []Trip {
	// If the SIS or a wrong setting shows former students as active, their accounts
	// would all be turned on. So that has the same limit as new accounts.
	limits := map[core.ChangeKind]limit{core.ChangeDisable: c.disable, core.ChangeCreate: c.create, core.ChangeEnable: c.create}
	kinds := []core.ChangeKind{core.ChangeDisable, core.ChangeCreate, core.ChangeEnable}
	// A wrong school code or a mistake in placement.ou could move everyone.
	if !c.rollover {
		limits[core.ChangeMove] = c.create
		kinds = append(kinds, core.ChangeMove)
	}
	staysOff := c.staysOff(steps)
	type group struct {
		target config.Target
		kind   core.ChangeKind
	}
	accounts := map[group]map[string]bool{}
	for _, step := range steps {
		g := group{step.Target, step.Change.Kind}
		if _, limited := limits[g.kind]; !limited {
			continue
		}
		if g.kind == core.ChangeMove && staysOff[key{step.Target, step.Change.StudentNumber}] {
			continue
		}
		if accounts[g] == nil {
			accounts[g] = map[string]bool{}
		}
		accounts[g][step.Change.StudentNumber] = true
	}
	var trips []Trip
	for _, target := range slices.Sorted(maps.Keys(c.managed)) {
		for _, kind := range kinds {
			l, count, active := limits[kind], len(accounts[group{target, kind}]), c.active[target]
			if l.over(count, active) {
				trips = append(trips, Trip{target, kind, count, active, l})
			}
		}
	}
	return trips
}

// staysOff returns the students whose account will be off once the steps are done.
// Its move to the holding OU belongs to the disable, which has a limit of its own.
// If an earlier run of the plan was cut off after the disable, the account is off
// already and only the move is left.
func (c *checker) staysOff(steps []plan.Step) map[key]bool {
	off := map[key]bool{}
	for id, accounts := range c.linked {
		off[id] = len(accounts) == 1 && !accounts[0].Enabled
	}
	for _, step := range steps {
		switch step.Change.Kind {
		case core.ChangeDisable:
			off[key{step.Target, step.Change.StudentNumber}] = true
		case core.ChangeEnable:
			off[key{step.Target, step.Change.StudentNumber}] = false
		}
	}
	return off
}
