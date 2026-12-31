// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// Templates holds the checked templates for everything but usernames and
// passwords. Their results are not escaped for any directory.
type Templates struct {
	Email  *tmpl.Template
	OU     *tmpl.PathTemplate
	Groups []*tmpl.Template          // in the order of the settings
	Fields map[string]*tmpl.Template // by name, such as core.FieldDepartment
}

// ParseTemplates reads the templates in the settings.
func ParseTemplates(settings *config.Settings) (*Templates, error) {
	scope := tmpl.Scope{Username: true, Extra: settings.Source.ExtraNames()}
	t := &Templates{Fields: map[string]*tmpl.Template{}}
	var err error
	if t.Email, err = tmpl.Parse(settings.Email, scope); err != nil {
		return nil, fmt.Errorf("email: %w", err)
	}
	if t.OU, err = tmpl.ParsePath(settings.Placement.OU, scope); err != nil {
		return nil, fmt.Errorf("placement.ou: %w", err)
	}
	for i, group := range settings.Groups {
		parsed, err := tmpl.Parse(group.Name, scope)
		if err != nil {
			return nil, fmt.Errorf("groups[%d]: %w", i, err)
		}
		t.Groups = append(t.Groups, parsed)
	}
	for name, text := range settings.Fields {
		if t.Fields[name], err = tmpl.Parse(text, scope); err != nil {
			return nil, fmt.Errorf("fields.%s: %w", name, err)
		}
	}
	return t, nil
}

// dependsOnGrade reports whether a template uses anything that the SIS changes
// when it moves students to the next school year.
func dependsOnGrade(uses func(field string) bool) bool {
	return uses("Grade") || uses("School") || uses(fieldGradYear)
}

// NamesNeedGradYear reports whether a username or an email depends on the student's
// graduation year.
func NamesNeedGradYear(settings *config.Settings) (bool, error) {
	t, err := ParseTemplates(settings)
	if err != nil {
		return false, err
	}
	needs := t.Email.Uses(fieldGradYear)
	for i, text := range settings.Username.Templates {
		username, err := tmpl.Parse(text, tmpl.Scope{Extra: settings.Source.ExtraNames()})
		if err != nil {
			return false, fmt.Errorf("username template %d: %w", i+1, err)
		}
		needs = needs || username.Uses(fieldGradYear)
	}
	return needs, nil
}

// RolloverMatters reports whether a rollover can change any account that exists.
func RolloverMatters(settings *config.Settings) (bool, error) {
	t, err := ParseTemplates(settings)
	if err != nil {
		return false, err
	}
	matters := dependsOnGrade(t.OU.Uses)
	for _, group := range t.Groups {
		matters = matters || dependsOnGrade(group.Uses)
	}
	for _, field := range t.Fields {
		matters = matters || dependsOnGrade(field.Uses)
	}
	return matters, nil
}

// AccountInput is what desired accounts are worked out from.
type AccountInput struct {
	Settings *config.Settings
	Today    time.Time
	// SchoolYearEnd is the year the export's school year ends in, such as 2027.
	// Zero means to work it out from Today.
	SchoolYearEnd int

	// Enable holds the students whose accounts should exist and be on.
	Enable []core.Student
	// CreateOff holds the students who should get accounts that are turned off.
	// An account that they have already is left as it is.
	CreateOff []core.Student
	// Disable holds the numbers of students whose accounts should be off. Leave
	// out a student whose account should stay as it is for now.
	Disable []string

	// Hold keeps what a rollover changes as it is on the accounts that exist: the
	// OU, groups and fields whose templates use the grade, school or graduation
	// year. Pass plan.Input.KeepGroups too, from HeldGroups.
	Hold bool
	// TurnOn holds, for each target, the students whose account there is off and
	// will be turned on if they are in Enable. Hold doesn't apply to these, because
	// what the account has now is from when the student left.
	TurnOn map[config.Target][]string
	// Gone holds the ID of each account that a student had before, by target and
	// student number, if the student has none there now. They get no new one.
	Gone map[config.Target]map[string]string

	// SavedUsernames and Accounts are as in UsernameInput.
	SavedUsernames []Username
	Accounts       map[config.Target][]core.Account
}

