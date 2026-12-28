// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"errors"
	"fmt"
	"strings"
)

// Rejection is the error for an export that was refused. Nothing was saved, and
// the file is still where it was.
type Rejection struct {
	Problems []Problem // at least one

	// NoExport means there was nothing to import, not that something is wrong
	// with an export.
	NoExport bool
}

// Problem is one reason for refusing an export, or a warning about one that was
// accepted. It never holds the contents of a cell.
type Problem struct {
	File    string // set only if the export has several files
	Row     int    // as a spreadsheet counts, so the header is 1; zero for the whole file
	Column  string // the header as written in the settings; empty for the whole row
	Message string
}

// String returns the problem as "users.csv, row 5, column grades: message",
// without the parts that are not set.
func (p Problem) String() string {
	var place []string
	if p.File != "" {
		place = append(place, p.File)
	}
	if p.Row != 0 {
		place = append(place, fmt.Sprintf("row %d", p.Row))
		if p.Column != "" {
			place = append(place, "column "+p.Column)
		}
	}
	if place == nil {
		return p.Message
	}
	return strings.Join(place, ", ") + ": " + p.Message
}

// maxShown keeps a wrong mapping from printing a line for every student.
const maxShown = 20

// Error lists the problems, one on each line.
func (r *Rejection) Error() string {
	return "the export was rejected and nothing was imported" + List(r.Problems)
}

// List puts each problem on a line of its own, after a line break. It leaves
// out all but the first few.
func List(problems []Problem) string {
	var b strings.Builder
	for i, p := range problems {
		if i == maxShown {
			fmt.Fprintf(&b, "\n  and %d more", len(problems)-maxShown)
			break
		}
		b.WriteString("\n  " + p.String())
	}
	return b.String()
}

func reject(format string, args ...any) error {
	return &Rejection{Problems: []Problem{{Message: fmt.Sprintf(format, args...)}}}
}

func noExport(format string, args ...any) error {
	return &Rejection{Problems: []Problem{{Message: fmt.Sprintf(format, args...)}}, NoExport: true}
}

// inFile says which file the problems in a rejection are about.
func inFile(name string, err error) error {
	if r, ok := errors.AsType[*Rejection](err); ok {
		for i := range r.Problems {
			r.Problems[i].File = name
		}
	}
	return err
}
