// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func oneRosterSource(t *testing.T, column, idType string) config.Source {
	t.Helper()
	return config.Source{
		Type: config.SourceOneRoster, Path: t.TempDir(), AfterImport: config.AfterImportDelete,
		OneRoster: &config.OneRoster{StudentKey: config.StudentKey{Column: column, Type: idType}},
	}
}

type entry struct{ name, text string }

func zipOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		f, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(e.text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func oneRosterExport(t *testing.T, students []core.Student, format devdata.Format, fault devdata.Fault) []entry {
	t.Helper()
	out, err := devdata.Export(students, format, fault)
	if err != nil {
		t.Fatal(err)
	}
	var entries []entry
	for _, f := range out {
		entries = append(entries, entry{f.Name, string(f.Data)})
	}
	return entries
}

func putAll(t *testing.T, folder string, entries []entry) {
	t.Helper()
	for _, e := range entries {
		put(t, folder, e.name, []byte(e.text))
	}
}

func savedStudents(t *testing.T, db *store.Store) []core.Student {
	t.Helper()
	var out []core.Student
	for _, s := range snapshotOf(t, db).students {
		out = append(out, s.Student)
	}
	return out
}

// OneRoster has no graduation year, and 1.1 has no preferred name. devdata puts
// only active students in a OneRoster export.
func TestOneRosterMatchesMappedFormat(t *testing.T) {
	students := generated(t, 500)
	mapped, db := newSource(t, mappedColumns()), newDB(t)
	put(t, mapped.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
	mustRun(t, db, mapped)
	fromMapped := savedStudents(t, db)

	for _, format := range []devdata.Format{devdata.FormatOneRoster11, devdata.FormatOneRoster12} {
		var want []core.Student
		preferred := 0
		for _, s := range fromMapped {
			if s.Status != core.StatusActive {
				continue
			}
			s.GradYear = 0
			if format == devdata.FormatOneRoster11 {
				s.Preferred = ""
			}
			if s.Preferred != "" {
				preferred++
			}
			want = append(want, s)
		}
		if len(want) < 100 || (format == devdata.FormatOneRoster12 && preferred == 0) {
			t.Fatalf("%s: only %d students and %d preferred names to compare", format, len(want), preferred)
		}
		entries := oneRosterExport(t, students, format, devdata.FaultNone)
		for _, key := range []config.StudentKey{{Column: config.KeyIdentifier}, {Column: config.KeyUserIDs, Type: "SIS"}} {
			for _, zipped := range []bool{false, true} {
				src, db := oneRosterSource(t, key.Column, key.Type), newDB(t)
				if zipped {
					put(t, src.Path, "Export.ZIP", zipOf(t, entries...))
				} else {
					putAll(t, src.Path, entries)
				}
				report := mustRun(t, db, src)
				if got := savedStudents(t, db); !reflect.DeepEqual(got, want) {
					t.Errorf("%s, %s, zipped %v: got %d students that differ from the %d wanted", format, key.Column, zipped, len(got), len(want))
				}
				if len(report.Warnings) != 0 {
					t.Errorf("%s: warnings %v", format, report.Warnings)
				}
				if left := files(t, src.Path); left != nil {
					t.Errorf("%s: files left: %v", format, left)
				}
			}
		}
	}
}

func TestOneRosterFaultsAreRejected(t *testing.T) {
	for _, format := range []devdata.Format{devdata.FormatOneRoster11, devdata.FormatOneRoster12} {
		for _, fault := range devdata.Faults() {
			t.Run(fmt.Sprintf("%s %v", format, fault), func(t *testing.T) {
				src, db := oneRosterSource(t, config.KeyIdentifier, ""), newDB(t)
				putAll(t, src.Path, oneRosterExport(t, generated(t, 100), format, devdata.FaultNone))
				mustRun(t, db, src)
				putAll(t, src.Path, oneRosterExport(t, generated(t, 100), format, fault))
				before := files(t, src.Path)
				_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
				if len(rejection(t, err).Problems) == 0 {
					t.Error("no problems given")
				}
				if after := files(t, src.Path); !slices.Equal(after, before) {
					t.Errorf("files changed from %v to %v", before, after)
				}
			})
		}
	}
}

// small11 and small12 are exports with one student, to be changed by a test.
func small11() map[string]string {
	return map[string]string{
		"manifest.csv": "propertyName,value\nmanifest.version,1.0\noneroster.version,1.1\nfile.orgs,bulk\nfile.users,bulk\nfile.classes,absent\n",
		"orgs.csv":     orgRows,
		"users.csv": "sourcedId,status,dateLastModified,enabledUser,orgSourcedIds,role,username,userIds,givenName,familyName,middleName,identifier,grades\n" +
			"t1,,,true,hs,teacher,zteach,,Ztess,Zteacher,,900,\n" +
			"u1,,,false,\"hs\",student,zuser,\"{LDAP:zuser}, {SIS:0012}\",Zalex,Zsmith,Q,0012,09\n",
	}
}

const orgRows = "sourcedId,status,dateLastModified,name,type,identifier,parentSourcedId\n" +
	"d,,,District,district,1,\n" +
	"es,,,Elementary,school,100,d\n" +
	"hs,,,High,school,300,d\n" +
	"nocode,,,New,school,,d\n" +
	"twin,,,Twin,school,300,d\n"

func small12() map[string]string {
	return map[string]string{
		"manifest.csv": "propertyName,value\noneroster.version,1.2\nfile.orgs,bulk\nfile.users,bulk\nfile.roles,bulk\n",
		"orgs.csv":     orgRows,
		"users.csv": "sourcedId,status,dateLastModified,userIds,givenName,familyName,middleName,identifier,grades,preferredGivenName,primaryOrgSourcedId\n" +
			"t1,,,,Ztess,Zteacher,,900,,,\n" +
			"u1,,,,Zalex,Zsmith,,0012,09,Zal,PRIMARY\n",
		"roles.csv": "sourcedId,status,dateLastModified,userSourcedId,roleType,role,beginDate,endDate,orgSourcedId\n" +
			"r0,,,t1,primary,teacher,,,hs\n",
	}
}

func parseRoster(t *testing.T, files map[string]string, o *config.OneRoster) ([]core.Student, []Problem, error) {
	t.Helper()
	r := &roster{settings: o, today: "2026-12-28", open: func(name string) ([]byte, error) {
		text, found := files[name]
		if !found {
			return nil, missingFile(name)
		}
		return []byte(text), nil
	}}
	students, err := r.parse()
	return students, r.warnings, err
}

func byIdentifier() *config.OneRoster {
	return &config.OneRoster{StudentKey: config.StudentKey{Column: config.KeyIdentifier}}
}

func TestOneRosterStudentKey(t *testing.T) {
	for key, want := range map[config.StudentKey]string{
		{Column: config.KeyIdentifier}:            "0012",
		{Column: config.KeySourcedID}:             "u1",
		{Column: config.KeyUserIDs, Type: "SIS"}:  "0012",
		{Column: config.KeyUserIDs, Type: "LDAP"}: "zuser",
	} {
		students, warnings, err := parseRoster(t, small11(), &config.OneRoster{StudentKey: key})
		if err != nil {
			t.Fatal(err)
		}
		// The teacher is left out, and enabledUser false changes nothing.
		if len(students) != 1 || students[0].StudentNumber != want || students[0].Status != core.StatusActive || warnings != nil {
			t.Errorf("%v: got %+v, warnings %v", key, students, warnings)
		}
	}
}

func TestOneRosterTranslations(t *testing.T) {
	files := small11()
	files["users.csv"] = strings.Replace(files["users.csv"], "0012,09", `0012,"TK, TK"`, 1)
	o := byIdentifier()
	o.Grades = map[string]core.Grade{"TK": grade("PK")}
	o.SchoolCodes = map[string]string{"300": "high"}
	students, _, err := parseRoster(t, files, o)
	if err != nil {
		t.Fatal(err)
	}
	if students[0].Grade != grade("PK") || students[0].School != "high" {
		t.Errorf("got %+v", students[0])
	}
}

func TestSeveralSchoolsIn11(t *testing.T) {
	for list, want := range map[string]string{"es,hs": "100", "hs,es": "300", "d, hs, es": "300"} {
		files := small11()
		files["users.csv"] = strings.Replace(files["users.csv"], `false,"hs"`, `false,"`+list+`"`, 1)
		for range 5 {
			students, warnings, err := parseRoster(t, files, byIdentifier())
			if err != nil {
				t.Fatal(err)
			}
			if students[0].School != want {
				t.Errorf("%s: school %s, want %s", list, students[0].School, want)
			}
			if len(warnings) != 1 || warnings[0].Row != 3 || !strings.Contains(warnings[0].Message, "2 schools") {
				t.Errorf("%s: warnings %v", list, warnings)
			}
		}
	}
}

func TestSchoolsThatShareACode(t *testing.T) {
	files := small11()
	files["users.csv"] = strings.Replace(files["users.csv"], `false,"hs"`, `false,twin`, 1) +
		"u2,,,true,hs,student,b,,Zb,Zb,,0013,09\n"
	_, warnings, err := parseRoster(t, files, byIdentifier())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0].String() != "orgs.csv, row 6, column identifier: is the same as in row 4, so students of both schools are treated as one school" {
		t.Errorf("warnings %v", warnings)
	}
}

// Today is 2026-12-28. Each role is roleType, beginDate, endDate, orgSourcedId.
func TestRolesIn12(t *testing.T) {
	const active, later, left = core.StatusActive, core.StatusPreEnrolled, core.StatusInactive
	tests := []struct {
		name    string
		primary string // primaryOrgSourcedId
		roles   []string
		school  string
		status  core.Status
		exit    string
		warning string
	}{
		{"one role", "", []string{"primary,,,hs"}, "300", active, "", ""},
		{"primary role is second", "", []string{"secondary,,,es", "primary,,,hs"}, "300", active, "", "the primary role was used"},
		{"marked organization wins", "es", []string{"primary,,,hs", "secondary,,,es"}, "100", active, "", "primaryOrgSourcedId was used"},
		{"marked organization is the district", "d", []string{"secondary,,,es", "primary,,,hs"}, "300", active, "", "the primary role was used"},
		{"marked school without a role", "es", []string{"primary,,,hs"}, "100", active, "", "2 schools"},
		{"two primary roles", "", []string{"primary,,,es", "primary,,,hs"}, "100", active, "", "first one with a primary role"},
		{"no primary role", "", []string{"secondary,,,es", "secondary,,,hs"}, "100", active, "", "none is marked"},
		{"two roles at one school", "", []string{"primary,,,hs", "secondary,,,hs"}, "300", active, "", ""},
		{"district role is ignored", "", []string{"primary,,,d", "secondary,,,hs"}, "300", active, "", ""},
		{"starts today", "", []string{"primary,2026-12-28,2027-06-04,hs"}, "300", active, "", ""},
		{"starts tomorrow", "", []string{"primary,2026-12-29,,hs"}, "300", later, "", ""},
		{"ends tomorrow", "", []string{"primary,,2026-12-29,hs"}, "300", active, "", ""},
		{"ended today", "", []string{"primary,,2026-12-28,hs"}, "300", left, "2026-12-28", ""},
		{"moved school", "", []string{"primary,,2026-10-01,es", "primary,2026-10-01,,hs"}, "300", active, "", ""},
		{"will move school", "", []string{"primary,,2027-01-04,es", "primary,2027-01-04,,hs"}, "100", active, "", ""},
		{"left two schools", "", []string{"primary,,2026-12-01,hs", "primary,,2026-10-01,es"}, "300", left, "2026-12-01", ""},
		{"starts at two schools", "", []string{"primary,2027-02-01,,es", "primary,2027-01-04,,hs"}, "300", later, "", ""},
		{"left, then returns", "", []string{"primary,,2026-10-01,es", "primary,2027-01-04,,hs"}, "300", later, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := small12()
			files["users.csv"] = strings.Replace(files["users.csv"], "PRIMARY", tt.primary, 1)
			for _, role := range tt.roles {
				cells := strings.Split(role, ",")
				files["roles.csv"] += "r,,,u1," + cells[0] + ",student," + strings.Join(cells[1:], ",") + "\n"
			}
			students, warnings, err := parseRoster(t, files, byIdentifier())
			if err != nil {
				t.Fatal(err)
			}
			if len(students) != 1 {
				t.Fatalf("got %d students", len(students))
			}
			s, exit := students[0], ""
			if s.ExitDate != nil {
				exit = s.ExitDate.Format(time.DateOnly)
			}
			if s.School != tt.school || s.Status != tt.status || exit != tt.exit || s.Preferred != "Zal" {
				t.Errorf("got %+v, exit %q", s, exit)
			}
			if (tt.warning == "") != (warnings == nil) || (warnings != nil && !strings.Contains(warnings[0].Message, tt.warning)) {
				t.Errorf("warnings = %v, want %q", warnings, tt.warning)
			}
		})
	}
}