// AccountResult is the outcome of DesiredAccounts. A student who is held back is
// in Review and has no account in Accounts for the targets concerned. Never read
// a missing account as one to disable.
type AccountResult struct {
	// Accounts are in student number order, then in the order of the targets
	// in the settings.
	Accounts []core.DesiredAccount
	// Usernames holds the username of each student in Accounts who is enabled or
	// gets a new account.
	Usernames []AssignedUsername
	Review    []ReviewItem // in student number order
	// NeedSchoolYear is how many students are held back only because the school year
	// is not known.
	NeedSchoolYear int
}

// DesiredAccounts works out the account each student should have in each target.
//
//   - An enabled student gets an account in every target. If one target has a
//     problem, a student without any account waits for all of them, so that new
//     accounts start out together.
//   - A student in CreateOff gets an account that is off in every target where
//     they have none.
//   - A disabled student's accounts go to the holding OU, if there is one, and
//     keep everything else but Enabled. Groups is only a copy of what the account
//     has: the plan takes out the ones that Enrollwright manages. No account is
//     created for them.
//   - A student whose earlier account is gone gets no new one there.
//   - In Fields, an empty value means the field should be blank. A field that is
//     not there is not Enrollwright's to change.
//   - If one target has two accounts for a student, neither is returned.
//   - A student whose account needs a graduation year that can't be worked out,
//     because the school year is not known, is held back in every target.
//
// It fails only if the input itself is wrong.
func DesiredAccounts(in AccountInput) (AccountResult, error) {
	b, err := newBuilder(in)
	if err != nil {
		return AccountResult{}, fmt.Errorf("work out accounts: %w", err)
	}
	createOff, err := b.canCreateOff(in)
	if err != nil {
		return AccountResult{}, fmt.Errorf("work out accounts: %w", err)
	}
	off := map[string]bool{}
	for _, s := range createOff {
		off[s.StudentNumber] = true
	}
	students, err := b.withGradYears(in, slices.Concat(in.Enable, createOff))
	if err != nil {
		return AccountResult{}, fmt.Errorf("work out accounts: %w", err)
	}
	assigned, review, err := AssignUsernames(UsernameInput{
		Settings: in.Settings.Username,
		Extra:    in.Settings.Source.ExtraNames(),
		Targets:  in.Settings.Targets,
		Students: students,
		Saved:    in.SavedUsernames,
		Accounts: in.Accounts,
	})
	if err != nil {
		return AccountResult{}, fmt.Errorf("work out accounts: %w", err)
	}
	b.review = append(b.review, review...)

	byNumber := make(map[string]core.Student, len(students))
	for _, s := range students {
		byNumber[s.StudentNumber] = s
	}
	drafts := make([]*draft, 0, len(assigned))
	for _, username := range assigned {
		drafts = append(drafts, b.enable(byNumber[username.StudentNumber], username, !off[username.StudentNumber]))
	}
	b.holdSharedEmails(drafts)

	var result AccountResult
	for _, d := range drafts {
		if d.held && !d.hasAccount {
			continue
		}
		if len(d.accounts) > 0 {
			result.Accounts = append(result.Accounts, d.accounts...)
			result.Usernames = append(result.Usernames, d.username)
		}
	}
	seen := map[string]bool{}
	for _, number := range in.Disable {
		if _, enabled := byNumber[number]; enabled || number == "" || seen[number] {
			return AccountResult{}, fmt.Errorf("work out accounts: student number %q to disable is blank, repeated or also enabled", number)
		}
		seen[number] = true
		result.Accounts = append(result.Accounts, b.disable(number)...)
	}
	slices.SortStableFunc(result.Accounts, func(x, y core.DesiredAccount) int {
		return cmp.Compare(x.StudentNumber, y.StudentNumber)
	})
	result.Review, result.NeedSchoolYear = b.review, b.needSchoolYear
	slices.SortStableFunc(result.Review, func(x, y ReviewItem) int {
		return cmp.Compare(x.StudentNumber, y.StudentNumber)
	})
	return result, nil
}

// draft is what one enabled student should have, before students are compared.
type draft struct {
	username   AssignedUsername
	accounts   []core.DesiredAccount
	hasAccount bool            // in any target
	emails     map[string]bool // folded addresses already on their accounts
	held       bool            // a problem in at least one target
}

type linkKey struct {
	target        config.Target
	studentNumber string
}

type nameKey struct {
	target config.Target
	name   string // folded with core.FoldCase
}

