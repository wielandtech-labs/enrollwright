// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Writer prints events. Flush must be called at the end.
type Writer interface {
	Write(store.AuditEvent) error
	Flush() error
}

// NewCSVWriter writes every column but the codes, for a spreadsheet.
func NewCSVWriter(w io.Writer) (Writer, error) {
	out := csvWriter{csv.NewWriter(w)}
	return out, out.csv.Write([]string{
		"id", "time", "run", "plan", "change_id", "target", "student_number", "type", "fields",
		"old_ou", "new_ou", "old_enabled", "new_enabled", "old_group", "new_group",
		"reason", "person", "approver", "result",
	})
}

type csvWriter struct{ csv *csv.Writer }

func (w csvWriter) Write(e store.AuditEvent) error {
	d, err := parseDetails(e)
	if err != nil {
		return err
	}
	cells := []string{
		strconv.FormatInt(e.ID, 10), e.At, e.Run, planText(e.PlanID), e.ChangeID, e.Target, e.StudentNumber, e.Kind,
		strings.Join(d.fields, ";"),
		d.before[core.KeyPlacement], d.after[core.KeyPlacement],
		d.before[core.KeyEnabled], d.after[core.KeyEnabled],
		d.before[core.KeyGroup], d.after[core.KeyGroup],
		e.Reason, e.Person, e.Approver, e.Result,
	}
	for i, cell := range cells {
		// A spreadsheet would run these as formulas.
		if cell != "" && strings.ContainsRune("=+-@\t\r\n", rune(cell[0])) {
			cells[i] = "'" + cell
		}
	}
	return w.csv.Write(cells)
}

func (w csvWriter) Flush() error {
	w.csv.Flush()
	return w.csv.Error()
}

// NewTableWriter writes the main columns, for a person at a terminal.
func NewTableWriter(w io.Writer) (Writer, error) {
	out := tableWriter{tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)}
	return out, out.row("EVENT", "TIME (UTC)", "STUDENT", "TARGET", "TYPE", "RESULT", "DETAILS", "REASON", "PERSON", "APPROVER", "PLAN", "RUN")
}

type tableWriter struct{ tab *tabwriter.Writer }

func (w tableWriter) Write(e store.AuditEvent) error {
	d, err := parseDetails(e)
	if err != nil {
		return err
	}
	var details []string
	for _, field := range d.fields {
		before, hadBefore := d.before[field]
		after, hasAfter := d.after[field]
		switch {
		case hadBefore && hasAfter:
			field += ": " + before + " -> " + after
		case hadBefore:
			field += ": was " + before
		case hasAfter:
			field += ": " + after
		}
		details = append(details, field)
	}
	return w.row(strconv.FormatInt(e.ID, 10), e.At, e.StudentNumber, e.Target, e.Kind, e.Result,
		strings.Join(details, ", "), e.Reason, e.Person, e.Approver, planText(e.PlanID), e.Run)
}

func (w tableWriter) row(cells ...string) error {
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
	_, err := fmt.Fprintln(w.tab, strings.Join(cells, "\t"))
	return err
}

func (w tableWriter) Flush() error { return w.tab.Flush() }

type details struct {
	fields        []string
	before, after map[string]string
}

func parseDetails(e store.AuditEvent) (details, error) {
	var d details
	if json.Unmarshal([]byte(e.Fields), &d.fields) != nil ||
		json.Unmarshal([]byte(e.Before), &d.before) != nil ||
		json.Unmarshal([]byte(e.After), &d.after) != nil {
		return details{}, fmt.Errorf(`event %d can't be read. Run "enrollwright audit verify" to see if it was edited`, e.ID)
	}
	return d, nil
}

func planText(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
