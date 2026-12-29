// SPDX-License-Identifier: AGPL-3.0-or-later

package adopt

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// The columns of the file. A person fills in only the first one.
var columns = []string{
	"accept", "scan", "row", "result", "target", "matched_by",
	"student_number", "student_name", "grade", "school", "status",
	"account_username", "account_email", "account_name", "account_ou", "account_enabled",
	"why", "target_id",
}

// firstValue is the first column whose value comes from a directory or the SIS.
const firstValue = 3

// The byte order mark makes Excel read the file as UTF-8.
const mark = "\uFEFF"

// FileError lists what is wrong with a file. Nothing in the file was carried out.
type FileError []string

func (e FileError) Error() string {
	const most = 20
	shown := e[:min(len(e), most)]
	text := "the file was rejected, and nothing in it was carried out:\n  " + strings.Join(shown, "\n  ")
	if len(e) > most {
		text += fmt.Sprintf("\n  and %d more problems", len(e)-most)
	}
	return text
}

// clean makes a value that comes back from a spreadsheet as it was.
func clean(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\uFEFF' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(value, "?")))
}

// protect puts an apostrophe before a value that a spreadsheet would change, such as
// a student number with zeros at the start, a username that looks like a date, or
// text that starts a formula.
func protect(value string) string {
	if value == "" {
		return value
	}
	changes := strings.ContainsRune("=+-@'", rune(value[0])) || strings.EqualFold(value, "true") || strings.EqualFold(value, "false") ||
		strings.ContainsFunc(value, unicode.IsNumber) && !strings.Contains(value, "@")
	if changes {
		return "'" + value
	}
	return value
}

// writeFile returns the file for rows of values, which start at firstValue.
func writeFile(scan int64, rows [][]string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(mark)
	w := csv.NewWriter(&b)
	w.UseCRLF = true
	if err := w.Write(columns); err != nil {
		return nil, err
	}
	for i, values := range rows {
		cells := []string{"", strconv.FormatInt(scan, 10), strconv.Itoa(i + 1)}
		for _, value := range values {
			cells = append(cells, protect(value))
		}
		if err := w.Write(cells); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// hash covers every value, and which one each is.
func hash(values ...string) string {
	data, err := json.Marshal(values)
	if err != nil {
		panic(err) // text can always be written
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// line is one row of a file that came back.
type line struct {
	number int // as a spreadsheet shows it
	accept string
	scan   string
	row    string
	values []string // from firstValue
}

// readFile reads a file that a person has edited, also if a spreadsheet saved it in
// Windows-1252 or with other separators.
func readFile(data []byte) ([]line, error) {
	if !utf8.Valid(data) {
		var err error
		if data, err = charmap.Windows1252.NewDecoder().Bytes(data); err != nil {
			return nil, FileError{"it is not a CSV file"}
		}
	}
	data = bytes.TrimPrefix(data, []byte(mark))
	header, _, _ := bytes.Cut(data, []byte("\n"))
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	for _, separator := range ";\t" {
		if bytes.ContainsRune(header, separator) {
			r.Comma = separator
		}
	}
	records, err := r.ReadAll()
	if err != nil {
		if parse, ok := errors.AsType[*csv.ParseError](err); ok {
			return nil, FileError{fmt.Sprintf("line %d can't be read as CSV", parse.Line)}
		}
		return nil, FileError{"it is not a CSV file"}
	}
	if len(records) == 0 {
		return nil, FileError{"it is empty"}
	}
	places := make([]int, len(columns))
	for i, column := range columns {
		places[i] = slices.IndexFunc(records[0], func(name string) bool { return strings.TrimSpace(name) == column })
		if places[i] < 0 {
			return nil, FileError{fmt.Sprintf("the column %s is missing", column)}
		}
	}
	for i, name := range records[0] {
		if strings.TrimSpace(name) != "" && !slices.Contains(places, i) {
			return nil, FileError{fmt.Sprintf("column %d is not one that the scan wrote, or is there twice", i+1)}
		}
	}
	var lines []line
	for i, record := range records[1:] {
		if !slices.ContainsFunc(record, func(cell string) bool { return strings.TrimSpace(cell) != "" }) {
			continue
		}
		cells := make([]string, len(columns))
		for j, place := range places {
			if place < len(record) {
				cells[j] = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(record[place]), "'"))
			}
		}
		lines = append(lines, line{number: i + 2, accept: strings.ToLower(cells[0]), scan: cells[1], row: cells[2], values: cells[firstValue:]})
	}
	return lines, nil
}

// decision is what a person said about one row.
type decision struct {
	store.AdoptRow
	yes bool
}

// Decisions holds what a person decided in a file that fits the last scan. Only
// Read can fill it.
type Decisions struct {
	scan      store.AdoptScan
	list      []decision // in the order of the scan
	undecided int
}

// Read compares a file with the last scan. The error is a FileError if a row is not
// as the scan wrote it, or if the decision about it makes no sense.
func Read(data []byte, last store.AdoptScan) (*Decisions, error) {
	lines, err := readFile(data)
	if err != nil {
		return nil, err
	}
	var problems FileError
	d := &Decisions{scan: last}
	seen := map[int64]int{}
	id := strconv.FormatInt(last.ID, 10)
	for _, l := range lines {
		wrong := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("row %d: ", l.number)+fmt.Sprintf(format, args...))
		}
		if _, err := strconv.ParseInt(l.scan, 10, 64); err == nil && l.scan != id {
			return nil, FileError{fmt.Sprintf("it is from scan %s, but the last scan is number %s. Use the newer file, or scan again", l.scan, id)}
		}
		position, err := strconv.ParseInt(l.row, 10, 64)
		if l.scan != id || err != nil || position < 1 || position > int64(len(last.Rows)) {
			wrong("the scan did not write it")
			continue
		}
		if first := seen[position]; first != 0 {
			wrong("it is the same as row %d", first)
			continue
		}
		seen[position] = l.number
		row := last.Rows[position-1] // they are numbered from 1 without gaps
		if hash(l.values...) != row.Cells {
			wrong("something other than the accept column was changed. If only letters with accents changed, save the file as \"CSV UTF-8\"")
			continue
		}
		switch {
		case l.accept == "":
			if row.Result != ResultNone {
				d.undecided++
			}
		case l.accept != "yes" && l.accept != "no":
			wrong("accept must be yes, no or empty")
		case row.Result == ResultNone:
			wrong("no student fits this account, so there is nothing to accept")
		case l.accept == "yes" && row.Result == ResultConflict:
			wrong("a conflict can't be accepted. Write no for each account that isn't the student's, then scan again")
		default:
			d.list = append(d.list, decision{row, l.accept == "yes"})
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	for _, row := range last.Rows {
		if seen[row.Position] == 0 && row.Result != ResultNone {
			d.undecided++
		}
	}
	slices.SortFunc(d.list, func(a, b decision) int { return int(a.Position - b.Position) })
	return d, nil
}
