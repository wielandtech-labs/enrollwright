// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Parse reads a mapped CSV file. Any error is a *Rejection.
func Parse(data []byte, m *config.Mapping) ([]core.Student, error) {
	wanted := slices.Collect(maps.Values(m.Columns))
	wanted = slices.AppendSeq(wanted, maps.Values(m.Extra))

	p := &parser{mapping: m, seen: map[string]int{}}
	var students []core.Student
	if err := p.read(data, wanted, func() { students = append(students, p.student()) }); err != nil {
		return nil, err
	}
	if len(p.problems) > 0 {
		return nil, &Rejection{Problems: p.problems}
	}
	if len(students) == 0 {
		return nil, reject("the file has a header but no students")
	}
	return students, nil
}

// sheet reads one CSV file and collects what is wrong with it.
type sheet struct {
	file     string         // named in problems; empty if it is the only one
	columns  map[string]int // header to position
	problems []Problem

	row   int
	cells []string
}

// read calls each for every row after the header that has the right number of
// cells. It returns an error if the header can't be used. Problems in the rows
// are added to s.problems.
func (s *sheet) read(data []byte, wanted []string, each func()) error {
	text, err := decode(data)
	if err != nil {
		return inFile(s.file, err)
	}
	rows, columns, err := readHeader(text, wanted)
	if err != nil {
		return inFile(s.file, err)
	}
	s.columns = columns
	for {
		cells, err := rows.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		s.row, s.cells = rows.row, cells
		if err != nil {
			// What follows a misplaced quote can't be split into cells.
			s.add("", quoteProblem)
			return nil
		}
		if len(cells) != rows.width {
			s.add("", fmt.Sprintf("has %d columns, but the header has %d; the file may be cut off", len(cells), rows.width))
			continue
		}
		each()
	}
}

func (s *sheet) add(column, message string) {
	s.problems = append(s.problems, Problem{s.file, s.row, column, message})
}

// cell returns a cell without the spaces around it. A line break or tab inside
// it becomes a space, because one in a name would end up in a directory.
func (s *sheet) cell(column string) string {
	text := s.cells[s.columns[column]]
	if !strings.ContainsFunc(text, unicode.IsControl) {
		return strings.TrimSpace(text)
	}
	text = strings.Join(strings.Fields(text), " ")
	if strings.ContainsFunc(text, unicode.IsControl) {
		s.add(column, "has a control character")
	}
	return text
}

const blankProblem = "is blank, but every student needs a value"

// needed returns a cell that must not be blank.
func (s *sheet) needed(column string) string {
	text := s.cell(column)
	if text == "" {
		s.add(column, blankProblem)
	}
	return text
}

// checkNumber checks a student number that is not blank. Seen holds the row of
// each earlier one.
func (s *sheet) checkNumber(column, number string, seen map[string]int) {
	if strings.ContainsFunc(number, unicode.IsSpace) {
		s.add(column, "has a space inside the student number")
	}
	if first, found := seen[number]; found {
		s.add(column, fmt.Sprintf("has the same student number as row %d", first))
	} else {
		seen[number] = s.row
	}
}

const quoteProblem = `has a " in the wrong place or without its pair; the file may be cut off`

// rowReader splits a file into rows and keeps count of them.
type rowReader struct {
	csv    *csv.Reader
	text   []byte
	offset int64 // where the next row starts
	line   int   // the line that offset is on
	row    int   // the last row read
	width  int   // cells in the header
}

func newRowReader(text []byte, separator rune) *rowReader {
	r := csv.NewReader(bytes.NewReader(text))
	r.Comma = separator
	r.FieldsPerRecord = -1 // checked in sheet.read, which can say more
	return &rowReader{csv: r, text: text, line: 1}
}

// next returns the next row. csv.Reader skips blank lines, but a spreadsheet
// shows them, so they are counted. A line break inside quotes starts no row.
func (r *rowReader) next() ([]string, error) {
	cells, err := r.csv.Read()
	if errors.Is(err, io.EOF) {
		return nil, err
	}
	start := r.line
	if err != nil {
		if parseErr, ok := errors.AsType[*csv.ParseError](err); ok {
			start = parseErr.StartLine
		}
	} else {
		start, _ = r.csv.FieldPos(0)
	}
	r.row += 1 + start - r.line
	end := r.csv.InputOffset()
	r.line += bytes.Count(r.text[r.offset:end], []byte("\n"))
	r.offset = end
	return cells, err
}

