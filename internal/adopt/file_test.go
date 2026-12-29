// SPDX-License-Identifier: AGPL-3.0-or-later

package adopt

import (
	"encoding/csv"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// sample is a scan with two proposals, a conflict and an account that fits nobody.
// Its values are those that spreadsheets like to change.
func sample(t *testing.T) (string, store.AdoptScan) {
	t.Helper()
	rows := [][]string{
		{ResultProposed, "google", "email", "001001", "José Núñez", "9", "300", "active", "31e5", "31e5@example.org", "=José", "/Students/1-2", "true", "", "g-1"},
		{ResultProposed, "google", "username", "001002", "Mei Li", "K", "100", "active", "'x", "x@example.org", "-Mei; Li, \"M\"", "/Students", "false", "", "g-2"},
		{ResultConflict, "entra", "name", "001003", "Ana Li", "8", "200", "inactive", "ana", "ana@example.org", "Ana Li", "/Students", "true", "only the name fits", "00e1"},
		{ResultNone, "entra", "", "", "", "", "", "", "@test", "", "", "/Students", "true", "", "00e2"},
	}
	scan := store.AdoptScan{ID: 7}
	for i, values := range rows {
		scan.Rows = append(scan.Rows, store.AdoptRow{
			Position: int64(i + 1), Target: values[1], TargetID: values[len(values)-1], StudentNumber: values[3], Result: values[0], Cells: hash(values...),
		})
	}
	data, err := writeFile(scan.ID, rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), scan
}

func parse(t *testing.T, text string) [][]string {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, mark))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func format(t *testing.T, records [][]string, separator rune) string {
	t.Helper()
	var b strings.Builder
	w := csv.NewWriter(&b)
	w.Comma = separator
	if err := w.WriteAll(records); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// edited returns the sample after a change to its records. Record 0 has the names
// of the columns.
func edited(t *testing.T, change func([][]string) [][]string) (string, store.AdoptScan) {
	t.Helper()
	text, scan := sample(t)
	return format(t, change(parse(t, text)), ','), scan
}

func wantDecisions(t *testing.T, d *Decisions, err error, undecided int, want ...string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range d.list {
		got = append(got, item.TargetID+" "+strconv.FormatBool(item.yes))
	}
	if !slices.Equal(got, want) || d.undecided != undecided {
		t.Errorf("got %q and %d undecided, want %q and %d", got, d.undecided, want, undecided)
	}
}

func TestFileComesBackAsItWas(t *testing.T) {
	text, scan := sample(t)
	d, err := Read([]byte(text), scan)
	wantDecisions(t, d, err, 3)

	records := parse(t, text)
	for _, value := range []string{"'001001", "'31e5", "'=José", "''x", "'@test", "'-Mei; Li, \"M\"", "'true"} {
		if !slices.ContainsFunc(records, func(r []string) bool { return slices.Contains(r, value) }) {
			t.Errorf("a spreadsheet could change %s", value)
		}
	}
	records[1][0], records[2][0], records[3][0] = "yes", " No ", "no"
	want := []string{"g-1 true", "g-2 false", "00e1 false"}

	d, err = Read([]byte(format(t, records, ',')), scan)
	wantDecisions(t, d, err, 0, want...)
	for name, separator := range map[string]rune{"semicolons": ';', "tabs": '\t'} {
		t.Run(name, func(t *testing.T) {
			d, err := Read([]byte(format(t, records, separator)), scan)
			wantDecisions(t, d, err, 0, want...)
		})
	}
	old, err := charmap.Windows1252.NewEncoder().String(format(t, records, ';'))
	if err != nil {
		t.Fatal(err)
	}
	d, err = Read([]byte(old), scan)
	wantDecisions(t, d, err, 0, want...)

	// A spreadsheet can hide the apostrophe, sort whole rows and add empty ones.
	for _, r := range records[1:] {
		for i := range r {
			if r[i] != "''x" {
				r[i] = strings.TrimPrefix(r[i], "'")
			}
		}
	}
	slices.Reverse(records[1:])
	records = append(records, make([]string, len(columns)))
	d, err = Read([]byte(format(t, records, ',')), scan)
	wantDecisions(t, d, err, 0, want...)

	// Rows and columns can be moved, and rows can be left out.
	for i, r := range records {
		records[i] = append(slices.Clone(r[1:]), r[0])
	}
	d, err = Read([]byte(format(t, slices.Delete(records, 2, 4), ',')), scan)
	wantDecisions(t, d, err, 2, "g-1 true")
}

// Every column is changed in turn, also in rows that nobody decided about.
func TestEditedRows(t *testing.T) {
	for column, name := range columns[1:] {
		for row := 1; row <= 4; row++ {
			text, scan := edited(t, func(r [][]string) [][]string {
				r[1][0] = "yes"
				r[row][column+1] += "9"
				return r
			})
			d, err := Read([]byte(text), scan)
			if _, ok := errors.AsType[FileError](err); !ok || d != nil {
				t.Errorf("column %s in row %d: got %v", name, row+1, err)
			}
		}
	}
}

func TestRejectedFiles(t *testing.T) {
	set := func(row, column int, value string) func([][]string) [][]string {
		return func(r [][]string) [][]string {
			r[row][column] = value
			return r
		}
	}
	number := slices.Index(columns, "student_number")
	for name, tc := range map[string]struct {
		change func([][]string) [][]string
		want   string
	}{
		"zeros lost": {set(1, number, "1001"), "row 2: something other than the accept column was changed"},
		"another student": {func(r [][]string) [][]string {
			r[1][number], r[2][number] = r[2][number], r[1][number]
			return r
		}, "row 3: something other"},
		"one column sorted alone": {func(r [][]string) [][]string {
			last := len(columns) - 1
			r[1][last], r[2][last], r[3][last], r[4][last] = r[4][last], r[3][last], r[2][last], r[1][last]
			return r
		}, "row 2: something other"},
		"a row added":           {func(r [][]string) [][]string { return append(r, []string{"yes", "7", "5"}) }, "row 6: the scan did not write it"},
		"a row without numbers": {set(1, 2, ""), "row 2: the scan did not write it"},
		"a row twice":           {func(r [][]string) [][]string { return append(r, slices.Clone(r[1])) }, "row 6: it is the same as row 2"},
		"an older scan":         {set(1, 1, "6"), "it is from scan 6, but the last scan is number 7"},
		"another word":          {set(1, 0, "maybe"), "row 2: accept must be yes, no or empty"},
		"yes to a conflict":     {set(3, 0, "yes"), "row 4: a conflict can't be accepted"},
		"yes without a student": {set(4, 0, "yes"), "row 5: no student fits"},
		"no without a student":  {set(4, 0, "no"), "row 5: no student fits"},
		"a column renamed":      {set(0, 3, "x"), "the column result is missing"},
		"a column twice":        {func(r [][]string) [][]string { r[0] = append(r[0], "accept"); return r }, "column 19"},
		"a row that is cut off": {func(r [][]string) [][]string { r[1] = []string{"yes"}; return r }, "row 2: the scan did not write it"},
	} {
		t.Run(name, func(t *testing.T) {
			text, scan := edited(t, tc.change)
			d, err := Read([]byte(text), scan)
			if _, ok := errors.AsType[FileError](err); !ok || d != nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			// It can be sent to someone for help, so it must not show who it is about.
			if err != nil && (strings.Contains(err.Error(), "Mei") || strings.Contains(err.Error(), "example.org")) {
				t.Errorf("the error has a name: %v", err)
			}
		})
	}
	_, scan := sample(t)
	for _, text := range []string{"", mark, "accept", "a,\"b\nc", "\x00\xff\xfe"} {
		if _, err := Read([]byte(text), scan); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add("accept,scan,row\nyes,7,1\n")
	f.Fuzz(func(t *testing.T, text string) {
		_, scan := sample(t)
		d, err := Read([]byte(text), scan)
		if (d == nil) == (err == nil) {
			t.Errorf("got %v and %v", d, err)
		}
	})
}
