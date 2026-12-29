// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func openLog(t *testing.T, db *store.Store) *audit.Log {
	t.Helper()
	keys, err := secrets.Open(filepath.Join(t.TempDir(), "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(t.Context(), db, keys, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return log
}

func events(t *testing.T, db *store.Store) []store.AuditEvent {
	t.Helper()
	var list []store.AuditEvent
	if err := db.EachAuditEvent(t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
		list = append(list, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return list
}

var acceptPattern = regexp.MustCompile(`import accept ([0-9a-f]{12}) --reason`)

// offeredID returns the ID in a rejection for too few students.
func offeredID(t *testing.T, err error) string {
	t.Helper()
	match := acceptPattern.FindStringSubmatch(rejection(t, err).Error())
	if match == nil {
		t.Fatalf("no ID in %v", err)
	}
	return match[1]
}

// halfMissing imports 100 students, then leaves an export with half of them.
func halfMissing(t *testing.T) (config.Source, *store.Store, []core.Student) {
	t.Helper()
	students := generated(t, 100)
	src, db := newSource(t, mappedColumns()), newDB(t)
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
	mustRun(t, db, src)
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultHalfMissing))
	return src, db, students
}

func TestAcceptOneExport(t *testing.T) {
	src, db, students := halfMissing(t)
	try := func(accept *Acceptance) (Report, error) {
		return Run(t.Context(), db, src, time.UTC, Limit{MaxDropPercent: 5, Accept: accept})
	}
	_, err := try(nil)
	id := offeredID(t, err)
	if _, err := try(nil); offeredID(t, err) != id {
		t.Error("the same export got another ID")
	}

	l := openLog(t, db)
	log := func() (*audit.Log, error) { return l, nil }
	before := snapshotOf(t, db)
	accept := &Acceptance{ID: "0123456789ab", Person: "tech", Reason: "a school closed", OpenLog: log}
	_, err = try(accept)
	if r := rejection(t, err); !strings.Contains(r.Error(), "This export is "+id) {
		t.Errorf("a wrong ID gives %v", r)
	}
	for _, a := range []Acceptance{{ID: id, Reason: "x", OpenLog: log}, {ID: id, Person: "x", OpenLog: log}, {ID: id, Person: "x", Reason: "x"}} {
		if _, err := try(&a); err == nil {
			t.Errorf("accepted with %+v", a)
		}
	}
	if !reflect.DeepEqual(snapshotOf(t, db), before) || len(events(t, db)) != 0 {
		t.Error("a refused acceptance left something behind")
	}

	accept.ID = id
	report, err := try(accept)
	if err != nil || report.Import.StudentCount != 50 || report.ClearErr != nil {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
	log2 := events(t, db)
	if len(log2) != 2 || log2[0].Result != "started" || log2[1].Result != "ok" {
		t.Fatalf("events = %+v", log2)
	}
	for _, e := range log2 {
		if e.Kind != string(KindAcceptImport) || e.Person != "tech" ||
			!strings.HasPrefix(e.Reason, "Export "+id+": active students would go from ") || !strings.HasSuffix(e.Reason, "Accepted because: a school closed") {
			t.Errorf("event = %+v", e)
		}
	}

	// The next one is checked again, against the students just accepted.
	put(t, src.Path, "students.csv", export(t, students[:20], devdata.FormatMapped, devdata.FaultNone))
	if _, err := try(accept); offeredChanged(t, err) == "" {
		t.Error("the acceptance was used twice")
	}
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
	_, err = try(accept)
	if r := rejection(t, err); !strings.Contains(r.Error(), "nothing to accept") {
		t.Errorf("an export within the limit gives %v", r)
	}
	mustRun(t, db, src)

	// The old ID was for a drop from an older import.
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultHalfMissing))
	if _, err := try(accept); offeredChanged(t, err) == id {
		t.Error("the same file has the same ID after another import")
	}
}

