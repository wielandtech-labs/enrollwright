// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// Pair is an account that is not linked and a student who may own it.
type Pair struct {
	Target        config.Target
	TargetID      string
	StudentNumber string
}

// Sign is what an account and a student have in common.
type Sign string

// The signs, from the strongest to the weakest.
const (
	SignNumber   Sign = "student_number" // in the place that the settings name
	SignEmail    Sign = "email"
	SignUsername Sign = "username"
	SignName     Sign = "name" // first and last name; never enough to link an account
)

// Match is an account that may belong to a student. Until a person has decided,
// the student must not get a new account.
type Match struct {
	Pair
	Sign Sign
	// Problem says why the match is a conflict, which can't be accepted. It has no
	// names in it. It is empty if the account can be linked.
	Problem string
}

// MatchInput is what matches are worked out from.
type MatchInput struct {
	Settings *config.Settings
	// Students holds every student ever imported, also those who left. Their
	// graduation years are filled in as far as they are known.
	Students []core.Student
	Saved    []Username
	// Accounts holds every account in each target that is to be searched.
	Accounts map[config.Target][]core.Account
	// Numbers holds the student numbers found in the place that the settings name,
	// by target and target ID. Usernames are not in it.
	Numbers map[config.Target]map[string]string
	// Rejected holds the pairs that a person has said don't belong together.
	Rejected map[Pair]bool
}

// How sure a sign is. A pair is dropped if its student or its account has a surer
// one, because many students can expect the same username.
const (
	byName     = iota + 1 // only the name fits
	byTemplate            // the username or email that the student would have got
	byRecord              // the student number, or a username or email that is the student's already
)

type candidate struct {
	Match
	sure int
}

// MatchAccounts looks for accounts that are not linked, but may belong to a
// student without an account in the same target. The result is sorted and is the
// same each time for the same input.
func MatchAccounts(in MatchInput) ([]Match, error) {
	m, err := newMatcher(in)
	if err != nil {
		return nil, fmt.Errorf("match accounts: %w", err)
	}
	var matches []Match
	for _, target := range in.Settings.Targets {
		if accounts, ok := in.Accounts[target]; ok {
			found, err := m.target(target, accounts)
			if err != nil {
				return nil, fmt.Errorf("match accounts: %w", err)
			}
			matches = append(matches, found...)
		}
	}
	return matches, nil
}

// identity holds the folded names that a student has or would get.
type identity struct {
	number                      string
	usernames, emails           []string // the student's already
	otherUsernames, otherEmails []string // from the templates
	names                       []string // spellings of the full name, from fullName
}

type matcher struct {
	in         MatchInput
	identities []identity
	known      map[string]bool   // student numbers
	owners     map[string]string // folded username to the student it was saved for
}

func newMatcher(in MatchInput) (*matcher, error) {
	m := &matcher{in: in, known: map[string]bool{}, owners: map[string]string{}}
	var usernames []*tmpl.Template
	for i, text := range in.Settings.Username.Templates {
		t, err := tmpl.Parse(text, tmpl.Scope{Extra: in.Settings.Source.ExtraNames()})
		if err != nil {
			return nil, fmt.Errorf("username template %d: %w", i+1, err)
		}
		usernames = append(usernames, t)
	}
	templates, err := ParseTemplates(in.Settings)
	if err != nil {
		return nil, err
	}
	saved := map[string][]string{}
	for _, u := range in.Saved {
		m.owners[core.FoldCase(u.Username)] = u.StudentNumber
		saved[u.StudentNumber] = append(saved[u.StudentNumber], u.Username)
	}
	emails := map[string][]string{}
	for _, accounts := range in.Accounts {
		for _, a := range accounts {
			if a.StudentNumber == "" {
				continue
			}
			if a.Username != "" {
				saved[a.StudentNumber] = append(saved[a.StudentNumber], a.Username)
			}
			if a.Email != "" {
				emails[a.StudentNumber] = append(emails[a.StudentNumber], a.Email)
			}
		}
	}
	for _, s := range in.Students {
		if s.StudentNumber == "" || m.known[s.StudentNumber] {
			return nil, errors.New("a student has no student number, or appears twice")
		}
		m.known[s.StudentNumber] = true
		id := identity{number: s.StudentNumber, usernames: saved[s.StudentNumber], emails: emails[s.StudentNumber]}
		for _, t := range usernames {
			if base, err := renderUsername(t, s); err == nil {
				id.otherUsernames = append(id.otherUsernames, withSuffix(base, ""))
			}
		}
		email := func(username string, add *[]string) {
			if text, err := renderChecked(templates.Email, tmpl.Data{Student: s, Username: username}, checkEmail); err == nil {
				*add = append(*add, text)
			}
		}
		for _, name := range saved[s.StudentNumber] {
			email(name, &id.emails)
		}
		for _, name := range id.otherUsernames {
			email(name, &id.otherEmails)
		}
		for _, list := range []*[]string{&id.usernames, &id.emails, &id.otherUsernames, &id.otherEmails} {
			*list = folded(*list)
		}
		for _, first := range []string{s.First, s.Preferred} {
			id.names = append(id.names, fullName(first, s.Last), fullName(s.Last, first))
		}
		m.identities = append(m.identities, id)
	}
	return m, nil
}

