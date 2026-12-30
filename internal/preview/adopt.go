// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"
	"errors"
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// NumberReader is implemented by a Reader that can find the student number in
// another place than its own, which adopt.student_number_from names.
type NumberReader interface {
	// OtherNumbers returns what the last List found there, by target ID. Accounts
	// without a value are left out.
	OtherNumbers() map[string]string
}

// MatchInput is what FindMatches needs.
type MatchInput struct {
	Settings *config.Settings
	Students *store.View
	// Existing holds the targets to search, as they are now, and Names what each
	// connector calls its target.
	Existing map[config.Target]plan.Existing
	Names    map[config.Target]string
	// SchoolYearEnd is the year the last import's school year ends in, or zero if
	// it isn't known.
	SchoolYearEnd int
}

// Matches holds the accounts that may belong to a student who has none in the same
// target.
type Matches struct {
	List     []rules.Match
	Students map[string]core.Student // everyone ever imported, by student number
	// YearProblem is rules.ErrSchoolYearUnknown if some usernames or emails could
	// not be worked out without the school year. Matches may then be missing.
	YearProblem error
}

// Undecided says for each student, by number, which account may be theirs, in the
// form that guard.Input needs.
func (m *Matches) Undecided() map[string]string {
	undecided := map[string]string{}
	for _, match := range m.List {
		if undecided[match.StudentNumber] == "" {
			undecided[match.StudentNumber] = fmt.Sprintf("an account in %s may be theirs, going by %s. "+
				"Run \"enrollwright adopt scan\" to decide", match.Target, signText[match.Sign])
		}
	}
	return undecided
}

var signText = map[rules.Sign]string{
	rules.SignNumber: "the student number", rules.SignEmail: "the email", rules.SignUsername: "the username", rules.SignName: "the name",
}

// FindMatches compares the accounts that aren't linked with the students.
func FindMatches(ctx context.Context, in MatchInput) (*Matches, error) {
	saved, err := in.Students.Students(ctx)
	if err != nil {
		return nil, err
	}
	reservations, err := in.Students.ReservedUsernames(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := KeepGradYears(ctx, in.Students, saved, in.SchoolYearEnd, false); err != nil {
		return nil, err
	}
	rejections, err := in.Students.AdoptRejections(ctx)
	if err != nil {
		return nil, err
	}
	needsYear, err := rules.NamesNeedGradYear(in.Settings)
	if err != nil {
		return nil, err
	}

	m := &Matches{Students: make(map[string]core.Student, len(saved))}
	match := rules.MatchInput{
		Settings: in.Settings, Accounts: map[config.Target][]core.Account{},
		Numbers: map[config.Target]map[string]string{}, Rejected: map[rules.Pair]bool{},
	}
	var last int64 // the latest import
	for _, s := range saved {
		last = max(last, s.LastImportID)
	}
	years := map[int64]int{last: in.SchoolYearEnd}
	for _, s := range saved {
		// The grade of a student who is no longer in the export is from an earlier
		// school year.
		year, ok := years[s.LastImportID]
		if !ok {
			imported, err := in.Students.Import(ctx, s.LastImportID)
			if err != nil {
				return nil, err
			}
			year, _ = rules.SchoolYearEnd(imported.ImportedAt, in.Settings)
			years[s.LastImportID] = year
		}
		s.GradYear, err = rules.GraduationYear(s.Student, year)
		if needsYear && errors.Is(err, rules.ErrSchoolYearUnknown) && s.LastImportID == last {
			m.YearProblem = err
		}
		m.Students[s.StudentNumber] = s.Student
		match.Students = append(match.Students, s.Student)
	}
	for _, r := range reservations {
		match.Saved = append(match.Saved, rules.Username{StudentNumber: r.StudentNumber, Username: r.Username, First: r.First, Last: r.Last})
	}
	targets := map[string]config.Target{}
	for target, e := range in.Existing {
		targets[in.Names[target]] = target
		match.Accounts[target], match.Numbers[target] = e.Accounts, e.OtherNumbers
	}
	for _, r := range rejections {
		if target, ok := targets[r.Connector]; ok {
			match.Rejected[rules.Pair{Target: target, TargetID: r.TargetID, StudentNumber: r.StudentNumber}] = true
		}
	}
	if m.List, err = rules.MatchAccounts(match); err != nil {
		return nil, err
	}
	return m, nil
}

// Scanned returns the targets that a finished scan has read, going by the names
// that the connectors have now.
func Scanned(ctx context.Context, view *store.View, names map[config.Target]string) (map[config.Target]bool, error) {
	connectors, err := view.ScannedConnectors(ctx)
	if err != nil {
		return nil, err
	}
	scanned := map[config.Target]bool{}
	for target, name := range names {
		scanned[target] = connectors[name]
	}
	return scanned, nil
}