// offeredChanged returns the new ID in a rejection of an ID that is out of date.
func offeredChanged(t *testing.T, err error) string {
	t.Helper()
	_, rest, _ := strings.Cut(rejection(t, err).Error(), "This export is ")
	id, _, _ := strings.Cut(rest, ",")
	return id
}

// If the log can't be written, the export is not imported.
func TestAcceptNeedsTheAuditLog(t *testing.T) {
	src, db, _ := halfMissing(t)
	_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
	l := openLog(t, db)
	accept := &Acceptance{ID: offeredID(t, err), Person: "tech", Reason: "x", OpenLog: func() (*audit.Log, error) { return l, nil }}
	other := openLog(t, db) // has another key, and writes first
	if err := other.Record(context.Background(), audit.Event{Kind: "sign_in", Person: "x", Result: audit.ResultOK}); err != nil {
		t.Fatal(err)
	}
	before := snapshotOf(t, db)
	if _, err := Run(t.Context(), db, src, time.UTC, Limit{MaxDropPercent: 5, Accept: accept}); err == nil {
		t.Error("imported without an event")
	}
	if !reflect.DeepEqual(snapshotOf(t, db), before) {
		t.Error("the snapshot changed")
	}
	if left := files(t, src.Path); len(left) != 1 {
		t.Errorf("the export is gone: %v", left)
	}
}

// Students who went missing earlier were counted then, so they are not again.
func TestDropIsFromTheLatestImport(t *testing.T) {
	students := actives(generated(t, 200))[:100]
	src, db := newSource(t, mappedColumns()), newDB(t)
	for _, left := range []int{100, 95, 91, 87} {
		put(t, src.Path, "students.csv", export(t, students[:left], devdata.FormatMapped, devdata.FaultNone))
		mustRun(t, db, src)
	}
	put(t, src.Path, "students.csv", export(t, students[:82], devdata.FormatMapped, devdata.FaultNone))
	_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
	if r := rejection(t, err); !strings.Contains(r.Error(), "from 87 to 82") {
		t.Errorf("rejected with %v", r)
	}
}

func actives(students []core.Student) []core.Student {
	var list []core.Student
	for _, s := range students {
		if s.Status == core.StatusActive {
			list = append(list, s)
		}
	}
	return list
}

// If the students can't be saved, the log says so.
func TestAcceptedImportThatFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	students := actives(generated(t, 200))
	src := newSource(t, mappedColumns())
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
	mustRun(t, db, src)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.ExecContext(t.Context(), "CREATE TRIGGER broken BEFORE INSERT ON imports BEGIN SELECT RAISE(ABORT, 'broken'); END"); err != nil {
		t.Fatal(err)
	}

	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultHalfMissing))
	_, err = Run(t.Context(), db, src, time.UTC, fivePercent)
	accept := &Acceptance{ID: offeredID(t, err), Person: "tech", Reason: "x", OpenLog: func() (*audit.Log, error) { return openLog(t, db), nil }}
	if _, err := Run(t.Context(), db, src, time.UTC, Limit{MaxDropPercent: 5, Accept: accept}); err == nil {
		t.Error("no error")
	}
	if e := events(t, db); len(e) != 2 || e[0].Result != "started" || e[1].Result != "failed" {
		t.Errorf("events = %+v", e)
	}
}

func graduationSettings() *config.Settings {
	return &config.Settings{
		Lifecycle: config.Lifecycle{GraduatesFrom: config.MonthDay{Month: time.May, Day: 1}},
		Rollover:  config.Rollover{Closes: config.MonthDay{Month: time.August, Day: 31}},
	}
}

