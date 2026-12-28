// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// The column names and rules follow the CSV bindings of OneRoster 1.1 and 1.2.
//
//	1.1 manifest.csv  https://www.imsglobal.org/node/151096#_Toc480293253
//	1.1 orgs.csv      https://www.imsglobal.org/node/151096#_Toc480293263
//	1.1 users.csv     https://www.imsglobal.org/node/151096#_Toc480293266
//	1.2 manifest.csv  https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv#manifest-csv
//	1.2 orgs.csv      https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv#orgs-csv
//	1.2 roles.csv     https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv#roles-csv
//	1.2 users.csv     https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv#users-csv
//
// enabledUser is not read. It is about access to systems, and some SISs fill it
// from portal logins, so false does not mean that the student left.

const roleStudent = "student"

// deltaColumns must be blank in a bulk file and filled in a delta file:
// https://www.imsglobal.org/node/151096#_Toc480293252
var deltaColumns = []string{"status", "dateLastModified"}

func readOneRoster(files []exportFile, o *config.OneRoster, now time.Time) (contents, error) {
	name, open := LooseFiles, openLoose(files)
	if strings.EqualFold(filepath.Ext(files[0].path), ".zip") {
		f := &files[0]
		name = filepath.Base(f.path)
		var err error
		if f.data, err = read(f.path, f.info); err != nil {
			return contents{}, err
		}
		if open, err = openZip(f.data, maxUnpacked); err != nil {
			return contents{}, err
		}
	}
	// Only the files that are read count. A zip differs each time it is made.
	sum := sha256.New()
	r := &roster{settings: o, today: now.Format(time.DateOnly), open: func(name string) ([]byte, error) {
		data, err := open(name)
		_, _ = fmt.Fprintf(sum, "%s %d\n", name, len(data)) // a hash can't fail
		_, _ = sum.Write(data)
		return data, err
	}}
	// Parsing comes before the check for a repeated export, because it finds out
	// whether the students depend on the day.
	students, err := r.parse()
	if err != nil {
		return contents{}, err
	}
	meaning := struct {
		Settings *config.OneRoster
		Today    string
	}{Settings: o}
	if r.dated {
		meaning.Today = r.today
	}
	settingsHash, err := hashSettings(meaning)
	return contents{name, hex.EncodeToString(sum.Sum(nil)), settingsHash, func() (parsed, error) {
		return parsed{students: students, warnings: r.warnings}, nil
	}}, err
}

// roster reads one OneRoster export.
type roster struct {
	settings *config.OneRoster
	today    string // YYYY-MM-DD, so that dates compare as text
	open     opener

	orgs     map[string]*org
	roles    map[string][]role // student roles by user, in file order; 1.2 only
	dated    bool              // some student role has a date
	warnings []Problem
}

type org struct {
	row    int
	school bool // and not a district or department
	code   string
	used   bool
}

type role struct {
	row        int
	org        string
	primary    bool
	begin, end string // YYYY-MM-DD, or empty
}

func (r *roster) parse() ([]core.Student, error) {
	version, err := r.manifest()
	if err != nil {
		return nil, err
	}
	if err := r.readOrgs(); err != nil {
		return nil, err
	}
	if version == "1.2" {
		if err := r.readRoles(); err != nil {
			return nil, err
		}
	}
	return r.readUsers(version)
}

// read reads one file and rejects the export if anything is wrong with it.
// Finish may add problems that only show once every row is read.
func (r *roster) read(name string, wanted []string, each func(*sheet), finish func(*sheet)) error {
	data, err := r.open(name)
	if err != nil {
		return err
	}
	s := &sheet{file: name}
	if err := s.read(data, wanted, func() { each(s) }); err != nil {
		return err
	}
	if finish != nil {
		finish(s)
	}
	if len(s.problems) > 0 {
		return &Rejection{Problems: s.problems}
	}
	return nil
}