// readHeader works out the separator, and where each wanted column is. Its
// errors name only wanted columns: if the header is missing, the first row
// holds a student.
func readHeader(text []byte, wanted []string) (*rowReader, map[string]int, error) {
	wanted = slices.Compact(slices.Sorted(slices.Values(wanted)))

	var fewest []Problem
	for _, separator := range []rune{',', '\t'} {
		rows := newRowReader(text, separator)
		header, err := rows.next()
		if err != nil {
			if fewest == nil {
				fewest = []Problem{{Row: 1, Message: quoteProblem}}
			}
			continue
		}
		rows.width = len(header)
		columns := map[string]int{}
		repeated := map[string]bool{}
		for i, name := range header {
			name = strings.TrimSpace(name)
			if _, found := columns[name]; found {
				repeated[name] = true
			}
			columns[name] = i
		}
		var problems []Problem
		for _, name := range wanted {
			if _, found := columns[name]; !found {
				problems = append(problems, Problem{"", rows.row, name, "this column is missing from the header"})
			} else if repeated[name] {
				problems = append(problems, Problem{"", rows.row, name, "this column is in the header more than once"})
			}
		}
		if len(problems) == 0 {
			return rows, columns, nil
		}
		if fewest == nil || len(problems) < len(fewest) {
			fewest = problems
		}
	}
	return nil, nil, &Rejection{Problems: fewest}
}

type parser struct {
	sheet
	mapping *config.Mapping
	seen    map[string]int // student number to row
}

func (p *parser) student() core.Student {
	m := p.mapping
	before := len(p.problems)
	s := core.Student{
		StudentNumber: p.number(),
		Status:        translate(p, config.FieldStatus, m.Statuses, parseStatus),
		First:         p.text(config.FieldFirstName, true),
		Middle:        p.text(config.FieldMiddleName, false),
		Last:          p.text(config.FieldLastName, true),
		Preferred:     p.text(config.FieldPreferredName, false),
		Grade:         translate(p, config.FieldGrade, m.Grades, core.ParseGrade),
		School:        translate(p, config.FieldSchoolCode, m.SchoolCodes, unchanged),
		GradYear:      p.gradYear(),
		ExitDate:      p.exitDate(),
		ExitReason:    p.text(config.FieldExitReason, false),
	}
	if reason, ok := m.ExitReasons[s.ExitReason]; ok {
		s.ExitReason = reason
	}
	for name, column := range m.Extra {
		if s.Extra == nil {
			s.Extra = make(map[string]string, len(m.Extra))
		}
		s.Extra[name] = p.cell(column)
	}
	// The checks above should leave nothing for this one to find.
	if len(p.problems) == before {
		if err := s.Validate(); err != nil {
			p.add("", err.Error())
		}
	}
	return s
}

// text returns the cell for a field, or nothing if the field is not mapped.
func (p *parser) text(field config.Field, required bool) string {
	column, mapped := p.mapping.Columns[field]
	if !mapped {
		return ""
	}
	if required {
		return p.needed(column)
	}
	return p.cell(column)
}

func (p *parser) number() string {
	number := p.text(config.FieldStudentNumber, true)
	if number != "" {
		p.checkNumber(p.mapping.Columns[config.FieldStudentNumber], number, p.seen)
	}
	return number
}

// translate reads a required cell, using the settings' meaning for it if there
// is one. The errors from parse must not repeat the cell.
func translate[T any](p *parser, field config.Field, meanings map[string]T, parse func(string) (T, error)) T {
	text := p.text(field, true)
	if meaning, ok := meanings[text]; ok || text == "" {
		return meaning
	}
	v, err := parse(text)
	if err != nil {
		p.add(p.mapping.Columns[field], err.Error()+", or add the value to source.values."+string(field))
	}
	return v
}

func parseStatus(s string) (core.Status, error) {
	if status := core.Status(s); status.Valid() {
		return status, nil
	}
	return "", errors.New("unknown status: use active, inactive or pre_enrolled")
}

func unchanged(s string) (string, error) { return s, nil }

func (p *parser) gradYear() int {
	text := p.text(config.FieldGradYear, false)
	if text == "" {
		return 0
	}
	year, err := strconv.Atoi(text)
	if err != nil || len(text) != 4 || year < 1900 || year > 2199 {
		p.add(p.mapping.Columns[config.FieldGradYear], "is not a four-digit year")
		return 0
	}
	return year
}

func (p *parser) exitDate() *time.Time {
	text := p.text(config.FieldExitDate, false)
	if text == "" {
		return nil
	}
	date, err := time.Parse(p.mapping.DateLayout, text)
	if err != nil {
		p.add(p.mapping.Columns[config.FieldExitDate], "is not a date in the format set by source.date_format")
		return nil
	}
	return &date
}