func TestOneRosterRejections(t *testing.T) {
	const student12 = "r1,,,u1,primary,student,,,hs\n"
	tests := []struct {
		name     string
		version  string
		file     string
		old, new string // old is replaced once; if it is empty, new is appended
		want     string
	}{
		{"delta manifest", "1.1", "manifest.csv", "file.users,bulk", "file.users,delta", "manifest.csv: users.csv is a delta export, which has only recent changes; set the SIS to make a bulk export"},
		{"delta roles", "1.2", "manifest.csv", "file.roles,bulk", "file.roles,delta", "roles.csv is a delta export"},
		{"absent file", "1.1", "manifest.csv", "file.orgs,bulk", "file.orgs,absent", "orgs.csv is marked absent"},
		{"unknown mode", "1.1", "manifest.csv", "file.orgs,bulk", "file.orgs,Zfull", "file.orgs must be bulk"},
		{"no mode", "1.1", "manifest.csv", "file.orgs,bulk\n", "", "file.orgs must be bulk"},
		{"other version", "1.1", "manifest.csv", "version,1.1", "version,Z2", "oneroster.version must be 1.1 or 1.2"},
		{"repeated property", "1.1", "manifest.csv", "", "file.users,bulk\n", "row 7, column propertyName: is in the file more than once"},
		{"filled status", "1.1", "users.csv", "u1,,", "u1,active,", "users.csv, row 3, column status: is filled in, which means a delta export"},
		{"filled status of a teacher", "1.1", "users.csv", "t1,,", "t1,tobedeleted,", "users.csv, row 2, column status"},
		{"filled date", "1.2", "roles.csv", "r0,,,", "r0,,2026-12-01T00:00:00.000Z,", "roles.csv, row 2, column dateLastModified"},
		{"filled status in orgs", "1.1", "orgs.csv", "d,,", "d,active,", "orgs.csv, row 2, column status"},
		{"no school in the list", "1.1", "users.csv", `"hs"`, "d", "no organization of type school"},
		{"blank school list", "1.1", "users.csv", `"hs"`, "", "column orgSourcedIds: is blank"},
		{"unknown school", "1.1", "users.csv", `"hs"`, `"hs,Zmissing"`, "not in orgs.csv"},
		{"school without a code", "1.1", "users.csv", `"hs"`, "nocode", "orgs.csv, row 5, column identifier: is blank"},
		{"repeated school", "1.1", "orgs.csv", "", "hs,,,Again,school,300,\n", "orgs.csv, row 7, column sourcedId: is the same as in row 4"},
		{"two grades", "1.1", "users.csv", "0012,09", `0012,"09,10"`, "column grades: has two different grades"},
		{"unknown grade", "1.1", "users.csv", "0012,09", "0012,TK", "source.values.grade"},
		{"blank grade", "1.1", "users.csv", "0012,09", "0012,", "column grades: is blank"},
		{"only a comma in grades", "1.1", "users.csv", "0012,09", `0012,","`, "grade"},
		{"blank key", "1.1", "users.csv", "0012,09", ",09", "column identifier: is blank"},
		{"blank name", "1.1", "users.csv", "Zalex", "", "column givenName: is blank"},
		{"repeated number", "1.1", "users.csv", "", "u2,,,true,hs,student,b,,Zb,Zb,,0012,09\n", "row 4, column identifier: has the same student number as row 3"},
		{"repeated user", "1.1", "users.csv", "", "u1,,,true,hs,student,b,,Zb,Zb,,0013,09\n", "row 4, column sourcedId: is the same as in row 3"},
		{"header in other case", "1.1", "users.csv", "givenName", "GivenName", "column givenName: this column is missing"},
		{"no students", "1.1", "users.csv", ",student,", ",parent,", "no students"},
		{"no roles for students", "1.2", "roles.csv", student12, "", "no students"},
		{"role without a user", "1.2", "roles.csv", "", "r2,,,Zu9,primary,student,,,hs\n", "roles.csv, row 4, column userSourcedId: refers to a student who is not in users.csv"},
		{"role type", "1.2", "roles.csv", "u1,primary", "u1,Zmain", "must be primary or secondary"},
		{"role date", "1.2", "roles.csv", "student,,", "student,12/01/2026,", "column beginDate: is not a date"},
		{"role ends too early", "1.2", "roles.csv", "student,,", "student,2026-12-02,2026-12-01", "endDate: is before beginDate"},
		{"role at an unknown school", "1.2", "roles.csv", "student,,,hs", "student,,,Zx", "column orgSourcedId: refers to an organization"},
		{"role at the district", "1.2", "roles.csv", "student,,,hs", "student,,,d", "no organization of type school"},
		{"unknown primary organization", "1.2", "users.csv", "PRIMARY", "Zx", "column primaryOrgSourcedId: refers to an organization"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := small11()
			if tt.version == "1.2" {
				files = small12()
				files["roles.csv"] += student12
			}
			if tt.old == "" {
				files[tt.file] += tt.new
			} else {
				if !strings.Contains(files[tt.file], tt.old) {
					t.Fatal("the test changes nothing")
				}
				files[tt.file] = strings.Replace(files[tt.file], tt.old, tt.new, 1)
			}
			if tt.new != "Zx" || tt.file != "users.csv" {
				files["users.csv"] = strings.Replace(files["users.csv"], "PRIMARY", "", 1)
			}
			_, _, err := parseRoster(t, files, byIdentifier())
			text := rejection(t, err).Error()
			if !strings.Contains(text, tt.want) {
				t.Errorf("err = %s\nwant %q", text, tt.want)
			}
			for _, cell := range []string{"Zal", "Zsmith", "0012", "Zfull", "Z2", "Zm", "Zu9", "Zx"} {
				if strings.Contains(text, cell) {
					t.Errorf("the error repeats the cell %s: %s", cell, text)
				}
			}
		})
	}
	for _, name := range []string{"manifest.csv", "orgs.csv", "users.csv", "roles.csv"} {
		files := small12()
		delete(files, name)
		_, _, err := parseRoster(t, files, byIdentifier())
		if r := rejection(t, err); !strings.Contains(r.Error(), name+" is missing from the export") {
			t.Error(err)
		}
	}
}