// Graduates leave the count only from May 1 to the end of the rollover window.
func TestTimeOfGraduation(t *testing.T) {
	db, students := newDB(t), actives(generated(t, 200))[:100]
	senior, err := core.ParseGrade("12")
	if err != nil {
		t.Fatal(err)
	}
	for i := range students {
		students[i].Grade = senior
	}
	saved, err := db.SaveImport(t.Context(), store.Import{ImportedAt: time.Now()}, students)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		students[i].Status, students[i].ExitReason = core.StatusInactive, "graduated"
	}
	settings := graduationSettings()
	for day, tooMany := range map[string]bool{
		"2027-04-30": true, "2027-05-01": false, "2027-08-31": false, "2027-09-01": true, "2027-12-28": true,
	} {
		today, err := time.Parse(time.DateOnly, day)
		if err != nil {
			t.Fatal(err)
		}
		limit := Limit{MaxDropPercent: 5, Graduation: settings.IsGraduation}
		if d, err := checkDrop(t.Context(), db, saved, students, today, limit); err != nil || d.TooMany != tooMany {
			t.Errorf("%s: %+v, %v; want TooMany %v", day, d, err, tooMany)
		}
	}
}

// An export with other students in place of many is rejected although the total
// stays the same. A person can still accept it.
func TestSwappedStudents(t *testing.T) {
	students := actives(generated(t, 200))[:100]
	for name, every := range map[string]int{"half": 2, "all": 1} {
		t.Run(name, func(t *testing.T) {
			src, db := newSource(t, mappedColumns()), newDB(t)
			put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
			mustRun(t, db, src)
			before := snapshotOf(t, db)

			swapped := slices.Clone(students)
			for i := 0; i < len(swapped); i += every {
				swapped[i].StudentNumber = "9" + swapped[i].StudentNumber
			}
			put(t, src.Path, "students.csv", export(t, swapped, devdata.FormatMapped, devdata.FaultNone))
			_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
			r := rejection(t, err).Error()
			if !strings.Contains(r, "from 100 to 100. ") || !strings.Contains(r, "limit on students who left") || strings.Contains(r, "limit on the total") {
				t.Errorf("rejected with %s", r)
			}
			if !reflect.DeepEqual(snapshotOf(t, db), before) {
				t.Error("the snapshot changed")
			}
			if left := files(t, src.Path); len(left) != 1 {
				t.Errorf("the rejected file is gone: %v", left)
			}

			l := openLog(t, db)
			accept := &Acceptance{ID: offeredID(t, err), Person: "tech", Reason: "new numbers", OpenLog: func() (*audit.Log, error) { return l, nil }}
			report, err := Run(t.Context(), db, src, time.UTC, Limit{MaxDropPercent: 5, Accept: accept})
			if err != nil || report.Import.ActiveCount != 100 {
				t.Errorf("report = %+v, err = %v", report, err)
			}
			if e := events(t, db); len(e) != 2 || !strings.Contains(e[0].Reason, "limit on students who left") {
				t.Errorf("events = %+v", e)
			}
		})
	}
}

// Every day of a school year is imported, with the rollover on its own day.
func TestYearIsImported(t *testing.T) {
	db := newDB(t)
	timeline, err := devdata.Timeline(devdata.MinStudents, 1)
	if err != nil {
		t.Fatal(err)
	}
	limit := Limit{MaxDropPercent: 5, Graduation: graduationSettings().IsGraduation}
	days, saved := 0, 0
	for day, students := range timeline {
		data := export(t, students, devdata.FormatMapped, devdata.FaultNone)
		in := contents{name: "students.csv", fileHash: hash(data), mappingHash: "x", parse: func() (parsed, error) {
			list, _, err := Parse(data, mappedColumns())
			return parsed{students: list}, err
		}}
		var report Report
		if err := save(t.Context(), db, in, day, limit, &report); err != nil {
			t.Fatalf("%s: %v", day.Format(time.DateOnly), err)
		}
		days++
		if !report.Skipped {
			saved++
		}
	}
	if days != 365 || saved < 10 {
		t.Errorf("%d days, of which %d brought changes", days, saved)
	}
}