type builder struct {
	settings  *config.Settings
	templates *Templates
	hold      bool
	turnOn    map[linkKey]bool
	gone      map[config.Target]map[string]string
	exists    map[linkKey]bool         // by target ID instead of student number
	holding   map[config.Target]string // the holding OU, if there is one
	password  *tmpl.Template           // nil for a passphrase
	linked    map[linkKey][]core.Account
	saved     map[string]bool // student numbers with a saved username

	// These give the student numbers of the accounts that use a name, or an
	// empty number for an account that isn't linked.
	names  map[nameKey][]string
	emails map[nameKey][]string

	review         []ReviewItem
	needSchoolYear int // see AccountResult
}

func newBuilder(in AccountInput) (*builder, error) {
	templates, err := ParseTemplates(in.Settings)
	if err != nil {
		return nil, err
	}
	password, err := PasswordTemplate(in.Settings)
	if err != nil {
		return nil, err
	}
	b := &builder{
		settings:  in.Settings,
		templates: templates,
		hold:      in.Hold,
		turnOn:    map[linkKey]bool{},
		gone:      in.Gone,
		exists:    map[linkKey]bool{},
		holding:   map[config.Target]string{},
		password:  password,
		linked:    map[linkKey][]core.Account{},
		saved:     map[string]bool{},
		names:     map[nameKey][]string{},
		emails:    map[nameKey][]string{},
	}
	for _, u := range in.SavedUsernames {
		b.saved[u.StudentNumber] = true
	}
	for _, target := range in.Settings.Targets {
		if names := in.Settings.Lifecycle.HoldingOU; len(names) > 0 {
			if target == config.TargetEntra {
				names = in.Settings.EntraPlacement(names)
			}
			if b.holding[target], err = Placement(target, names); err != nil {
				return nil, fmt.Errorf("lifecycle.holding_ou in %s: %w", target, err)
			}
		}
		for _, number := range in.TurnOn[target] {
			b.turnOn[linkKey{target, number}] = true
		}
		for _, a := range in.Accounts[target] {
			b.exists[linkKey{target, a.TargetID}] = true
			if a.StudentNumber != "" {
				key := linkKey{target, a.StudentNumber}
				b.linked[key] = append(b.linked[key], a)
			}
			for _, name := range append([]string{a.Username, a.Email}, a.Aliases...) {
				local, _, isAddress := strings.Cut(name, "@")
				if isAddress {
					key := nameKey{target, core.FoldCase(name)}
					b.emails[key] = append(b.emails[key], a.StudentNumber)
				}
				key := nameKey{target, core.FoldCase(local)}
				b.names[key] = append(b.names[key], a.StudentNumber)
			}
		}
	}
	return b, nil
}

func (b *builder) flag(number string, kind ReviewKind, format string, args ...any) {
	b.review = append(b.review, ReviewItem{number, kind, fmt.Sprintf(format, args...)})
}

const fieldGradYear = "GradYear"

func usernamesUse(settings *config.Settings, field string) (bool, error) {
	uses := false
	for i, text := range settings.Username.Templates {
		t, err := tmpl.Parse(text, tmpl.Scope{Extra: settings.Source.ExtraNames()})
		if err != nil {
			return false, fmt.Errorf("username template %d: %w", i+1, err)
		}
		uses = uses || t.Uses(field)
	}
	return uses, nil
}

// canCreateOff returns the students in CreateOff who can get an account now. The
// SIS may already show the grade that a pre-enrolled student starts in next year,
// so a graduation year worked out from it could be wrong. Usernames and email
// addresses never change, so there the student has to wait.
func (b *builder) canCreateOff(in AccountInput) ([]core.Student, error) {
	usernameUses, err := usernamesUse(in.Settings, fieldGradYear)
	if err != nil {
		return nil, err
	}
	var students []core.Student
	for _, s := range in.CreateOff {
		if !slices.ContainsFunc(b.settings.Targets, func(t config.Target) bool { return len(b.linked[linkKey{t, s.StudentNumber}]) == 0 }) {
			continue
		}
		if s.GradYear == 0 && (usernameUses && !b.saved[s.StudentNumber] || b.templates.Email.Uses(fieldGradYear)) {
			b.flag(s.StudentNumber, ReviewGradYearUnknown, "the username or email address needs a graduation year, and the SIS gives none. "+
				"The grade of a pre-enrolled student may be next year's, so the account is only created once they are active")
			continue
		}
		students = append(students, s)
	}
	return students, nil
}