func TestTypedID(t *testing.T) {
	const badList, none, two = "is not a list", "has no ID", "two different"
	for list, want := range map[string]string{
		"{SIS:1}": "1", "{A:b:c},{SIS: 01 }": "01", "{SIS:1},{SIS:1}": "1", "{SIS:a,b}": "a,b",
		"{sis:1}": none, "{SIS:}": none, "{SIS:1},{SIS:2}": two,
		"1": badList, "SIS:1": badList, "{SIS:1": badList, "{SIS}": badList, "{SIS:1},": badList, "{SIS:1}{A:2}": badList,
	} {
		id, problem := typedID(list, "SIS")
		if id != want && (problem == "" || !strings.Contains(problem, want)) {
			t.Errorf("typedID(%s) = %q, %q, want %q", list, id, problem, want)
		}
	}
}

func TestUnsafeZipFiles(t *testing.T) {
	good := oneRosterExport(t, generated(t, 50), devdata.FormatOneRoster11, devdata.FaultNone)
	tests := map[string]struct {
		data []byte
		want string
	}{
		"absolute path":         {zipOf(t, append(good, entry{"/etc/users.csv", "x"})...), "absolute path"},
		"Windows absolute path": {zipOf(t, append(good, entry{`C:\users.csv`, "x"})...), "absolute path"},
		"Windows share":         {zipOf(t, append(good, entry{`\\host\users.csv`, "x"})...), "absolute path"},
		"parent path":           {zipOf(t, append(good, entry{"../users.csv", "x"})...), "parent folder"},
		"hidden parent path":    {zipOf(t, append(good, entry{"a/../../users.csv", "x"})...), "parent folder"},
		"Windows parent path":   {zipOf(t, append(good, entry{`..\users.csv`, "x"})...), "parent folder"},
		"folder":                {zipOf(t, entry{"export/users.csv", "x"}), "in a folder"},
		"repeated file":         {zipOf(t, append(good, entry{"USERS.csv", "x"})...), "same name"},
		"cut off":               {zipOf(t, good...)[:100], "damaged or cut off"},
		"not a zip":             {[]byte("sourcedId"), "damaged or cut off"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			src, db := oneRosterSource(t, config.KeyIdentifier, ""), newDB(t)
			put(t, src.Path, "export.zip", tt.data)
			_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
			if r := rejection(t, err); !strings.Contains(r.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if got := files(t, src.Path); !slices.Equal(got, []string{"export.zip"}) {
				t.Errorf("files = %v", got)
			}
		})
	}
}