// readBulk is read for a file with a row for each object. It refuses a delta
// file, whatever the manifest says: all students who are not in it would seem
// to be missing.
func (r *roster) readBulk(name string, wanted []string, each func(*sheet), finish func(*sheet)) error {
	var delta error
	err := r.read(name, slices.Concat(deltaColumns, wanted), func(s *sheet) {
		if delta != nil {
			return
		}
		for _, column := range deltaColumns {
			if s.cell(column) != "" {
				delta = &Rejection{Problems: []Problem{{s.file, s.row, column,
					"is filled in, which means a delta export with only recent changes; set the SIS to make a bulk export"}}}
				return
			}
		}
		each(s)
	}, finish)
	if delta != nil {
		return delta
	}
	return err
}

func (r *roster) manifest() (version string, err error) {
	const file, property, value = "manifest.csv", "propertyName", "value"
	properties := map[string]string{}
	err = r.read(file, []string{property, value}, func(s *sheet) {
		name := s.cell(property)
		if _, found := properties[name]; found {
			s.add(property, "is in the file more than once")
		}
		properties[name] = s.cell(value)
	}, nil)
	if err != nil {
		return "", err
	}
	version = properties["oneroster.version"]
	needed := []string{"orgs", "users"}
	switch version {
	case "1.1":
	case "1.2":
		needed = append(needed, "roles")
	default:
		return "", inFile(file, reject("oneroster.version must be 1.1 or 1.2"))
	}
	for _, name := range needed {
		switch properties["file."+name] {
		case "bulk":
		case "delta":
			return "", inFile(file, reject("%s.csv is a delta export, which has only recent changes; set the SIS to make a bulk export", name))
		case "absent":
			return "", inFile(file, reject("%s.csv is marked absent, but it is needed", name))
		default:
			return "", inFile(file, reject("file.%s must be bulk", name))
		}
	}
	return version, nil
}

func (r *roster) readOrgs() error {
	r.orgs = map[string]*org{}
	return r.readBulk("orgs.csv", []string{"sourcedId", "type", "identifier"}, func(s *sheet) {
		id := s.cell("sourcedId")
		if id == "" {
			s.add("sourcedId", "is blank")
		} else if first := r.orgs[id]; first != nil {
			s.add("sourcedId", fmt.Sprintf("is the same as in row %d", first.row))
		} else {
			r.orgs[id] = &org{row: s.row, school: s.cell("type") == "school", code: s.cell("identifier")}
		}
	}, nil)
}

func (r *roster) readRoles() error {
	r.roles = map[string][]role{}
	wanted := []string{"userSourcedId", "roleType", "role", "beginDate", "endDate", "orgSourcedId"}
	return r.readBulk("roles.csv", wanted, func(s *sheet) {
		if s.cell("role") != roleStudent {
			return
		}
		user := s.needed("userSourcedId")
		roleType := s.cell("roleType")
		if roleType != "primary" && roleType != "secondary" {
			s.add("roleType", "must be primary or secondary")
		}
		v := role{s.row, r.orgID(s, "orgSourcedId", s.needed("orgSourcedId")), roleType == "primary", date(s, "beginDate"), date(s, "endDate")}
		if v.begin != "" && v.end != "" && v.end < v.begin {
			s.add("endDate", "is before beginDate")
		}
		r.dated = r.dated || v.begin != "" || v.end != ""
		r.roles[user] = append(r.roles[user], v)
	}, nil)
}

// orgID checks that an ID which is not blank is in orgs.csv, and returns it.
func (r *roster) orgID(s *sheet, column, id string) string {
	if id != "" && r.orgs[id] == nil {
		s.add(column, "refers to an organization that is not in orgs.csv")
	}
	return id
}

func date(s *sheet, column string) string {
	text := s.cell(column)
	if text == "" {
		return ""
	}
	if _, err := time.Parse(time.DateOnly, text); err != nil {
		s.add(column, "is not a date such as 2027-06-04")
		return ""
	}
	return text
}

