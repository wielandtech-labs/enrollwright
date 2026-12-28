// SPDX-License-Identifier: AGPL-3.0-or-later

package file

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	colTargetID      = "target_id"
	colStudentNumber = "student_number"
	colUsername      = "username"
	colEmail         = "email"
	colEnabled       = "enabled"
	colPlacement     = "placement"
	colGroups        = "groups"
	colPrivileged    = "privileged"
	colPasswordHash  = "password_hash"
	colAliases       = "aliases"              // optional
	colReadOnly      = "read_only"            // optional
	colMustChange    = "must_change_password" // optional

	fieldPrefix = "field." // optional, one column for each of Account.Fields
)

var requiredColumns = []string{
	colTargetID, colStudentNumber, colUsername, colEmail, colEnabled,
	colPlacement, colGroups, colPrivileged, colPasswordHash,
}

var optionalColumns = []string{colAliases, colReadOnly, colMustChange}

var byteOrderMark = []byte("\xef\xbb\xbf")

// table is the CSV file in memory. It keeps the original bytes of every line,
// so writing it back changes only the rows that were changed.
type table struct {
	bom     []byte
	header  *row
	columns map[string]int
	rows    []*row
	tail    []byte // blank lines after the last row
	eol     string // for new rows
}

type row struct {
	line  int    // where it starts in the file; zero for a new row
	lead  []byte // blank lines before it
	raw   []byte // the row as written, without its line ending
	eol   string
	cells []string

	changed bool
}

func parseTable(data []byte) (*table, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("the file is not UTF-8: save it as \"CSV UTF-8\"")
	}
	t := &table{columns: map[string]int{}}
	if bytes.HasPrefix(data, byteOrderMark) {
		t.bom, data = byteOrderMark, data[len(byteOrderMark):]
	}

	r := csv.NewReader(bytes.NewReader(data))
	start := 0
	for {
		cells, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		end := int(r.InputOffset())
		rw := newRow(data[start:end], cells)
		rw.line, _ = r.FieldPos(0)
		start = end
		if t.header == nil {
			t.header = rw
		} else {
			t.rows = append(t.rows, rw)
		}
	}
	t.tail = data[start:]
	if t.header == nil {
		return nil, errors.New("the file is empty: it needs at least a header row")
	}
	t.eol = t.header.eol
	if t.eol == "" {
		t.eol = "\r\n"
	}
	if err := t.checkHeader(); err != nil {
		return nil, err
	}
	return t, t.checkRows()
}

func newRow(b []byte, cells []string) *row {
	body := bytes.TrimLeft(b, "\r\n")
	rw := &row{lead: b[:len(b)-len(body)], raw: body, cells: cells}
	for _, eol := range []string{"\r\n", "\n", "\r"} {
		if bytes.HasSuffix(body, []byte(eol)) {
			rw.raw, rw.eol = body[:len(body)-len(eol)], eol
			break
		}
	}
	return rw
}

func (t *table) checkHeader() error {
	for i, name := range t.header.cells {
		if _, ok := t.columns[name]; ok {
			return fmt.Errorf("column %q appears twice", name)
		}
		field, isField := strings.CutPrefix(name, fieldPrefix)
		if !slices.Contains(requiredColumns, name) && !slices.Contains(optionalColumns, name) &&
			(!isField || field == "") {
			return fmt.Errorf("unknown column %q: extra fields need a name like %q", name, fieldPrefix+"first_name")
		}
		t.columns[name] = i
	}
	for _, name := range requiredColumns {
		if _, ok := t.columns[name]; !ok {
			return fmt.Errorf("column %q is missing", name)
		}
	}
	return nil
}

// checkRows refuses a file that no real directory could hold. Two accounts may
// share a student number, because real directories allow that by mistake. The
// messages give line numbers, not values, to keep student data out of logs.
func (t *table) checkRows() error {
	ids, usernames := map[string]bool{}, map[string]bool{}
	for _, rw := range t.rows {
		id, username := t.get(rw, colTargetID), strings.ToLower(t.get(rw, colUsername))
		switch {
		case id == "":
			return fmt.Errorf("line %d: %s is empty", rw.line, colTargetID)
		case ids[id]:
			return fmt.Errorf("line %d: %s is already used by another row", rw.line, colTargetID)
		case username == "":
			return fmt.Errorf("line %d: %s is empty", rw.line, colUsername)
		case usernames[username]:
			return fmt.Errorf("line %d: %s is already used by another row", rw.line, colUsername)
		}
		ids[id], usernames[username] = true, true

		for _, col := range []string{colEnabled, colPrivileged, colReadOnly, colMustChange} {
			if slices.Contains(optionalColumns, col) && t.get(rw, col) == "" {
				continue
			}
			if _, err := parseBool(t.get(rw, col)); err != nil {
				return fmt.Errorf("line %d: %s must be true or false", rw.line, col)
			}
		}
	}
	return nil
}

// parseBool ignores case, because Excel saves true as TRUE.
func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, errors.New("must be true or false")
}

// get returns a cell, or nothing if the file has no such column.
func (t *table) get(rw *row, column string) string {
	if i, ok := t.columns[column]; ok {
		return rw.cells[i]
	}
	return ""
}

// set changes a cell, adding the column if the file doesn't have it.
func (t *table) set(rw *row, column, value string) {
	if t.get(rw, column) == value {
		return
	}
	if _, ok := t.columns[column]; !ok {
		t.addColumn(column)
	}
	rw.cells[t.columns[column]] = value
	rw.changed = true
	rw.raw = encode(rw.cells)
}

func (t *table) addColumn(name string) {
	t.columns[name] = len(t.header.cells)
	t.header.cells = append(t.header.cells, name)
	t.header.raw = encode(t.header.cells)
	for _, rw := range t.rows {
		rw.cells = append(rw.cells, "")
		rw.raw = append(slices.Clone(rw.raw), ',')
	}
}

// addRow adds an empty row at the end.
func (t *table) addRow() *row {
	last := t.header
	if len(t.rows) > 0 {
		last = t.rows[len(t.rows)-1]
	}
	if last.eol != "\r\n" && last.eol != "\n" {
		last.eol = t.eol
	}
	rw := &row{eol: t.eol, cells: make([]string, len(t.header.cells))}
	rw.raw = encode(rw.cells)
	t.rows = append(t.rows, rw)
	return rw
}

func (t *table) bytes() []byte {
	var b bytes.Buffer
	b.Write(t.bom)
	for _, rw := range append([]*row{t.header}, t.rows...) {
		b.Write(rw.lead)
		b.Write(rw.raw)
		b.WriteString(rw.eol)
	}
	b.Write(t.tail)
	return b.Bytes()
}

// encode returns one CSV row without a line ending.
func encode(cells []string) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write(cells) // a bytes.Buffer never fails
	w.Flush()
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}
