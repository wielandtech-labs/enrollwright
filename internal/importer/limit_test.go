// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"path/filepath"
	"reflect"
	"regexp"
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

	log := openLog(t, db)
	before := snapshotOf(t, db)
	accept := &Acceptance{ID: "0123456789ab", Person: "tech", Reason: "a school closed", Log: log}
	_, err = try(accept)
	if r := rejection(t, err); !strings.Contains(r.Error(), "This export is "+id) {
		t.Errorf("a wrong ID gives %v", r)
	}
	for _, a := range []Acceptance{{ID: id, Reason: "x", Log: log}, {ID: id, Person: "x", Log: log}, {ID: id, Person: "x", Reason: "x"}} {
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
	accept := &Acceptance{ID: offeredID(t, err), Person: "tech", Reason: "x", Log: openLog(t, db)}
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
