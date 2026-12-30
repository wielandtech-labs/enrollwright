// SPDX-License-Identifier: AGPL-3.0-or-later

package rehearse

import (
	"cmp"
	"encoding/csv"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
)

const hidden = "(hidden)"

// Report is a comparison for people and spreadsheets.
type Report struct {
	in          Input
	found       *Comparison
	targetNames map[config.Target]string
	showNames   bool
	shown       func(key, value string) bool
}

// NewReport prepares a comparison for output. Unless showNames is true, it has no
// names, usernames or email addresses. An OU or group is then shown only if the plan
// has it and the settings can't put a name in it: one that staff chose could have a
// student's name.
func NewReport(in Input, found *Comparison, targetNames map[config.Target]string, showNames bool) (*Report, error) {
	safe, err := preview.ShownKeys(in.Settings, showNames)
	if err != nil {
		return nil, err
	}
	given := map[string]bool{}
	for _, step := range in.Steps {
		c := step.Change
		given[core.KeyPlacement+core.FoldCase(c.After[core.KeyPlacement])] = true
		given[core.KeyGroup+core.FoldCase(c.After[core.KeyGroup]+c.Before[core.KeyGroup])] = true // only one is set
	}
	return &Report{in, found, targetNames, showNames, func(key, value string) bool {
		switch {
		case showNames || value == "":
			return true
		case key == core.KeyPlacement, key == core.KeyGroup:
			return safe(key) && given[key+core.FoldCase(value)]
		}
		return safe(key) || key == core.KeyStudentNumber
	}}, nil
}

// cell lists one side of the values, such as "email: (hidden); field.title: ".
func (r *Report) cell(values []Value, side func(Value) *string) string {
	var parts []string
	for _, v := range values {
		text := side(v)
		if text == nil {
			continue
		}
		part := *text
		switch {
		case !r.shown(v.Key, part):
			part = hidden
		case part == "":
			part = "(blank)"
		}
		parts = append(parts, strings.TrimPrefix(v.Key, core.FieldKey(""))+": "+part)
	}
	return strings.Join(parts, "; ")
}

// WriteCSV writes a line for each difference.
func (r *Report) WriteCSV(w io.Writer) error {
	out := csv.NewWriter(w)
	write := func(result, target, school, number, name, id, change, before, planned, found, note string) error {
		cells := []string{result, target, school, number, name, id, change, before, planned, found, note}
		if !r.showNames {
			cells = slices.Delete(cells, 4, 5)
		}
		for i, cell := range cells {
			cells[i] = preview.CSVCell(cell)
		}
		return out.Write(cells)
	}
	if err := write("result", "target", "school", "student_number", "student_name", "account_id", "change", "before", "planned", "found", "note"); err != nil {
		return err
	}
	for _, d := range r.found.Differences {
		name := ""
		s, known := r.in.Students[d.StudentNumber]
		if known && r.showNames {
			name = preview.DisplayName(s)
		}
		if err := write(string(d.Result), r.targetNames[d.Target], s.School, d.StudentNumber, name, d.TargetID, d.Change,
			r.cell(d.Values, func(v Value) *string { return v.Before }),
			r.cell(d.Values, func(v Value) *string { return v.Planned }),
			r.cell(d.Values, func(v Value) *string { return v.Found }), d.Note); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

// changes is the order of the counts.
var changes = []string{
	string(core.ChangeCreateOU), string(core.ChangeCreate), ChangeLink, ChangeUsername, string(core.ChangeUpdate), string(core.ChangeMove),
	string(core.ChangeAddGroup), string(core.ChangeRemoveGroup), string(core.ChangeEnable), string(core.ChangeDisable), ChangeDelete,
}

// WriteText writes the counts.
func (r *Report) WriteText(w io.Writer) error {
	var b strings.Builder
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }
	var keys []CountKey
	total := map[Result]int{}
	for key, counts := range r.found.Counts {
		keys = append(keys, key)
		for result, n := range counts {
			total[result] += n
		}
	}
	slices.SortFunc(keys, func(x, y CountKey) int {
		return cmp.Or(cmp.Compare(slices.Index(r.in.Targets, x.Target), slices.Index(r.in.Targets, y.Target)), cmp.Compare(x.School, y.School),
			cmp.Compare(slices.Index(changes, x.Change), slices.Index(changes, y.Change)))
	})
	if len(keys) == 0 {
		line("The plan has nothing to compare, and nothing else changed.")
	} else {
		results := []Result{Same, Differs, Extra, NotDone}
		rows := [][]string{{"TARGET", "SCHOOL", "CHANGE", "SAME", "DIFFERS", "EXTRA", "NOT_DONE"}}
		for _, key := range keys {
			row := []string{r.targetNames[key.Target], key.School, key.Change}
			for _, result := range results {
				row = append(row, strconv.Itoa(r.found.Counts[key][result]))
			}
			rows = append(rows, row)
		}
		b.WriteString(preview.Table(rows))
	}

	line("\nSame, as the plan has it:                      %d", total[Same])
	line("Enrollwright differs from what staff did:      %d", total[Differs])
	line("Staff did something extra, not in the plan:    %d", total[Extra])
	line("Not done by staff:                             %d", total[NotDone])
	if r.found.Passwords > 0 {
		line("\nNew passwords in the plan: %d. They can't be compared, because no directory shows a password.", r.found.Passwords)
	}
	for _, target := range r.found.NoExtra {
		line("\nWork that is not in the plan can't be found in %s, because what it held was not saved with the plan. Only plans from \"rollover preview\" have that.", r.targetNames[target])
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// Differences returns how many there are.
func (r *Report) Differences() int { return len(r.found.Differences) }