// withGradYears returns the students with their graduation years filled in. If the
// school year is not known, it leaves out those for whom a template needs the year.
func (b *builder) withGradYears(in AccountInput, students []core.Student) ([]core.Student, error) {
	yearEnd := in.SchoolYearEnd
	if yearEnd == 0 {
		yearEnd, _ = SchoolYearEnd(in.Today, in.Settings)
	}
	usernameUses, err := usernamesUse(in.Settings, fieldGradYear)
	if err != nil {
		return nil, err
	}
	uses := func(t *tmpl.Template) bool { return t.Uses(fieldGradYear) }
	always := b.templates.OU.Uses(fieldGradYear) || slices.ContainsFunc(b.templates.Groups, uses)
	for _, t := range b.templates.Fields {
		always = always || uses(t)
	}

	known := make([]core.Student, 0, len(students))
	for _, s := range students {
		year, err := GraduationYear(s, yearEnd)
		if err != nil {
			hasUsername, hasEmail, needsAccount := b.saved[s.StudentNumber], false, false
			for _, target := range b.settings.Targets {
				needsAccount = needsAccount || len(b.linked[linkKey{target, s.StudentNumber}]) == 0
				for _, a := range b.linked[linkKey{target, s.StudentNumber}] {
					hasUsername = hasUsername || a.Username != ""
					hasEmail = hasEmail || a.Email != ""
				}
			}
			held := b.holdsAll(s.StudentNumber)
			if always && !held || usernameUses && !hasUsername || uses(b.templates.Email) && !hasEmail || b.password != nil && uses(b.password) && needsAccount {
				if !errors.Is(err, ErrSchoolYearUnknown) {
					return nil, fmt.Errorf("student number %q: %w", s.StudentNumber, err)
				}
				b.needSchoolYear++
				b.flag(s.StudentNumber, ReviewGradYearUnknown, "a graduation year is needed, and it is not certain which school year the grade is from. "+
					"Nothing is done for the student until the SIS has clearly moved to the new school year or the rollover window is over. "+
					"To go on sooner, add --school-year, map grad_year from the SIS, or use \"enrollwright account grad-year\"")
				continue
			}
		} else {
			s.GradYear = year
		}
		known = append(known, s)
	}
	return known, nil
}

// holdsAll reports whether every account of a student keeps what a rollover
// changes. That is not so if one is going to be created or turned on.
func (b *builder) holdsAll(number string) bool {
	if !b.hold || slices.ContainsFunc(b.settings.Targets, func(target config.Target) bool { return b.turnOn[linkKey{target, number}] }) {
		return false
	}
	has := func(target config.Target) bool { return len(b.linked[linkKey{target, number}]) > 0 }
	return !slices.ContainsFunc(b.settings.Targets, func(target config.Target) bool {
		switch target {
		// With both, a student may have an account in just one of them. Without,
		// the other one has no accounts.
		case config.TargetAD, config.TargetEntra:
			return !has(config.TargetAD) && !has(config.TargetEntra)
		}
		return !has(target)
	})
}

// account returns the student's account in a target. It returns false if there
// is none, and also if there are several.
func (b *builder) account(target config.Target, number string) (core.Account, bool) {
	accounts := b.linked[linkKey{target, number}]
	if len(accounts) != 1 {
		return core.Account{}, false
	}
	return accounts[0], true
}

func (b *builder) disable(number string) []core.DesiredAccount {
	var result []core.DesiredAccount
	for _, target := range b.settings.Targets {
		if a, ok := b.account(target, number); ok {
			want := core.DesiredAccount{
				Target: string(target), StudentNumber: number, Username: a.Username, Email: a.Email,
				Placement: a.Placement, Groups: slices.Clone(a.Groups),
			}
			if ou, ok := b.holding[target]; ok {
				want.Placement = ou
			}
			result = append(result, want)
		}
	}
	return result
}

