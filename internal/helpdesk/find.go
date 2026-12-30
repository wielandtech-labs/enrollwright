// SPDX-License-Identifier: AGPL-3.0-or-later

package helpdesk

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Scope is the students that someone may find. Its zero value is nobody.
type Scope struct {
	All     bool     // every school
	Schools []string // the codes of the schools, if not All
}

// Any reports whether the scope has any school.
func (s Scope) Any() bool { return s.All || len(s.Schools) > 0 }

// Covers reports whether students of the school are in the scope.
func (s Scope) Covers(school string) bool { return s.All || slices.Contains(s.Schools, school) }

var (
	// ErrNotFound means that no student has the number.
	ErrNotFound = errors.New("no student has this number")
	// ErrOtherSchool means that the student is in a school outside the scope. Tell
	// the person the same as for ErrNotFound.
	ErrOtherSchool = errors.New("the student is in another school")
)

// maxFound is how many students a search returns.
const maxFound = 25

// Search returns the students in the scope that fit the text, sorted by name. It
// can be a whole student number, a whole username or the beginnings of names, in
// any order. More says that there are others.
func Search(ctx context.Context, view *store.View, scope Scope, text string) (found []core.Student, more bool, err error) {
	text = strings.TrimSpace(text)
	words := nameWords(text)
	if text == "" || !scope.Any() {
		return nil, false, nil
	}
	reserved, err := view.ReservedUsernames(ctx)
	if err != nil {
		return nil, false, err
	}
	owner := "" // of the username
	for _, r := range reserved {
		if core.FoldCase(r.Username) == core.FoldCase(text) {
			owner = r.StudentNumber
		}
	}
	students, err := view.Students(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, s := range students {
		if scope.Covers(s.School) && (s.StudentNumber == text || s.StudentNumber == owner || hasNames(s.Student, words)) {
			found = append(found, s.Student)
		}
	}
	slices.SortFunc(found, func(a, b core.Student) int {
		return cmp.Or(strings.Compare(plain(a.Last), plain(b.Last)), strings.Compare(plain(a.First), plain(b.First)),
			strings.Compare(a.StudentNumber, b.StudentNumber))
	})
	if len(found) > maxFound {
		return found[:maxFound], true, nil
	}
	return found, false, nil
}

// Find returns one student. It fails with ErrNotFound or ErrOtherSchool.
func Find(ctx context.Context, view *store.View, scope Scope, number string) (core.Student, error) {
	students, err := view.Students(ctx)
	if err != nil {
		return core.Student{}, err
	}
	for _, s := range students {
		if s.StudentNumber != number {
			continue
		}
		if !scope.Covers(s.School) {
			return core.Student{}, ErrOtherSchool
		}
		return s.Student, nil
	}
	return core.Student{}, ErrNotFound
}

// hasNames reports whether each word begins one of the student's names.
func hasNames(s core.Student, words []string) bool {
	var names []string
	for _, name := range []string{s.First, s.Middle, s.Last, s.Preferred} {
		parts := nameWords(name)
		names = append(append(names, parts...), strings.Join(parts, "")) // obrien finds O'Brien
	}
	for _, word := range words {
		if !slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, word) }) {
			return false
		}
	}
	return len(words) > 0
}

func nameWords(text string) []string {
	return strings.FieldsFunc(plain(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// plain removes accents and differences between uppercase and lowercase.
func plain(text string) string {
	return core.FoldCase(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(text)))
}
