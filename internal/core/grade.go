// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"errors"
	"strconv"
)

// Grade is a school grade: PK, K or 1 to 12. The zero value means the grade is
// not set. The number inside is private, so that code can't mistake it for the
// grade itself or for an SIS code; use ParseGrade to make one.
type Grade struct {
	rank int // 0 is not set, 1 is PK, 2 is K, 3 is grade 1, 14 is grade 12
}

const (
	rankPK = 1
	rankK  = 2
	rank12 = rankK + 12
)

var (
	errUnknownGrade = errors.New("unknown grade: use PK, K, KG, 0 or 1 to 12")
	errGradeNotSet  = errors.New("grade is not set")
)

// ParseGrade reads PK, K, KG, 0 (kindergarten), and 1 to 12 with or without a
// leading zero. It rejects everything else, including other letter case and
// surrounding spaces. The error does not repeat the input, which may be a cell
// from a student record.
func ParseGrade(s string) (Grade, error) {
	switch s {
	case "PK":
		return Grade{rankPK}, nil
	case "K", "KG", "0":
		return Grade{rankK}, nil
	}
	for n := 1; n <= 12; n++ {
		plain := strconv.Itoa(n)
		if s == plain || (n < 10 && s == "0"+plain) {
			return Grade{rankK + n}, nil
		}
	}
	return Grade{}, errUnknownGrade
}

// Valid reports whether the grade is set.
func (g Grade) Valid() bool {
	return g.rank >= rankPK && g.rank <= rank12
}

// String returns PK, K, or 1 to 12 without a leading zero. It returns an empty
// string if the grade is not set.
func (g Grade) String() string {
	switch {
	case !g.Valid():
		return ""
	case g.rank == rankPK:
		return "PK"
	case g.rank == rankK:
		return "K"
	default:
		return strconv.Itoa(g.rank - rankK)
	}
}

// Next returns the grade that follows. It returns false after grade 12, and
// for a grade that is not set.
func (g Grade) Next() (Grade, bool) {
	if !g.Valid() || g.rank == rank12 {
		return Grade{}, false
	}
	return Grade{g.rank + 1}, true
}

// Compare returns a negative number if g is below other, zero if they are the
// same, and a positive number if g is above other. A grade that is not set
// sorts first.
func (g Grade) Compare(other Grade) int {
	return g.rank - other.rank
}

// MarshalText writes the grade as String does. It fails if the grade is not
// set, so that a missing grade is never saved as if it were a real one.
func (g Grade) MarshalText() ([]byte, error) {
	if !g.Valid() {
		return nil, errGradeNotSet
	}
	return []byte(g.String()), nil
}

// UnmarshalText reads the same spellings as ParseGrade.
func (g *Grade) UnmarshalText(text []byte) error {
	parsed, err := ParseGrade(string(text))
	if err != nil {
		return err
	}
	*g = parsed
	return nil
}

// GradYear works out the year a student finishes grade 12. schoolYearEnd is the
// calendar year in which the current school year ends, such as 2027.
//
// PK counts as one year before K. A student who spends two years in PK gets a
// year that is one too early during the first of them.
func GradYear(g Grade, schoolYearEnd int) (int, error) {
	if !g.Valid() {
		return 0, errGradeNotSet
	}
	if schoolYearEnd < 1000 || schoolYearEnd > 9999 {
		return 0, errors.New("the school year's end must be a four-digit year")
	}
	return schoolYearEnd + rank12 - g.rank, nil
}
