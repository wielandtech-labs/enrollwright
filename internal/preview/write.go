// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
)

const (
	missingReason = "The student was active, but is not in the last import."
	heldReason    = "The change waits for the yearly rollover."
)

// WriteJSON writes the whole report.
func (r Report) WriteJSON(w io.Writer) error {
	out := json.NewEncoder(w)
	out.SetIndent("", "  ")
	out.SetEscapeHTML(false)
	return out.Encode(r)
}

// WriteCSV writes a line for each change, limit, review item, and waiting or
// missing student, and for each kind of change that waits for the rollover, for a spreadsheet. The first column says which of these it is.
func (r Report) WriteCSV(w io.Writer) error {
	out := csv.NewWriter(w)
	write := func(record, target string, s Student, kind, details, reason string) error {
		cells := []string{record, target, s.School, s.Number, s.Name, kind, details, reason}
		if r.NamesHidden {
			cells = slices.Delete(cells, 4, 5)
		}
		for i, cell := range cells {
			cells[i] = CSVCell(cell)
		}
		return out.Write(cells)
	}
	if err := write("record", "target", Student{Number: "student_number", Name: "student_name", School: "school"}, "type", "details", "reason"); err != nil {
		return err
	}
	for _, c := range r.Changes {
		if err := write("change", c.Target, c.Student, string(c.Kind), c.Details(), c.Reason); err != nil {
			return err
		}
	}
	for _, l := range r.Limits {
		if err := write("limit", l.Target, Student{}, string(l.Kind), "", l.Detail); err != nil {
			return err
		}
	}
	for _, v := range r.Review {
		if err := write("review", "", v.Student, string(v.Kind), "", v.Detail); err != nil {
			return err
		}
	}
	for _, v := range r.Waiting {
		if err := write("waiting", "", v.Student, string(core.ChangeDisable), v.when(), v.Reason); err != nil {
			return err
		}
	}
	for _, c := range r.Rollover.Held {
		if err := write("held", c.Target, Student{School: c.School}, string(c.Kind), fmt.Sprintf("changes: %d", c.Count), heldReason); err != nil {
			return err
		}
	}
	for _, s := range r.Missing {
		if err := write("missing", "", s.Student, "", s.count(), missingReason); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

// CSVCell returns a value that a spreadsheet won't run as a formula.
func CSVCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r\n", rune(value[0])) {
		return "'" + value
	}
	return value
}

// Details says what a change sets, such as "enabled: true -> false". A hidden
// value leaves only the name of what is set.
func (c ChangeReport) Details() string {
	parts := make([]string, len(c.Fields))
	for i, key := range c.Fields {
		before, hadBefore := c.Before[key]
		after, hasAfter := c.After[key]
		part := strings.TrimPrefix(key, core.FieldKey(""))
		switch {
		case hadBefore && hasAfter:
			part += ": " + orBlank(before) + " -> " + orBlank(after)
		case hadBefore:
			part += ": was " + orBlank(before)
		case hasAfter:
			part += ": " + orBlank(after)
		}
		parts[i] = part
	}
	return strings.Join(parts, "; ")
}

func orBlank(value string) string {
	if value == "" {
		return "(blank)"
	}
	return value
}

func (m MissReport) count() string { return fmt.Sprintf("missed imports: %d", m.Imports) }

func (w WaitReport) when() string {
	if w.Due == "" {
		return "no exit date to count from"
	}
	return "due " + w.Due
}

// WriteText writes the summary for a person at a terminal. Details adds a line
// for each change, review item, and waiting or missing student.
func (r Report) WriteText(w io.Writer, details bool) error {
	closing := "There is nothing to change."
	switch r.Status {
	case StatusNoChanges:
	case StatusReady:
		closing = fmt.Sprintf("%d changes are ready. This was only a preview, so no account was changed.", len(r.Changes))
	case StatusNeedsApproval:
		closing = fmt.Sprintf("%d changes would need a person's approval. This was only a preview, so no account was changed.", len(r.Changes))
	}
	return r.WriteSummary(w, details, closing)
}

// WriteSummary is like WriteText, but ends with another text.
func (r Report) WriteSummary(w io.Writer, details bool, closing string) error {
	var b strings.Builder
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }

	if len(r.Changes) > 0 {
		title := "Changes by target and school:"
		if slices.ContainsFunc(r.Summary, func(c Count) bool { return c.Grade != "" }) {
			title = "Changes by target, school and grade:"
		}
		line("%s", title)
		b.WriteString(r.summaryTable())
	}
	if len(r.Review) > 0 {
		line("\nFor a person to look at (nothing is done about these):")
		var order []string
		counts := map[string]int{}
		for _, v := range r.Review {
			if counts[string(v.Kind)]++; counts[string(v.Kind)] == 1 {
				order = append(order, string(v.Kind))
			}
		}
		slices.Sort(order)
		t := newTable(&b)
		for _, kind := range order {
			t.row("  "+kind, strconv.Itoa(counts[kind]))
		}
		t.flush()
		for _, v := range r.Review {
			if v.Kind == guard.ReviewScanNeeded { // it holds up everything else
				line("\n%s.", v.Detail)
			}
		}
	}
	if n := len(r.Waiting); n > 0 {
		line("\nStudents whose accounts are due to be disabled later: %d", n)
	}
	if len(r.Missing) > 0 {
		line("\nActive students who are not in the last import: %d. Their accounts stay as they are for now.", len(r.Missing))
	}
	if held := r.Rollover.Text(); held != "" {
		line("\n%s", strings.TrimSuffix(held, "\n"))
	}

	if details {
		r.writeDetails(&b)
	}

	line("")
	for _, l := range r.Limits {
		line("Over a limit: %s.", l.Detail)
	}
	line("%s", closing)
	_, err := io.WriteString(w, strings.TrimPrefix(b.String(), "\n"))
	return err
}