func (r *roster) readUsers(version string) ([]core.Student, error) {
	const file = "users.csv"
	key := r.settings.StudentKey
	wanted := []string{"sourcedId", "givenName", "familyName", "middleName", "grades", key.Column}
	if version == "1.1" {
		wanted = append(wanted, "role", "orgSourcedIds")
	} else {
		wanted = append(wanted, "preferredGivenName", "primaryOrgSourcedId")
	}

	var students []core.Student
	users, numbers := map[string]int{}, map[string]int{}
	err := r.readBulk(file, wanted, func(s *sheet) {
		id := s.cell("sourcedId")
		if version == "1.1" && s.cell("role") != roleStudent || version == "1.2" && r.roles[id] == nil {
			return
		}
		before := len(s.problems)
		if s.needed("sourcedId") != "" {
			if first, found := users[id]; found {
				s.add("sourcedId", fmt.Sprintf("is the same as in row %d", first))
			}
			users[id] = s.row
		}
		student := core.Student{
			StudentNumber: r.number(s, numbers),
			Status:        core.StatusActive,
			First:         s.needed("givenName"),
			Middle:        s.cell("middleName"),
			Last:          s.needed("familyName"),
			Grade:         r.grade(s),
		}
		if version == "1.1" {
			student.School = r.schoolFromList(s)
		} else {
			student.Preferred = s.cell("preferredGivenName")
			r.applyRoles(s, r.roles[id], &student)
		}
		// The checks above should leave nothing for this one to find, except a
		// school without a code, which is reported once below.
		if student.School != "" && len(s.problems) == before {
			if err := student.Validate(); err != nil {
				s.add("", err.Error())
			}
		}
		students = append(students, student)
	}, func(s *sheet) {
		s.problems = append(s.problems, r.problemsAcrossFiles(users)...)
	})
	if err != nil {
		return nil, err
	}
	if len(students) == 0 {
		return nil, inFile(file, reject("the export has no students"))
	}
	return students, nil
}

// problemsAcrossFiles finds schools without a code, and roles without a user.
// It warns about schools that share a code.
func (r *roster) problemsAcrossFiles(users map[string]int) []Problem {
	var problems []Problem
	codes := map[string]int{}
	for _, o := range slices.SortedFunc(maps.Values(r.orgs), func(a, b *org) int { return a.row - b.row }) {
		if !o.used {
			continue
		}
		if o.code == "" {
			problems = append(problems, Problem{"orgs.csv", o.row, "identifier", "is blank, but it is the code of a school with students"})
		} else if first, found := codes[o.code]; found {
			r.warnings = append(r.warnings, Problem{"orgs.csv", o.row, "identifier",
				fmt.Sprintf("is the same as in row %d, so students of both schools are treated as one school", first)})
		} else {
			codes[o.code] = o.row
		}
	}
	for user, roles := range r.roles {
		if _, found := users[user]; !found {
			problems = append(problems, Problem{"roles.csv", roles[0].row, "userSourcedId", "refers to a student who is not in users.csv"})
		}
	}
	slices.SortFunc(problems, func(a, b Problem) int {
		if a.File != b.File {
			return strings.Compare(a.File, b.File)
		}
		return a.Row - b.Row
	})
	return problems
}

func (r *roster) number(s *sheet, seen map[string]int) string {
	key := r.settings.StudentKey
	number := s.needed(key.Column)
	if number == "" {
		return ""
	}
	if key.Column == config.KeyUserIDs {
		var problem string
		if number, problem = typedID(number, key.Type); problem != "" {
			s.add(key.Column, problem)
			return ""
		}
	}
	s.checkNumber(key.Column, number, seen)
	return number
}

// typedID picks one ID from a list such as {SIS:001001},{LDAP:asmith}.
func typedID(list, idType string) (id, problem string) {
	for rest := list; rest != ""; {
		body, after, closed := strings.Cut(rest, "}")
		body, opened := strings.CutPrefix(body, "{")
		name, value, typed := strings.Cut(body, ":")
		after = strings.TrimSpace(after)
		next, comma := strings.CutPrefix(after, ",")
		rest = strings.TrimSpace(next)
		if !opened || !closed || !typed || comma != (rest != "") || (after != "" && !comma) {
			return "", "is not a list such as {SIS:001001},{LDAP:asmith}"
		}
		if strings.TrimSpace(name) != idType {
			continue
		}
		value = strings.TrimSpace(value)
		if id != "" && id != value {
			return "", "has two different IDs of the type in source.student_key"
		}
		id = value
	}
	if id == "" {
		return "", "has no ID of the type in source.student_key"
	}
	return id, ""
}

