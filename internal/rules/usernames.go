// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// MaxUsername is the most characters a new username can have. It is the limit
// for sign-in names in AD.
const MaxUsername = 20

// Username is a username that belongs to a student for good.
type Username struct {
	StudentNumber string
	Username      string
	// First and Last are the student's name when their first username was
	// saved. If either is blank, name changes are not noticed.
	First, Last string
}

// UsernameInput is what usernames are worked out from.
type UsernameInput struct {
	Settings config.Username
	// Extra lists the names templates may use after .Extra. It comes from
	// config.Source.ExtraNames.
	Extra []string
	// Targets are the targets in the settings. Accounts must have an entry for
	// each, even an empty one.
	Targets []config.Target
	// Students are the ones who should have an account. Leave out a student who
	// should not get a username yet.
	Students []core.Student
	// Saved holds every username ever saved, including those of students who
	// have left.
	Saved []Username
	// Accounts holds every account in each target.
	Accounts map[config.Target][]core.Account
}

// AssignedUsername is the username a student has, or is proposed.
type AssignedUsername struct {
	Username
	// Unsaved means the username is not in UsernameInput.Saved. Save it with
	// the plan that uses it.
	Unsaved bool
}

// ReviewKind says why a person should look at a student.
type ReviewKind string

// The reasons for a review.
const (
	// ReviewNoUsername means no template gives the student a usable username.
	ReviewNoUsername ReviewKind = "no_username"
	// ReviewUsernamesDisagree means the student's saved username and linked
	// accounts don't agree on one name.
	ReviewUsernamesDisagree ReviewKind = "usernames_disagree"
	// ReviewUsernameInUse means the student's username is also on an account
	// that is not linked to them, or belongs to another student.
	ReviewUsernameInUse ReviewKind = "username_in_use"
	// ReviewAccountMayExist means an account that is not linked to anyone has a
	// name this student would have got. It may be theirs.
	ReviewAccountMayExist ReviewKind = "account_may_exist"
	// ReviewNameChanged means the student's name is not the one their username
	// was made from.
	ReviewNameChanged ReviewKind = "name_changed"

	// The kinds below come only from DesiredAccounts.

	// ReviewTemplateFailed means the email, OU, a group or a field can't be
	// worked out for the student.
	ReviewTemplateFailed ReviewKind = "template_failed"
	// ReviewEmailInUse means another student or account has the email address
	// this student would get.
	ReviewEmailInUse ReviewKind = "email_in_use"
	// ReviewEmailsDisagree means the student's accounts have different email
	// addresses, so it is not certain which one a new account should get.
	ReviewEmailsDisagree ReviewKind = "emails_disagree"
	// ReviewAccountDeleted means the student had an account in a target, but it is
	// gone or not linked to them any more. A person decides about a new one.
	ReviewAccountDeleted ReviewKind = "account_deleted"
)

// ReviewItem is something a person has to look at. Detail has no names or
// usernames in it, so it is safe to log. The one exception is a missing_group
// item from package plan, whose group name can contain a student's name.
type ReviewItem struct {
	StudentNumber string
	Kind          ReviewKind
	Detail        string
}

// AssignUsernames gives every student a username, or a review item that says why
// not. Students keep the username they have. The others get proposals, which
// are the same each time for the same input.
//
// Results are in student number order. It fails only if the input itself is
// wrong, such as when a target's accounts are missing.
func AssignUsernames(in UsernameInput) ([]AssignedUsername, []ReviewItem, error) {
	a, err := newAssigner(in)
	if err != nil {
		return nil, nil, fmt.Errorf("assign usernames: %w", err)
	}
	students := slices.Clone(in.Students)
	slices.SortStableFunc(students, func(x, y core.Student) int {
		return cmp.Compare(x.StudentNumber, y.StudentNumber)
	})
	for i, s := range students {
		if s.StudentNumber == "" {
			return nil, nil, errors.New("assign usernames: a student has no student number")
		}
		if i > 0 && students[i-1].StudentNumber == s.StudentNumber {
			return nil, nil, fmt.Errorf("assign usernames: student number %q appears twice", s.StudentNumber)
		}
		a.assign(s)
	}
	return a.assigned, a.review, nil
}

// use is one place where a username is already in use.
type use struct {
	target        config.Target
	studentNumber string // empty if the account is not linked
	privileged    bool
}

// assigner holds the state of one AssignUsernames call. Keys that stand for a
// username are always folded with core.FoldCase.
type assigner struct {
	templates []*tmpl.Template
	flag      bool

	owners map[string]string     // username to the student number it was saved for
	uses   map[string][]use      // every name found on an account
	saved  map[string][]Username // by student number
	linked map[string][]string   // student number to the usernames on their accounts

	proposed map[string]bool // names given out during this call
	next     map[string]int  // for each base, the next number to try

	assigned []AssignedUsername
	review   []ReviewItem
}