// Text says what waits for the rollover. It is empty if nothing does.
func (r RolloverReport) Text() string {
	if r.HeldProblem != "" {
		return r.HeldProblem + "\n"
	}
	if len(r.Held) == 0 {
		return ""
	}
	total := 0
	for _, c := range r.Held {
		total += c.Count
	}
	return fmt.Sprintf("Waiting for the rollover of %d (%s), and not made now: %d changes.\n%s", r.Year, r.State, total, countTable(r.Held))
}

func (r Report) summaryTable() string { return countTable(r.Summary) }

func countTable(counts []Count) string {
	header, rows := CountTable(counts)
	var b strings.Builder
	t := newTable(&b)
	for i := range header {
		header[i] = strings.ToUpper(header[i])
	}
	t.row(header...)
	for _, row := range rows {
		t.row(row...)
	}
	t.flush()
	return b.String()
}

// CountTable has a row for each target and school, and for each grade if the counts
// have any. After these columns, there is one for each kind of change, with that kind
// in the header. An empty cell means none. The counts must be sorted.
func CountTable(counts []Count) (header []string, rows [][]string) {
	var used []core.ChangeKind
	for _, kind := range kinds {
		if slices.ContainsFunc(counts, func(c Count) bool { return c.Kind == kind }) {
			used = append(used, kind)
		}
	}
	header = []string{"target", "school"}
	byGrade := slices.ContainsFunc(counts, func(c Count) bool { return c.Grade != "" })
	if byGrade {
		header = append(header, "grade")
	}
	columns := len(header)
	for _, kind := range used {
		header = append(header, string(kind))
	}
	same := func(x, y Count) bool { return x.Target == y.Target && x.School == y.School && x.Grade == y.Grade }
	// They are sorted, so the counts of one line are together.
	for i := 0; i < len(counts); {
		first := counts[i]
		cells := make([]string, columns+len(used))
		cells[0], cells[1] = first.Target, first.School
		if byGrade {
			cells[2] = first.Grade
		}
		for ; i < len(counts) && same(counts[i], first); i++ {
			cells[columns+slices.Index(used, counts[i].Kind)] = strconv.Itoa(counts[i].Count)
		}
		rows = append(rows, cells)
	}
	return header, rows
}

func (r Report) writeDetails(b *strings.Builder) {
	// Without names, the column is left out.
	who := func(number, name string) []string {
		if r.NamesHidden {
			return []string{number}
		}
		return []string{number, name}
	}
	section := func(title string, header []string) table {
		b.WriteString("\n" + title + ":\n")
		t := newTable(b)
		t.row(header...)
		return t
	}
	if len(r.Changes) > 0 {
		t := section("Changes, in order", append(who("STUDENT", "NAME"), "TARGET", "CHANGE", "DETAILS", "REASON"))
		for _, c := range r.Changes {
			t.row(append(who(c.Number, c.Name), c.Target, string(c.Kind), c.Details(), c.Reason)...)
		}
		t.flush()
	}
	if len(r.Review) > 0 {
		t := section("For a person to look at", append(who("STUDENT", "NAME"), "KIND", "DETAILS"))
		for _, v := range r.Review {
			t.row(append(who(v.Number, v.Name), string(v.Kind), v.Detail)...)
		}
		t.flush()
	}
	if len(r.Waiting) > 0 {
		t := section("To be disabled later", append(who("STUDENT", "NAME"), "WHEN", "REASON"))
		for _, v := range r.Waiting {
			t.row(append(who(v.Number, v.Name), v.when(), v.Reason)...)
		}
		t.flush()
	}
	if len(r.Missing) > 0 {
		t := section("Not in the last import", append(who("STUDENT", "NAME"), "SCHOOL", "MISSED IMPORTS"))
		for _, s := range r.Missing {
			t.row(append(who(s.Number, s.Name), s.School, strconv.Itoa(s.Imports))...)
		}
		t.flush()
	}
}

// Table lines up rows for a terminal. The first is the header.
func Table(rows [][]string) string {
	var b strings.Builder
	t := newTable(&b)
	for _, row := range rows {
		t.row(slices.Clone(row)...)
	}
	t.flush()
	return b.String()
}

type table struct{ tab *tabwriter.Writer }

func newTable(b *strings.Builder) table { return table{tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)} }

// row and flush can't fail, because a table writes to a strings.Builder.
func (t table) row(cells ...string) {
	for i, cell := range cells {
		if cell == "" {
			cell = "-"
		}
		// Control characters could move the cursor and hide other rows.
		cells[i] = strings.Map(func(r rune) rune {
			if !unicode.IsPrint(r) {
				return ' '
			}
			return r
		}, cell)
	}
	_, _ = fmt.Fprintln(t.tab, strings.Join(cells, "\t"))
}

func (t table) flush() { _ = t.tab.Flush() }