// enable works out the accounts of a student who should have them. If they are not
// to be on, it returns only the missing ones.
func (b *builder) enable(s core.Student, username AssignedUsername, on bool) *draft {
	d := &draft{username: username, emails: map[string]bool{}}
	var emails []string
	for _, target := range b.settings.Targets {
		for _, a := range b.linked[linkKey{target, s.StudentNumber}] {
			d.hasAccount = true
			if a.Email != "" {
				d.emails[core.FoldCase(a.Email)] = true
				emails = append(emails, a.Email)
			}
		}
	}

	data := tmpl.Data{Student: s, Username: username.Username.Username}
	// New accounts copy the email the student already has.
	email := ""
	var problems []string
	if len(emails) > 0 {
		email = emails[0]
	} else {
		var err error
		if email, err = renderChecked(b.templates.Email, data, checkEmail); err != nil {
			problems = append(problems, "email: "+err.Error())
		}
	}
	shared, more, gradeProblems := b.render(data)
	problems = append(problems, more...)
	// A value that is held on every account needs no result yet.
	if !b.holdsAll(s.StudentNumber) {
		problems = append(problems, gradeProblems...)
	}
	if len(problems) > 0 {
		b.flag(s.StudentNumber, ReviewTemplateFailed, "%s", strings.Join(problems, "; "))
		d.held = true
		return d
	}

	passwordChecked, passwordWorks := false, true
	for _, target := range b.targetsFor(s.StudentNumber, d) {
		account, exists := b.account(target, s.StudentNumber)
		if !exists && len(b.linked[linkKey{target, s.StudentNumber}]) > 0 {
			d.held = true // two accounts; the plan reports them
			continue
		}
		if exists && !on {
			continue
		}
		if !exists && b.reviewGone(target, s.StudentNumber) {
			d.held = true
			continue
		}
		if !exists && b.password != nil && !passwordChecked {
			passwordChecked = true
			if _, err := InitialPassword(b.password, data, b.settings.Password.MinLength); err != nil {
				b.flag(s.StudentNumber, ReviewTemplateFailed, "password.initial: %v", err)
				passwordWorks = false
			}
		}
		if !exists && !passwordWorks {
			d.held = true
			continue
		}
		want := core.DesiredAccount{
			Target: string(target), StudentNumber: s.StudentNumber, Username: data.Username,
			Email: email, Enabled: on, Groups: slices.Clone(shared.groups), Fields: maps.Clone(shared.fields),
		}
		if exists && account.Email != "" {
			want.Email = account.Email
		}
		held := b.hold && exists && !b.turnOn[linkKey{target, s.StudentNumber}]
		if held {
			want.Groups = slices.DeleteFunc(want.Groups, func(name string) bool { return shared.gradeGroups[core.FoldCase(name)] })
			maps.DeleteFunc(want.Fields, func(name, _ string) bool {
				t := b.templates.Fields[name]
				return t != nil && dependsOnGrade(t.Uses)
			})
		}
		if held && dependsOnGrade(b.templates.OU.Uses) {
			want.Placement = account.Placement
		} else {
			var err error
			if want.Placement, err = Placement(target, shared.ous); err != nil {
				b.flag(s.StudentNumber, ReviewTemplateFailed, "placement.ou in %s: %v", target, err)
				d.held = true
				continue
			}
			if target == config.TargetEntra {
				// These names come from the settings or were checked above.
				want.Placement, _ = Placement(target, b.settings.EntraPlacement(shared.ous))
			}
		}
		if !b.canUseNames(d, want, exists, account.Email) {
			d.held = true
			continue
		}
		d.accounts = append(d.accounts, want)
	}
	return d
}

// reviewGone reports whether a student must not get a new account in a target,
// because an earlier one is gone.
func (b *builder) reviewGone(target config.Target, number string) bool {
	targets := []config.Target{target}
	if target == config.TargetAD {
		// With both, a student who had just an Entra account would now get one in AD.
		targets = append(targets, config.TargetEntra)
	}
	found := false
	for _, t := range targets {
		id, gone := b.gone[t][number]
		if !gone {
			continue
		}
		found = true
		what := "is gone"
		if b.exists[linkKey{t, id}] {
			what = "no longer has this student number"
		}
		b.flag(number, ReviewAccountDeleted,
			"the student's account %q in %s %s, so they get no new account yet. Restore the old one, or allow a new one with \"enrollwright account allow-new\"",
			id, t, what)
	}
	return found
}

// canUseNames reports whether the target would accept the username and email.
func (b *builder) canUseNames(d *draft, want core.DesiredAccount, exists bool, current string) bool {
	target, number := config.Target(want.Target), want.StudentNumber
	isOther := func(owner string) bool { return owner != number }
	if !exists && slices.ContainsFunc(b.names[nameKey{target, core.FoldCase(want.Username)}], isOther) {
		return false // AssignUsernames has reported it as username_in_use
	}
	if current != "" {
		return true // nothing changes
	}
	if len(d.emails) > 1 {
		b.flag(number, ReviewEmailsDisagree, "the student's accounts have different email addresses, so %s can't be given one", target)
		return false
	}
	owners := b.emails[nameKey{target, core.FoldCase(want.Email)}]
	if i := slices.IndexFunc(owners, isOther); i >= 0 {
		owner := "an account that is not linked to a student"
		if owners[i] != "" {
			owner = fmt.Sprintf("the account of student number %q", owners[i])
		}
		b.flag(number, ReviewEmailInUse, "the email address for student number %q is already on %s in %s", number, owner, target)
		return false
	}
	return true
}