func folded(list []string) []string {
	result := make([]string, len(list))
	for i, s := range list {
		result[i] = core.FoldCase(s)
	}
	slices.Sort(result)
	return slices.Compact(result)
}

// fullName returns the same text for two spellings of a name. It is empty unless
// both parts have a letter.
func fullName(a, b string) string {
	x, y := tmpl.NameKey(a), tmpl.NameKey(b)
	if x == "" || y == "" {
		return ""
	}
	return x + y
}

// index finds the accounts of one target that nobody owns yet.
type index struct {
	numbers, emails, usernames, names map[string][]int // to a place in the list of accounts
}

func add(m map[string][]int, key string, i int) {
	if key != "" && !slices.Contains(m[key], i) {
		m[key] = append(m[key], i)
	}
}

func (m *matcher) target(target config.Target, accounts []core.Account) ([]Match, error) {
	managed, err := NewManaged(target, m.in.Settings.Placement.ManagedOUs)
	if err != nil {
		return nil, err
	}
	linked := map[string]bool{}
	found := index{map[string][]int{}, map[string][]int{}, map[string][]int{}, map[string][]int{}}
	// AD syncs the student number to Entra, so there these can only be linked in AD.
	skipSynced := target == config.TargetEntra && slices.Contains(m.in.Settings.Targets, config.TargetAD)
	for i, a := range accounts {
		if m.known[a.StudentNumber] {
			linked[a.StudentNumber] = true
			continue
		}
		if a.ReadOnly && skipSynced {
			continue
		}
		if m.in.Settings.NumberFields[target] == config.NumberInUsername {
			add(found.numbers, a.Username, i)
		}
		add(found.numbers, m.in.Numbers[target][a.TargetID], i)
		add(found.usernames, core.FoldCase(a.Username), i)
		for _, address := range append([]string{a.Email}, a.Aliases...) {
			// As in AssignUsernames: the name is taken on every domain.
			local, _, isAddress := strings.Cut(address, "@")
			add(found.usernames, core.FoldCase(local), i)
			if isAddress {
				add(found.emails, core.FoldCase(address), i)
			}
		}
		if untouchable(managed, a) == "" {
			add(found.names, fullName(a.Fields[core.FieldFirstName], a.Fields[core.FieldLastName]), i)
			add(found.names, tmpl.NameKey(a.Fields[core.FieldDisplayName]), i)
		}
	}

	pairs := map[Pair]*candidate{}
	for _, id := range m.identities {
		if linked[id.number] {
			continue
		}
		note := func(sure int, sign Sign, places []int) {
			for _, i := range places {
				pair := Pair{target, accounts[i].TargetID, id.number}
				if m.in.Rejected[pair] || pairs[pair] != nil {
					continue // the first sign is the strongest
				}
				pairs[pair] = &candidate{Match{pair, sign, untouchable(managed, accounts[i])}, sure}
			}
		}
		each := func(sure int, sign Sign, keys []string, in map[string][]int) {
			for _, key := range keys {
				if key != "" {
					note(sure, sign, in[key])
				}
			}
		}
		note(byRecord, SignNumber, found.numbers[id.number])
		each(byRecord, SignEmail, id.emails, found.emails)
		each(byRecord, SignUsername, id.usernames, found.usernames)
		each(byTemplate, SignEmail, id.otherEmails, found.emails)
		each(byTemplate, SignUsername, id.otherUsernames, found.usernames)
		each(byName, SignName, id.names, found.names)
	}

	usernames := map[string]string{}
	for _, a := range accounts {
		usernames[a.TargetID] = core.FoldCase(a.Username)
	}
	return m.sort(pairs, usernames), nil
}