func TestZipSizeLimit(t *testing.T) {
	// Two files of 600 bytes that shrink to almost nothing.
	data := zipOf(t, entry{"users.csv", strings.Repeat("a", 600)}, entry{"notes.txt", strings.Repeat("a", 600)})
	if _, err := openZip(data, 1199); err == nil || !strings.Contains(err.Error(), "unpacks to more than") {
		t.Errorf("one byte over the limit: %v", err)
	}
	open, err := openZip(data, 1200)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := open("users.csv"); err != nil || len(text) != 600 {
		t.Errorf("read %d bytes (%v)", len(text), err)
	}
}

// A zip can claim that a large file is small.
func TestZipThatHidesItsSize(t *testing.T) {
	data := zipOf(t, entry{"users.csv", strings.Repeat("a", 100_000)})
	directory := bytes.LastIndex(data, []byte("PK\x01\x02"))
	copy(data[directory+24:], []byte{10, 0, 0, 0}) // the unpacked size
	open, err := openZip(data, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := open("users.csv"); err == nil {
		t.Errorf("read %d bytes, want an error", len(text))
	}
}

func TestWhichOneRosterFiles(t *testing.T) {
	good := oneRosterExport(t, generated(t, 50), devdata.FormatOneRoster11, devdata.FaultNone)
	src := oneRosterSource(t, config.KeyIdentifier, "")
	reject := func(want string) {
		t.Helper()
		_, err := Run(t.Context(), newDB(t), src, time.UTC, fivePercent)
		if r := rejection(t, err); !strings.Contains(r.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	put(t, src.Path, "a.zip", zipOf(t, good...))
	put(t, src.Path, "b.zip", zipOf(t, good...))
	reject("2 zip files")
	if err := os.Remove(filepath.Join(src.Path, "b.zip")); err != nil {
		t.Fatal(err)
	}
	putAll(t, src.Path, good)
	reject("both a zip file and loose")
}

func TestLooseFilesAreCleared(t *testing.T) {
	for _, after := range []config.AfterImport{config.AfterImportDelete, config.AfterImportArchive} {
		src, db := oneRosterSource(t, config.KeyIdentifier, ""), newDB(t)
		src.AfterImport, src.ArchivePath = after, filepath.Join(t.TempDir(), "old")
		putAll(t, src.Path, oneRosterExport(t, generated(t, 50), devdata.FormatOneRoster11, devdata.FaultNone))
		put(t, src.Path, "demographics.csv", []byte("not read, but part of the export"))
		put(t, src.Path, "notes.csv", []byte("not part of the export"))
		mustRun(t, db, src)
		if got := files(t, src.Path); !slices.Equal(got, []string{"notes.csv"}) {
			t.Errorf("%s: left %v", after, got)
		}
		if after == config.AfterImportArchive {
			if got := files(t, src.ArchivePath); len(got) != 4 {
				t.Errorf("archived %v, want 4 files", got)
			}
		}
	}
}

// Making the same zip again changes its bytes, but not the students.
func TestSameOneRosterExportIsSkipped(t *testing.T) {
	good := oneRosterExport(t, generated(t, 50), devdata.FormatOneRoster12, devdata.FaultNone)
	src, db := oneRosterSource(t, config.KeyIdentifier, ""), newDB(t)
	put(t, src.Path, "a.zip", zipOf(t, good...))
	if mustRun(t, db, src).Skipped {
		t.Error("the first import was skipped")
	}
	put(t, src.Path, "b.zip", zipOf(t, append(good, entry{"classes.csv", "x"})...))
	if !mustRun(t, db, src).Skipped {
		t.Error("the same students were imported again")
	}
	src.OneRoster.SchoolCodes = map[string]string{"300": "high"}
	put(t, src.Path, "c.zip", zipOf(t, good...))
	if mustRun(t, db, src).Skipped {
		t.Error("changed settings were ignored")
	}
}

// A role that starts later must take effect on its day, in the district's time
// zone, even if the export has not changed.
func TestRoleDatesTakeEffect(t *testing.T) {
	export := small12()
	export["users.csv"] = strings.Replace(export["users.csv"], "PRIMARY", "", 1)
	export["roles.csv"] += "r1,,,u1,primary,student,2027-01-04,,hs\n"
	open := func(now string) contents {
		t.Helper()
		folder := t.TempDir()
		for name, text := range export {
			put(t, folder, name, []byte(text))
		}
		files, err := findOneRoster(folder)
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, now)
		if err != nil {
			t.Fatal(err)
		}
		zone, err := time.LoadLocation("America/Detroit")
		if err != nil {
			t.Fatal(err)
		}
		in, err := readOneRoster(files, byIdentifier(), at.In(zone))
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	status := func(in contents) core.Status {
		out, _ := in.parse()
		return out.students[0].Status
	}
	// 04:00 UTC is still January 3 in Detroit.
	before, sameDay, after := open("2027-01-04T04:00:00Z"), open("2027-01-03T12:00:00Z"), open("2027-01-04T12:00:00Z")
	if status(before) != core.StatusPreEnrolled || status(after) != core.StatusActive {
		t.Errorf("status %s, then %s", status(before), status(after))
	}
	if before.mappingHash != sameDay.mappingHash || before.mappingHash == after.mappingHash || before.fileHash != after.fileHash {
		t.Error("the export must be read again on another day, and only then")
	}
	export["roles.csv"] = strings.Replace(export["roles.csv"], "2027-01-04", "", 1)
	if open("2027-01-04T12:00:00Z").mappingHash != open("2027-01-05T12:00:00Z").mappingHash {
		t.Error("an export without dates does not depend on the day")
	}
}

// A file that arrives while the others are settled starts the wait again.
func TestLooseFilesSettleTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		folder := t.TempDir()
		put(t, folder, "users.csv", []byte("a"))
		look := func() ([]exportFile, error) { return findOneRoster(folder) }
		start := time.Now()
		done := make(chan []exportFile)
		go func() {
			got, err := waitUntilSettled(context.Background(), look, time.Minute)
			if err != nil {
				t.Error(err)
			}
			done <- got
		}()
		time.Sleep(50*time.Second + time.Millisecond)
		put(t, folder, "manifest.csv", []byte("b"))
		if got := <-done; len(got) != 2 || time.Since(start) != 111*time.Second {
			t.Errorf("settled with %d files after %s", len(got), time.Since(start))
		}
	})
}

func TestTenThousandOneRosterStudents(t *testing.T) {
	src, db := oneRosterSource(t, config.KeyIdentifier, ""), newDB(t)
	put(t, src.Path, "a.zip", zipOf(t, oneRosterExport(t, generated(t, 10_000), devdata.FormatOneRoster12, devdata.FaultNone)...))
	start := time.Now()
	report := mustRun(t, db, src)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("%d students took %s, want under 10s", report.Import.StudentCount, elapsed)
	}
}