// targetsFor returns the targets a student belongs in. That is every target,
// unless the district writes to both AD and Entra. AD syncs its accounts to
// Entra, so there a student gets a new account only in AD, and a student who
// has just an Entra account stays there.
func (b *builder) targetsFor(number string, d *draft) []config.Target {
	targets := b.settings.Targets
	if !slices.Contains(targets, config.TargetAD) || !slices.Contains(targets, config.TargetEntra) {
		return targets
	}
	inAD := len(b.linked[linkKey{config.TargetAD, number}]) > 0
	inEntra := b.linked[linkKey{config.TargetEntra, number}]
	synced := slices.ContainsFunc(inEntra, func(a core.Account) bool { return a.ReadOnly })

	skip := config.TargetEntra
	switch {
	case synced && !inAD:
		b.flag(number, ReviewAccountMayExist,
			"the student's account in entra is synced from AD, but no account in active_directory is linked to them")
		d.held = true
		skip = config.TargetAD
		targets = without(targets, config.TargetEntra)
	case len(inEntra) > 0 && !synced && !inAD:
		skip = config.TargetAD
	case len(inEntra) > 0 && !synced:
		return targets // they have both
	}
	return without(targets, skip)
}

func without(targets []config.Target, skip config.Target) []config.Target {
	return slices.DeleteFunc(slices.Clone(targets), func(t config.Target) bool { return t == skip })
}

// rendered holds what is the same in every target, apart from its spelling.
type rendered struct {
	ous    []string
	groups []string
	fields map[string]string
	// gradeGroups holds the groups, folded, that come only from templates that
	// depend on the grade.
	gradeGroups map[string]bool
}

// render also returns the problems, with those of templates that depend on the
// grade on their own.
func (b *builder) render(data tmpl.Data) (r rendered, problems, gradeProblems []string) {
	fail := func(key string, uses func(string) bool, err error) {
		list := &problems
		if dependsOnGrade(uses) {
			list = &gradeProblems
		}
		*list = append(*list, key+": "+err.Error())
	}

	// Classmates may see the directory, so a legal first name that differs from
	// the preferred one is left out.
	first := data.Student.First
	if strings.TrimSpace(data.Student.Preferred) != "" {
		first = data.Student.Preferred
	}
	r = rendered{
		fields: map[string]string{
			core.FieldFirstName:   first,
			core.FieldLastName:    data.Student.Last,
			core.FieldDisplayName: first + " " + data.Student.Last,
		},
		gradeGroups: map[string]bool{},
	}

	var err error
	if r.ous, err = b.templates.OU.Render(data); err != nil {
		fail("placement.ou", b.templates.OU.Uses, err)
	}
	seen := map[string]bool{}
	for i, t := range b.templates.Groups {
		name, err := renderChecked(t, data, checkText)
		if err != nil {
			fail(fmt.Sprintf("groups[%d]", i), t.Uses, err)
			continue
		}
		// An empty name means the student is not in this group.
		if key := core.FoldCase(name); name != "" {
			if !seen[key] {
				r.groups = append(r.groups, name)
			}
			r.gradeGroups[key] = dependsOnGrade(t.Uses) && (!seen[key] || r.gradeGroups[key])
			seen[key] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.templates.Fields)) {
		text, err := renderChecked(b.templates.Fields[name], data, checkText)
		if err != nil {
			fail("fields."+name, b.templates.Fields[name].Uses, err)
			continue
		}
		r.fields[name] = text
	}
	return r, problems, gradeProblems
}

// GroupNames returns every group name that the settings give for these students,
// sorted. Enrollwright may remove a student from these groups and no others. A
// name that can't be worked out for a student is left out.
//
// Pass every student ever imported, including those who have left the district.
// That is not enough on its own: once the last student in school 500 moves to
// another school, nothing gives the name of school 500's group any more. So keep
// the names from earlier runs too. SchoolYearEnd is as in AccountInput.
func GroupNames(settings *config.Settings, students []core.Student, saved []Username, today time.Time, schoolYearEnd int) ([]string, error) {
	return groupNames(settings, students, saved, today, schoolYearEnd, func(*tmpl.Template) bool { return true })
}