// sort tells the conflicts from the accounts that can be linked.
func (m *matcher) sort(pairs map[Pair]*candidate, usernames map[string]string) []Match {
	bestOfStudent, bestOfAccount := map[string]int{}, map[string]int{}
	for pair, c := range pairs {
		bestOfStudent[pair.StudentNumber] = max(bestOfStudent[pair.StudentNumber], c.sure)
		bestOfAccount[pair.TargetID] = max(bestOfAccount[pair.TargetID], c.sure)
	}
	ofStudent, ofAccount := map[string]int{}, map[string]int{}
	var kept []*candidate
	for pair, c := range pairs {
		if c.sure == bestOfStudent[pair.StudentNumber] && c.sure == bestOfAccount[pair.TargetID] {
			kept = append(kept, c)
			ofStudent[pair.StudentNumber]++
			ofAccount[pair.TargetID]++
		}
	}
	matches := make([]Match, 0, len(kept))
	for _, c := range kept {
		owner := m.owners[usernames[c.TargetID]]
		switch {
		case c.Problem != "": // nobody can link the account
		case c.Sign == SignName:
			c.Problem = "only the name fits"
		case ofStudent[c.StudentNumber] > 1:
			c.Problem = fmt.Sprintf("%d accounts fit this student", ofStudent[c.StudentNumber])
		case ofAccount[c.TargetID] > 1:
			c.Problem = fmt.Sprintf("%d students fit this account", ofAccount[c.TargetID])
		case owner != "" && owner != c.StudentNumber:
			c.Problem = fmt.Sprintf("the account's username was saved for student number %q", owner)
		}
		matches = append(matches, c.Match)
	}
	slices.SortFunc(matches, func(x, y Match) int {
		return cmp.Or(cmp.Compare(x.StudentNumber, y.StudentNumber), cmp.Compare(x.TargetID, y.TargetID))
	})
	return matches
}

// Managed holds the folded paths of placement.managed_ous in one target.
type Managed struct {
	target config.Target
	paths  []string
}

// NewManaged writes the managed OUs as a target does.
func NewManaged(target config.Target, ous [][]string) (Managed, error) {
	m := Managed{target: target}
	for _, names := range ous {
		path, err := Placement(target, names)
		if err != nil {
			return Managed{}, fmt.Errorf("placement.managed_ous for %s: %w", target, err)
		}
		m.paths = append(m.paths, core.FoldCase(path))
	}
	return m, nil
}

// Contains reports whether a placement is one of the managed OUs or below one.
func (m Managed) Contains(placement string) bool {
	path := ""
	for _, name := range SplitPlacement(m.target, placement) {
		path = JoinPlacement(m.target, path, name)
		if slices.Contains(m.paths, core.FoldCase(path)) {
			return true
		}
	}
	return false
}

// untouchable returns why an account can't be linked, or nothing. The guard checks
// it again.
func untouchable(managed Managed, a core.Account) string {
	switch {
	case a.Privileged:
		return "the account has an admin role"
	case a.ReadOnly:
		return "the account is managed by another system"
	case a.StudentNumber != "":
		return "the account has a student number that was never imported"
	case !managed.Contains(a.Placement):
		return "the account is outside placement.managed_ous"
	}
	return ""
}
