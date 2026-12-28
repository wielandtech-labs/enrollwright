// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// source checks where exports come from. The column keys are only for
// mapped-csv, because OneRoster fixes its own column names.
func (c *checker) source(root *section, out *Source) {
	mappedOnly := []string{"file", "preset", "allow_no_inactive", "date_format", "columns", "extra"}
	s := root.section("source", append([]string{"type", "path", "settle_for", "after_import", "archive_path", "student_key", "values"}, mappedOnly...)...)
	required(s, "type", "oneroster-csv or mapped-csv", &out.Type, oneOf(SourceOneRoster, SourceMapped))
	required(s, "path", "the folder where the SIS puts its exports, in 'single quotes'", &out.Path, parseText)
	optional(s, "settle_for", "whole seconds from 10s to 3600s, such as 60s", &out.SettleFor, parseSettle)
	c.afterImport(s, out)

	switch out.Type {
	case SourceMapped:
		required(s, "file", "a file name without a folder, such as 'students.csv' or 'students*.csv'", &out.File, parseFileName)
		out.Mapping = c.mapping(s)
		if node := s.fields["student_key"]; node != nil {
			c.add(node.Line, s.join("student_key"), "only for source type oneroster-csv; use source.columns.student_number")
		}
	case SourceOneRoster:
		for _, key := range mappedOnly {
			if node := s.fields[key]; node != nil {
				c.add(node.Line, s.join(key), "only for source type mapped-csv; remove it")
			}
		}
		out.OneRoster = c.oneRoster(s)
	}
}

func (c *checker) oneRoster(s *section) *OneRoster {
	o := &OneRoster{}
	// There is no default, because the wrong ID could link the wrong students.
	required(s, "student_key", "identifier, sourcedId, or userIds:TYPE, such as userIds:SIS", &o.StudentKey, parseStudentKey)
	values := s.section("values", string(FieldGrade), string(FieldSchoolCode))
	o.Grades = translation(values, nil, FieldGrade, "PK, K or 1 to 12", parseGrade)
	o.SchoolCodes = translation(values, nil, FieldSchoolCode, "a school code", parseTrimmed)
	return o
}

func parseStudentKey(s string) (StudentKey, bool) {
	if s == KeyIdentifier || s == KeySourcedID {
		return StudentKey{Column: s}, true
	}
	name, found := strings.CutPrefix(s, KeyUserIDs+":")
	_, ok := parseTrimmed(name)
	return StudentKey{Column: KeyUserIDs, Type: name}, found && ok && !strings.ContainsAny(name, "{}:,")
}

func (c *checker) afterImport(s *section, out *Source) {
	required(s, "after_import", "delete or archive", &out.AfterImport, oneOf(AfterImportDelete, AfterImportArchive))
	const folder = "the folder to move imported files to, in 'single quotes'"
	if out.AfterImport == AfterImportArchive {
		required(s, "archive_path", folder, &out.ArchivePath, parseText)
	} else if node := s.fields["archive_path"]; node != nil && out.AfterImport == AfterImportDelete {
		c.add(node.Line, s.join("archive_path"), "only used with after_import: archive; remove it")
	}
	if out.ArchivePath != "" && filepath.Clean(out.ArchivePath) == filepath.Clean(out.Path) {
		c.add(s.fields["archive_path"].Line, s.join("archive_path"),
			"same folder as source.path, so archived files would be imported again; use another folder")
	}
}