// HeldGroups returns the names in managed that no student may be removed from
// while the grades are held. These are all but the ones that come only from
// templates that don't depend on the grade. So it includes a name that no template
// gives any more, because it can be last year's. The rest is as in GroupNames.
func HeldGroups(settings *config.Settings, students []core.Student, saved []Username, today time.Time, schoolYearEnd int, managed []string) ([]string, error) {
	free := map[string]bool{}
	for _, held := range []bool{false, true} {
		names, err := groupNames(settings, students, saved, today, schoolYearEnd,
			func(t *tmpl.Template) bool { return dependsOnGrade(t.Uses) == held })
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			free[core.FoldCase(name)] = !held
		}
	}
	return slices.DeleteFunc(slices.Clone(managed), func(name string) bool { return free[core.FoldCase(name)] }), nil
}

func groupNames(settings *config.Settings, students []core.Student, saved []Username, today time.Time, schoolYearEnd int, include func(*tmpl.Template) bool) ([]string, error) {
	templates, err := ParseTemplates(settings)
	if err != nil {
		return nil, fmt.Errorf("work out group names: %w", err)
	}
	if schoolYearEnd == 0 {
		schoolYearEnd, _ = SchoolYearEnd(today, settings)
	}
	usernames := make(map[string]string, len(saved))
	for _, u := range saved {
		usernames[u.StudentNumber] = u.Username
	}
	names := map[string]bool{}
	for _, s := range students {
		// Without a year, only the templates that need it give no name.
		s.GradYear, _ = GraduationYear(s, schoolYearEnd)
		data := tmpl.Data{Student: s, Username: usernames[s.StudentNumber]}
		for _, t := range templates.Groups {
			if !include(t) {
				continue
			}
			if name, err := renderChecked(t, data, checkText); err == nil && name != "" {
				names[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

// renderChecked renders a template and returns the result only if check accepts
// it.
func renderChecked(t *tmpl.Template, data tmpl.Data, check func(string) error) (string, error) {
	s, err := t.Render(data)
	if err != nil {
		return "", err
	}
	if err := check(s); err != nil {
		return "", err
	}
	return s, nil
}

func checkText(s string) error {
	if strings.ContainsFunc(s, unicode.IsControl) {
		return errors.New("the result has a control character in it")
	}
	if strings.TrimSpace(s) != s {
		return errors.New("the result starts or ends with a space")
	}
	return nil
}

// Google allows no other characters before the @.
var allowedEmail = regexp.MustCompile(`^[A-Za-z0-9_'-]+(\.[A-Za-z0-9_'-]+)*@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

func checkEmail(email string) error {
	if local, _, _ := strings.Cut(email, "@"); !allowedEmail.MatchString(email) || len(local) > 64 || len(email) > 254 {
		return errors.New("the result is not an email address that every target accepts")
	}
	return nil
}

// holdSharedEmails holds back students who would get the same email address. A
// student who already has the address on an account keeps it.
func (b *builder) holdSharedEmails(drafts []*draft) {
	users := map[string][]*draft{}
	for _, d := range drafts {
		if d.held && !d.hasAccount {
			continue
		}
		seen := map[string]bool{}
		for _, a := range d.accounts {
			if key := core.FoldCase(a.Email); !seen[key] {
				seen[key] = true
				users[key] = append(users[key], d)
			}
		}
	}
	for _, email := range slices.Sorted(maps.Keys(users)) {
		sharing := users[email]
		if len(sharing) < 2 {
			continue
		}
		for i, d := range sharing {
			// Naming everyone would get very long if a template gives the
			// whole district one address.
			other, others := sharing[0], ""
			if i == 0 {
				other = sharing[1]
			}
			if n := len(sharing) - 2; n > 0 {
				others = fmt.Sprintf(", and so do %d more", n)
			}
			b.flag(d.username.StudentNumber, ReviewEmailInUse, "student numbers %q and %q get the same email address%s",
				d.username.StudentNumber, other.username.StudentNumber, others)
			if !d.emails[email] {
				d.held = true
				d.accounts = slices.DeleteFunc(d.accounts, func(a core.DesiredAccount) bool { return core.FoldCase(a.Email) == email })
			}
		}
	}
}