func (r *roster) grade(s *sheet) core.Grade {
	const column = "grades"
	var grade core.Grade
	for _, text := range list(s.needed(column)) {
		next, known := r.settings.Grades[text]
		if !known {
			var err error
			if next, err = core.ParseGrade(text); err != nil {
				s.add(column, err.Error()+", or add the value to source.values.grade")
				return core.Grade{}
			}
		}
		if grade.Valid() && next != grade {
			s.add(column, "has two different grades")
			return core.Grade{}
		}
		grade = next
	}
	return grade
}

// list splits a cell with several values and drops the blank ones.
func list(cell string) []string {
	var out []string
	for text := range strings.SplitSeq(cell, ",") {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

const noSchool = "refers to no organization of type school"

func (r *roster) schoolFromList(s *sheet) string {
	const column = "orgSourcedIds"
	var schools []string
	ids := list(s.needed(column))
	for _, id := range ids {
		schools = r.addSchool(schools, r.orgID(s, column, id))
	}
	if len(schools) == 0 {
		if len(ids) > 0 {
			s.add(column, noSchool)
		}
		return ""
	}
	if len(schools) > 1 {
		r.warnSchools(s, len(schools), "the first one listed was used, because version 1.1 can't mark the primary one")
	}
	return r.code(schools[0])
}

// addSchool adds an organization once, if it is a school.
func (r *roster) addSchool(schools []string, id string) []string {
	if o := r.orgs[id]; o != nil && o.school && !slices.Contains(schools, id) {
		return append(schools, id)
	}
	return schools
}

func (r *roster) warnSchools(s *sheet, count int, used string) {
	r.warnings = append(r.warnings, Problem{s.file, s.row, "", fmt.Sprintf("the student has %d schools; %s", count, used)})
}

func (r *roster) code(id string) string {
	o := r.orgs[id]
	o.used = true
	if code, ok := r.settings.SchoolCodes[o.code]; ok {
		return code
	}
	return o.code
}

// applyRoles sets the school, and the status that follows from the dates.
func (r *roster) applyRoles(s *sheet, roles []role, student *core.Student) {
	roles = slices.DeleteFunc(slices.Clone(roles), func(v role) bool { o := r.orgs[v.org]; return o == nil || !o.school })
	if len(roles) == 0 {
		s.add("sourcedId", "belongs to a student whose roles in roles.csv have no organization of type school")
		return
	}
	// A role starts on beginDate and is over on endDate.
	var current, later []role
	for _, v := range roles {
		switch {
		case v.end != "" && v.end <= r.today:
		case v.begin > r.today:
			later = append(later, v)
		default:
			current = append(current, v)
		}
	}
	switch {
	case current != nil:
		roles = current
	case later != nil:
		student.Status = core.StatusPreEnrolled
		first := slices.MinFunc(later, func(a, b role) int { return strings.Compare(a.begin, b.begin) }).begin
		roles = slices.DeleteFunc(later, func(v role) bool { return v.begin != first })
	default:
		student.Status = core.StatusInactive
		last := slices.MaxFunc(roles, func(a, b role) int { return strings.Compare(a.end, b.end) }).end
		roles = slices.DeleteFunc(roles, func(v role) bool { return v.end != last })
		if exit, err := time.Parse(time.DateOnly, last); err == nil { // date has checked it
			student.ExitDate = &exit
		}
	}

	var schools, primary []string
	for _, v := range roles {
		schools = r.addSchool(schools, v.org)
		if v.primary {
			primary = r.addSchool(primary, v.org)
		}
	}
	marked := r.orgID(s, "primaryOrgSourcedId", s.cell("primaryOrgSourcedId"))
	school, how := schools[0], "the first one listed was used, because none is marked as primary"
	switch {
	case r.addSchool(nil, marked) != nil:
		schools = r.addSchool(schools, marked)
		school, how = marked, "the one in primaryOrgSourcedId was used"
	case len(primary) == 1:
		school, how = primary[0], "the one with the primary role was used"
	case len(primary) > 1:
		// The standard allows one primary role in each organization.
		school, how = primary[0], "the first one with a primary role was used"
	}
	if len(schools) > 1 {
		r.warnSchools(s, len(schools), how)
	}
	student.School = r.code(school)
}