func (c *checker) mapping(s *section) *Mapping {
	m := &Mapping{Columns: map[Field]string{}, DateLayout: time.DateOnly}
	var preset PresetName
	presetOK := optional(s, "preset", string(PresetPowerSchool), &preset, oneOf(PresetPowerSchool))
	if preset == PresetPowerSchool {
		m = powerSchool()
	}
	if m.Preset != nil {
		optional(s, "allow_no_inactive", "true or false", &m.Preset.AllowNoInactive, parseBool)
	} else if node := s.fields["allow_no_inactive"]; node != nil && presetOK {
		c.add(node.Line, s.join("allow_no_inactive"), "only used with source.preset; remove it")
	}
	optional(s, "date_format", "YYYY-MM-DD, MM/DD/YYYY or DD/MM/YYYY", &m.DateLayout, parseDateFormat)

	const header = "the column's name in the file, in quotes"
	fields := []struct {
		name     Field
		required bool
	}{
		{FieldStudentNumber, true}, {FieldStatus, true}, {FieldFirstName, true}, {FieldMiddleName, false},
		{FieldLastName, true}, {FieldPreferredName, false}, {FieldGrade, true}, {FieldSchoolCode, true},
		{FieldGradYear, false}, {FieldExitDate, false}, {FieldExitReason, false},
	}
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = string(f.name)
	}
	columns := s.section("columns", names...)
	statusColumn, gradeColumn := m.Columns[FieldStatus], m.Columns[FieldGrade]
	for _, f := range fields {
		var column string
		// A preset has every column already. A wrong preset is one mistake, not
		// one for each column.
		if f.required && m.Preset == nil && presetOK {
			required(columns, string(f.name), header, &column, parseTrimmed)
		} else {
			optional(columns, string(f.name), header, &column, parseTrimmed)
		}
		if column != "" {
			m.Columns[f.name] = column
		}
	}

	// The preset's codes are for its own columns. In another column, a 4 could
	// mean anything, and its students must not be left out.
	if m.Preset != nil {
		if m.Preset.SameHeader(m.Columns[FieldStatus]) != m.Preset.SameHeader(statusColumn) {
			m.Statuses, m.Preset.SkipStatus, m.Preset.GraduateStatus = nil, "", ""
		}
		if m.Preset.SameHeader(m.Columns[FieldGrade]) != m.Preset.SameHeader(gradeColumn) {
			m.Grades, m.Preset.GraduateGrade = nil, ""
		}
	}

	if m.Preset != nil || !presetOK {
		columns = nil // every field that has values has a column
	}
	values := s.section("values", string(FieldStatus), string(FieldGrade), string(FieldSchoolCode), string(FieldExitReason))
	m.Statuses = merge(m.Statuses, translation(values, columns, FieldStatus, "active, inactive or pre_enrolled",
		oneOf(core.StatusActive, core.StatusInactive, core.StatusPreEnrolled)))
	m.Grades = merge(m.Grades, translation(values, columns, FieldGrade, "PK, K or 1 to 12", parseGrade))
	m.SchoolCodes = translation(values, columns, FieldSchoolCode, "a school code", parseTrimmed)
	m.ExitReasons = translation(values, columns, FieldExitReason, "an exit reason, such as graduated", parseTrimmed)

	for _, e := range s.entries("extra", "a name and a column for each extra field, such as homeroom: Home_Room",
		"letters, digits and _, starting with a letter", parseExtraName) {
		if column, ok := value(c, e.node, e.path, header, parseTrimmed); ok {
			if m.Extra == nil {
				m.Extra = map[string]string{}
			}
			m.Extra[e.key] = column
		}
	}
	return m
}

// merge returns the preset's meanings with the district's own in place of any for
// the same value.
func merge[T any](preset, own map[string]T) map[string]T {
	if preset == nil {
		return own
	}
	maps.Copy(preset, own)
	return preset
}

// translation reads what each value of a column means. Columns is nil if the
// settings need not name the columns.
func translation[T any](values, columns *section, field Field, allowed string, parse func(string) (T, bool)) map[string]T {
	key := string(field)
	if node := values.fields[key]; node != nil && columns != nil && columns.fields[key] == nil && !columns.broken {
		values.c.add(node.Line, values.join(key), "there is no "+columns.join(key)+" to translate; add it or remove this")
		return nil
	}
	var out map[string]T
	for _, e := range values.entries(key, "a list of value: meaning, where the meaning is "+allowed,
		"the value as it appears in the file, in quotes and without spaces around it", parseTrimmed) {
		if v, ok := value(values.c, e.node, e.path, allowed, parse); ok {
			if out == nil {
				out = map[string]T{}
			}
			out[e.key] = v
		}
	}
	return out
}

// parseTrimmed refuses spaces at either end, because the importer removes them
// from every cell and the two would never match.
func parseTrimmed(s string) (string, bool) {
	_, ok := parseText(s)
	return s, ok && s == strings.TrimSpace(s)
}

// Templates can only name an extra field that is a Go identifier.
var extraNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func parseExtraName(s string) (string, bool) {
	return s, extraNamePattern.MatchString(s)
}

func parseFileName(s string) (string, bool) {
	_, ok := parseTrimmed(s)
	return s, ok && !strings.ContainsAny(s, `/\[]:`) && s != "." && s != ".."
}

var settlePattern = regexp.MustCompile(`^[1-9][0-9]{1,3}s$`)

// parseSettle has a lower limit so that the wait can't be turned off.
func parseSettle(s string) (time.Duration, bool) {
	if !settlePattern.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "s"))
	return time.Duration(n) * time.Second, err == nil && n <= 3600
}

func parseDateFormat(s string) (string, bool) {
	// Go reads 1 and 2 with or without a leading zero.
	layout, ok := map[string]string{
		"YYYY-MM-DD": time.DateOnly,
		"MM/DD/YYYY": "1/2/2006",
		"DD/MM/YYYY": "2/1/2006",
	}[s]
	return layout, ok
}