func newAssigner(in UsernameInput) (*assigner, error) {
	a := &assigner{
		flag:     in.Settings.OnNameChange == config.NameChangeFlag,
		owners:   map[string]string{},
		uses:     map[string][]use{},
		saved:    map[string][]Username{},
		linked:   map[string][]string{},
		proposed: map[string]bool{},
		next:     map[string]int{},
	}
	if len(in.Settings.Templates) == 0 {
		return nil, errors.New("there are no username templates")
	}
	for i, text := range in.Settings.Templates {
		t, err := tmpl.Parse(text, tmpl.Scope{Extra: in.Extra})
		if err != nil {
			return nil, fmt.Errorf("username template %d: %w", i+1, err)
		}
		a.templates = append(a.templates, t)
	}
	for _, u := range in.Saved {
		if u.StudentNumber == "" || u.Username == "" {
			return nil, errors.New("a saved username is incomplete")
		}
		key := core.FoldCase(u.Username)
		if owner, ok := a.owners[key]; ok && owner != u.StudentNumber {
			return nil, fmt.Errorf("student numbers %q and %q have the same saved username", owner, u.StudentNumber)
		}
		a.owners[key] = u.StudentNumber
		a.saved[u.StudentNumber] = append(a.saved[u.StudentNumber], u)
	}
	if len(in.Targets) == 0 {
		return nil, errors.New("there are no targets")
	}
	for _, target := range in.Targets {
		accounts, ok := in.Accounts[target]
		if !ok {
			return nil, fmt.Errorf("the accounts in %s are missing, so a username there could be given out twice", target)
		}
		for _, account := range accounts {
			a.addAccount(target, account)
		}
	}
	return a, nil
}

func (a *assigner) addAccount(target config.Target, account core.Account) {
	if account.StudentNumber != "" && account.Username != "" {
		a.linked[account.StudentNumber] = append(a.linked[account.StudentNumber], account.Username)
	}
	u := use{target, account.StudentNumber, account.Privileged}
	for _, name := range append([]string{account.Username, account.Email}, account.Aliases...) {
		// An address on any domain takes the name before its @, because a
		// target can treat its domains as one.
		local, _, isAddress := strings.Cut(name, "@")
		for _, name := range []string{name, local} {
			key := core.FoldCase(name)
			if name != "" && !slices.Contains(a.uses[key], u) {
				a.uses[key] = append(a.uses[key], u)
			}
			if !isAddress {
				break
			}
		}
	}
}

func (a *assigner) free(name string) bool {
	key := core.FoldCase(name)
	return a.owners[key] == "" && len(a.uses[key]) == 0 && !a.proposed[key]
}

func (a *assigner) flagStudent(s core.Student, kind ReviewKind, format string, args ...any) {
	a.review = append(a.review, ReviewItem{s.StudentNumber, kind, fmt.Sprintf(format, args...)})
}

func (a *assigner) assign(s core.Student) {
	if len(a.saved[s.StudentNumber]) > 0 || len(a.linked[s.StudentNumber]) > 0 {
		a.keep(s)
	} else {
		a.propose(s)
	}
}

// keep finds the username a student already has. If that is not certain, the
// student gets a review item, and never a new username.
func (a *assigner) keep(s core.Student) {
	saved, linked := a.saved[s.StudentNumber], distinct(a.linked[s.StudentNumber])

	var result AssignedUsername
	switch {
	case len(linked) > 1:
		a.flagStudent(s, ReviewUsernamesDisagree, "the student's linked accounts have different usernames")
		return
	case len(linked) == 1:
		i := slices.IndexFunc(saved, func(u Username) bool { return strings.EqualFold(u.Username, linked[0]) })
		if i >= 0 {
			result.Username = saved[i]
			break
		}
		if len(saved) > 0 {
			a.flagStudent(s, ReviewUsernamesDisagree, "the student's linked account does not have their saved username")
			return
		}
		if owner := a.owners[core.FoldCase(linked[0])]; owner != "" {
			a.flagStudent(s, ReviewUsernameInUse, "the username on the student's account was saved for student number %q", owner)
			return
		}
		result = AssignedUsername{Username{s.StudentNumber, linked[0], s.First, s.Last}, true}
	case len(saved) > 1:
		a.flagStudent(s, ReviewUsernamesDisagree, "the student has several saved usernames and no linked account to choose between them")
		return
	default:
		result.Username = saved[0]
	}

	uses := a.uses[core.FoldCase(result.Username.Username)]
	isOther := func(u use) bool { return u.studentNumber != "" && u.studentNumber != s.StudentNumber }
	if i := slices.IndexFunc(uses, isOther); i >= 0 {
		a.flagStudent(s, ReviewUsernameInUse, "the student's username is also on the account of student number %q in %s",
			uses[i].studentNumber, uses[i].target)
		if result.Unsaved {
			return // only one of them can save it, and a person has to say who
		}
	} else if i := slices.IndexFunc(uses, func(u use) bool { return u.studentNumber == "" }); i >= 0 {
		a.flagStudent(s, ReviewUsernameInUse, "the student's username is also on an account in %s that is not linked to a student", uses[i].target)
	}
	a.assigned = append(a.assigned, result)

	if a.flag && nameChanged(result.Username, s) {
		a.flagStudent(s, ReviewNameChanged, "the student's name changed after their username was made; the username stays the same")
	}
}

