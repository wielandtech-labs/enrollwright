// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"fmt"
	"strings"
)

// Rejection is the error for an export that was refused. Nothing was saved, and
// the file is still where it was.
type Rejection struct {
	Problems []Problem // at least one
}

// Problem is one reason for refusing an export. It never holds the contents of
// a cell.
type Problem struct {
	Row     int    // as a spreadsheet counts, so the header is 1; zero for the whole file
	Column  string // the header as written in the settings; empty for the whole row
	Message string
}

// String returns the problem as "row 5, column Grade: message".
func (p Problem) String() string {
	switch {
	case p.Row == 0:
		return p.Message
	case p.Column == "":
		return fmt.Sprintf("row %d: %s", p.Row, p.Message)
	default:
		return fmt.Sprintf("row %d, column %s: %s", p.Row, p.Column, p.Message)
	}
}

// maxShown keeps a wrong mapping from printing a line for every student.
const maxShown = 20

// Error lists the problems, one on each line.
func (r *Rejection) Error() string {
	var b strings.Builder
	b.WriteString("the export was rejected and nothing was imported")
	for i, p := range r.Problems {
		if i == maxShown {
			fmt.Fprintf(&b, "\n  and %d more", len(r.Problems)-maxShown)
			break
		}
		b.WriteString("\n  " + p.String())
	}
	return b.String()
}

func reject(format string, args ...any) error {
	return &Rejection{Problems: []Problem{{Message: fmt.Sprintf(format, args...)}}}
}