// distinct drops repeats, ignoring case.
func distinct(names []string) []string {
	var result []string
	for _, name := range names {
		if !slices.ContainsFunc(result, func(other string) bool { return strings.EqualFold(name, other) }) {
			result = append(result, name)
		}
	}
	return result
}

func nameChanged(u Username, s core.Student) bool {
	return u.First != "" && u.Last != "" &&
		(tmpl.NameKey(u.First) != tmpl.NameKey(s.First) || tmpl.NameKey(u.Last) != tmpl.NameKey(s.Last))
}

// propose finds a free username for a student who has none.
func (a *assigner) propose(s core.Student) {
	var bases, problems []string
	for i, t := range a.templates {
		base, err := renderUsername(t, s)
		if err != nil {
			problems = append(problems, fmt.Sprintf("template %d: %v", i+1, err))
			continue
		}
		bases = append(bases, base)
	}
	if len(bases) == 0 {
		a.flagStudent(s, ReviewNoUsername, "no username template works for this student: %s", strings.Join(problems, "; "))
		return
	}

	mayExist := false
	name := ""
	for _, base := range bases {
		candidate := withSuffix(base, "")
		if a.free(candidate) {
			name = candidate
			break
		}
		if target, ok := a.unlinkedUse(candidate); ok && !mayExist {
			mayExist = true
			a.flagStudent(s, ReviewAccountMayExist,
				"an account in %s that is not linked to a student has a username this student would have got, and may be theirs", target)
		}
	}
	if name == "" {
		name = a.numbered(bases[0])
	}
	a.proposed[core.FoldCase(name)] = true
	a.assigned = append(a.assigned, AssignedUsername{Username{s.StudentNumber, name, s.First, s.Last}, true})
}

// renderUsername returns a username that every target accepts, once withSuffix
// has shortened it.
func renderUsername(t *tmpl.Template, s core.Student) (string, error) {
	base, err := t.RenderUsername(tmpl.Data{Student: s})
	if err != nil {
		return "", err
	}
	if err := checkUsername(base); err != nil {
		return "", err
	}
	return base, nil
}

// unlinkedUse finds an account with this name that could belong to a student
// whom nobody has linked yet.
func (a *assigner) unlinkedUse(name string) (config.Target, bool) {
	key := core.FoldCase(name)
	if a.owners[key] != "" {
		return "", false
	}
	for _, u := range a.uses[key] {
		if u.studentNumber == "" && !u.privileged {
			return u.target, true
		}
	}
	return "", false
}

// numbered adds the first number from 2 up that makes the name free.
func (a *assigner) numbered(base string) string {
	key := core.FoldCase(base)
	// Names only ever get taken, so a number that failed once always will.
	for n := max(2, a.next[key]); ; n++ {
		if name := withSuffix(base, strconv.Itoa(n)); a.free(name) {
			a.next[key] = n + 1
			return name
		}
	}
}

// withSuffix shortens the base to make room for the suffix. A dot is never left
// at the cut.
func withSuffix(base, suffix string) string {
	// checkUsername has made sure that every character is one byte.
	base = base[:min(len(base), MaxUsername-len(suffix))]
	return strings.TrimRight(base, ".") + suffix
}

var allowedUsername = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// checkUsername accepts only what AD, Entra and Google all accept. Length is
// not checked, because withSuffix takes care of it.
func checkUsername(name string) error {
	switch {
	case name == "":
		return errors.New("the result is empty")
	case !allowedUsername.MatchString(name):
		return errors.New("the result has a character other than a to z, 0 to 9, dot, dash and underscore")
	case strings.HasPrefix(name, "."), strings.HasSuffix(name, "."), strings.Contains(name, ".."):
		return errors.New("the result starts or ends with a dot, or has two in a row")
	}
	return nil
}
