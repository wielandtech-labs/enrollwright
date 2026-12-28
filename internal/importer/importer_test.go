// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"errors"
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

var fivePercent = Limit{MaxDropPercent: 5}

func mappedColumns() *config.Mapping {
	m := &config.Mapping{Columns: map[config.Field]string{}, DateLayout: time.DateOnly}
	for _, f := range []config.Field{
		config.FieldStudentNumber, config.FieldStatus, config.FieldFirstName, config.FieldMiddleName,
		config.FieldLastName, config.FieldPreferredName, config.FieldGrade, config.FieldSchoolCode,
		config.FieldGradYear, config.FieldExitDate, config.FieldExitReason,
	} {
		m.Columns[f] = string(f) // devdata's mapped format uses the field names
	}
	return m
}

func powerSchoolColumns() *config.Mapping {
	return &config.Mapping{
		Columns: map[config.Field]string{
			config.FieldStudentNumber: "Student_Number", config.FieldStatus: "Enroll_Status",
			config.FieldFirstName: "First_Name", config.FieldMiddleName: "Middle_Name", config.FieldLastName: "Last_Name",
			config.FieldGrade: "Grade_Level", config.FieldSchoolCode: "SchoolID",
			config.FieldExitDate: "ExitDate", config.FieldExitReason: "ExitCode",
		},
		DateLayout: time.DateOnly,
		Statuses: map[string]core.Status{
			"0": core.StatusActive, "-1": core.StatusPreEnrolled, "1": core.StatusInactive, "2": core.StatusInactive, "3": core.StatusInactive,
		},
		Grades:      map[string]core.Grade{"-1": grade("PK")},
		ExitReasons: map[string]string{"G1": "graduated"},
	}
}

// newSource has no settle period, so that tests don't wait. The settings file
// can't ask for that.
func newSource(t *testing.T, m *config.Mapping) config.Source {
	t.Helper()
	return config.Source{
		Type: config.SourceMapped, Path: t.TempDir(), File: "students*.csv",
		AfterImport: config.AfterImportDelete, Mapping: m,
	}
}

func newDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func put(t *testing.T, folder, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(folder, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func files(t *testing.T, folder string) []string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func export(t *testing.T, students []core.Student, format devdata.Format, fault devdata.Fault) []byte {
	t.Helper()
	out, err := devdata.Export(students, format, fault)
	if err != nil {
		t.Fatal(err)
	}
	return out[0].Data
}

func generated(t *testing.T, n int) []core.Student {
	t.Helper()
	students, err := devdata.Students(n, 1)
	if err != nil {
		t.Fatal(err)
	}
	return students
}

func mustRun(t *testing.T, db *store.Store, src config.Source) Report {
	t.Helper()
	report, err := Run(t.Context(), db, src, time.UTC, fivePercent)
	if err != nil {
		t.Fatal(err)
	}
	if report.ClearErr != nil {
		t.Fatal(report.ClearErr)
	}
	return report
}

type snapshot struct {
	latest   store.Import
	students []store.SavedStudent
}

func snapshotOf(t *testing.T, db *store.Store) snapshot {
	t.Helper()
	latest, _, err := db.LatestImport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	students, err := db.Students(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot{latest, students}
}

func TestImportGivesTheGeneratedStudents(t *testing.T) {
	want := generated(t, 500)
	src, db := newSource(t, mappedColumns()), newDB(t)
	put(t, src.Path, "students.csv", export(t, want, devdata.FormatMapped, devdata.FaultNone))
	report := mustRun(t, db, src)
	if report.Import.StudentCount != len(want) || report.Skipped {
		t.Errorf("report = %+v", report)
	}
	saved := snapshotOf(t, db).students
	got := make([]core.Student, len(saved))
	for i, s := range saved {
		got[i] = s.Student
	}
	byNumber := func(a, b core.Student) int { return strings.Compare(a.StudentNumber, b.StudentNumber) }
	slices.SortFunc(want, byNumber)
	if !reflect.DeepEqual(got, want) {
		t.Error("the saved students differ from the generated ones")
	}
	if left := files(t, src.Path); len(left) != 0 {
		t.Errorf("the export was not deleted: %v", left)
	}
}

func TestFaultsAreRejectedAndChangeNothing(t *testing.T) {
	for _, layout := range []struct {
		format  devdata.Format
		mapping *config.Mapping
	}{{devdata.FormatMapped, mappedColumns()}, {devdata.FormatPowerSchool, powerSchoolColumns()}} {
		for _, fault := range devdata.Faults() {
			t.Run(string(layout.format)+" "+string(fault), func(t *testing.T) {
				students := generated(t, 100)
				src, db := newSource(t, layout.mapping), newDB(t)
				put(t, src.Path, "students.csv", export(t, students, layout.format, devdata.FaultNone))
				mustRun(t, db, src)
				before := snapshotOf(t, db)

				put(t, src.Path, "students.csv", export(t, students, layout.format, fault))
				_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
				_ = rejection(t, err)
				for _, s := range students {
					for _, secret := range []string{s.StudentNumber, s.First, s.Last} {
						if len(secret) > 3 && strings.Contains(err.Error(), secret) {
							t.Fatalf("the error repeats a cell: %v", err)
						}
					}
				}
				if after := snapshotOf(t, db); !reflect.DeepEqual(after, before) {
					t.Error("the snapshot changed")
				}
				if left := files(t, src.Path); len(left) != 1 {
					t.Errorf("the rejected file is gone: %v", left)
				}
			})
		}
	}
}

func TestSampleDistrict(t *testing.T) {
	src, db := newSource(t, powerSchoolColumns()), newDB(t)
	sample := func(name string) {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "powerschool", name))
		if err != nil {
			t.Fatal(err)
		}
		put(t, src.Path, "students.csv", data)
	}
	student := func(number string) core.Student {
		for _, s := range snapshotOf(t, db).students {
			if s.StudentNumber == number {
				return s.Student
			}
		}
		t.Fatalf("no student %s", number)
		return core.Student{}
	}

	sample("01-spring.csv")
	if got := mustRun(t, db, src).Import.ActiveCount; got != 10 {
		t.Errorf("active = %d, want 10", got)
	}
	if got := student("001011").Status; got != core.StatusPreEnrolled {
		t.Errorf("Theo is %s", got)
	}

	before := snapshotOf(t, db)
	sample("91-bad-cut-off.csv")
	_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
	_ = rejection(t, err)
	if !reflect.DeepEqual(snapshotOf(t, db), before) {
		t.Error("the cut off file changed the snapshot")
	}

	// This one is well formed, but only 4 of the 10 active students are left.
	sample("90-bad-most-students-missing.csv")
	_, err = Run(t.Context(), db, src, time.UTC, fivePercent)
	if r := rejection(t, err); !strings.Contains(r.Error(), "from 10 to 4. 6 count toward the limit on the total, which is 5% of 10") {
		t.Errorf("rejected with %v", r)
	}
	if !reflect.DeepEqual(snapshotOf(t, db), before) {
		t.Error("the file with most students missing changed the snapshot")
	}

	sample("02-transfers.csv")
	mustRun(t, db, src)
	if student("001009").Status != core.StatusActive || student("001012").Status != core.StatusInactive {
		t.Error("Riley should be active and Ivy inactive")
	}

	sample("03-after-rollover.csv")
	mustRun(t, db, src)
	sam := student("001006")
	if sam.ExitReason != "graduated" || sam.ExitDate == nil || sam.ExitDate.Format(time.DateOnly) != "2027-06-04" {
		t.Errorf("Sam = %+v", sam)
	}
	if got := student("001011").Grade.String(); got != "K" {
		t.Errorf("Theo is in grade %s, want K", got)
	}
}

func TestIdenticalFileIsSkipped(t *testing.T) {
	src, db := newSource(t, testMapping()), newDB(t)
	first, second := []byte(header+goodRow), []byte(header+strings.Replace(goodRow, "B12", "C1", 1))
	run := func(data []byte) Report {
		put(t, src.Path, "students.csv", data)
		report := mustRun(t, db, src)
		if left := files(t, src.Path); len(left) != 0 {
			t.Errorf("the file was not deleted: %v", left)
		}
		return report
	}
	one := run(first)
	if again := run(first); !again.Skipped || again.Import.ID != one.Import.ID {
		t.Errorf("the same file gave %+v", again)
	}
	if two := run(second); two.Skipped {
		t.Error("a changed file was skipped")
	}
	// The students have to go back to what the older file says.
	if back := run(first); back.Skipped {
		t.Error("a return to an older file was skipped")
	}
	src.Mapping = testMapping()
	src.Mapping.Grades["-1"] = grade("K")
	if remapped := run(first); remapped.Skipped {
		t.Error("the same file with a corrected mapping was skipped")
	}
	if got := snapshotOf(t, db).students[0].Grade.String(); got != "K" {
		t.Errorf("grade = %s, want K", got)
	}
}

func TestArchive(t *testing.T) {
	src, db := newSource(t, testMapping()), newDB(t)
	src.AfterImport = config.AfterImportArchive
	src.ArchivePath = filepath.Join(src.Path, "archive")
	for range 2 {
		put(t, src.Path, "students.csv", []byte(header+goodRow))
		mustRun(t, db, src)
		time.Sleep(2 * time.Millisecond) // the archived names hold the time
	}
	if left := files(t, src.Path); !reflect.DeepEqual(left, []string{"archive"}) {
		t.Errorf("the export folder holds %v", left)
	}
	archived := files(t, src.ArchivePath)
	if len(archived) != 2 {
		t.Fatalf("archived = %v, want 2 files", archived)
	}
	for _, name := range archived {
		data, err := os.ReadFile(filepath.Join(src.ArchivePath, name))
		if err != nil || string(data) != header+goodRow || !strings.HasSuffix(name, "Z-students.csv") {
			t.Errorf("%s holds %q (%v)", name, data, err)
		}
	}
}

func TestArchiveNeverReplacesAFile(t *testing.T) {
	folder, now := t.TempDir(), time.Now()
	if err := archive(folder, "a.csv", []byte("first"), now); err != nil {
		t.Fatal(err)
	}
	if err := archive(folder, "a.csv", []byte("second"), now); !errors.Is(err, os.ErrExist) {
		t.Errorf("err = %v, want os.ErrExist", err)
	}
	if data, _ := os.ReadFile(filepath.Join(folder, files(t, folder)[0])); string(data) != "first" {
		t.Errorf("the archived file now holds %q", data)
	}
}

func TestFilesThatStopTheImport(t *testing.T) {
	good := []byte(header + goodRow)
	tests := map[string]struct {
		setup    func(t *testing.T, src *config.Source)
		want     string
		rejected bool
	}{
		"no file": {func(*testing.T, *config.Source) {}, "no file named students*.csv", true},
		"a folder with the name": {func(t *testing.T, src *config.Source) {
			if err := os.Mkdir(filepath.Join(src.Path, "students.csv"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "no file named", true},
		"two files": {func(t *testing.T, src *config.Source) {
			put(t, src.Path, "students-1.csv", good)
			put(t, src.Path, "Students-2.CSV", good)
			put(t, src.Path, "notes.txt", good)
		}, "2 files are named", true},
		"no folder": {func(_ *testing.T, src *config.Source) {
			src.Path = filepath.Join(src.Path, "missing")
		}, "look for the export", false},
		"archive in the same folder": {func(t *testing.T, src *config.Source) {
			put(t, src.Path, "students.csv", good)
			src.AfterImport, src.ArchivePath = config.AfterImportArchive, src.Path
		}, "same folder", false},
		"no OneRoster files": {func(t *testing.T, src *config.Source) {
			src.Type = config.SourceOneRoster
			put(t, src.Path, "students.csv", good)
		}, "no zip file or OneRoster files", true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			src, db := newSource(t, testMapping()), newDB(t)
			tt.setup(t, &src)
			_, err := Run(t.Context(), db, src, time.UTC, fivePercent)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if _, rejected := errors.AsType[*Rejection](err); rejected != tt.rejected {
				t.Errorf("rejected = %v, want %v", rejected, tt.rejected)
			}
			if _, found, err := db.LatestImport(t.Context()); found || err != nil {
				t.Errorf("an import was saved (%v)", err)
			}
		})
	}
}

// These use synctest, whose clock jumps ahead while everything sleeps. File
// times come from the real clock, so the tests set them.
func TestWaitUntilSettled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := put(t, t.TempDir(), "students.csv", []byte("a"))
		// An old modified time does not shorten the wait.
		if err := os.Chtimes(path, time.Time{}, time.Now().Add(-24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		done := make(chan time.Duration)
		go func() {
			if _, err := waitUntilSettled(t.Context(), justFile(path), time.Minute); err != nil {
				t.Error(err)
			}
			done <- time.Since(start)
		}()

		time.Sleep(50*time.Second + time.Millisecond)
		put(t, filepath.Dir(path), "students.csv", []byte("a, and more")) // the size changes
		time.Sleep(50 * time.Second)
		if err := os.Chtimes(path, time.Time{}, time.Now()); err != nil { // only the time changes
			t.Fatal(err)
		}
		if got := <-done; got != 161*time.Second {
			t.Errorf("settled after %s, want 60s after the change seen at 101s", got)
		}
	})
}

func TestFileThatNeverSettles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := put(t, t.TempDir(), "students.csv", nil)
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			for size := int64(1); ctx.Err() == nil; size++ {
				if err := os.Truncate(path, size); err != nil {
					t.Error(err)
				}
				time.Sleep(30 * time.Second)
			}
		}()
		_, err := waitUntilSettled(t.Context(), justFile(path), time.Minute)
		if r := rejection(t, err); !strings.Contains(r.Error(), "still changing") {
			t.Error(err)
		}
		cancel()
		<-stopped
	})
}

func TestWaitCanBeCancelled(t *testing.T) {
	path := put(t, t.TempDir(), "students.csv", nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := waitUntilSettled(ctx, justFile(path), time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestChangedFileIsNotReadOrCleared(t *testing.T) {
	src := newSource(t, testMapping())
	path := put(t, src.Path, "students.csv", []byte("old"))
	settled, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	put(t, src.Path, "students.csv", []byte("newer"))
	if _, err := read(path, settled); err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Errorf("read = %v", err)
	}
	if err := clearAway(src, []exportFile{{path, settled, []byte("old")}}, time.Now()); err == nil {
		t.Error("clearAway accepted a changed file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "newer" {
		t.Errorf("the newer file holds %q (%v)", data, err)
	}
}

func TestTenThousandRows(t *testing.T) {
	students := generated(t, 10_000)
	src, db := newSource(t, mappedColumns()), newDB(t)
	put(t, src.Path, "students.csv", export(t, students, devdata.FormatMapped, devdata.FaultNone))
	start := time.Now()
	report := mustRun(t, db, src)
	elapsed := time.Since(start)
	t.Logf("imported %d students in %s", report.Import.StudentCount, elapsed)
	if elapsed > 10*time.Second {
		t.Errorf("took %s, want under 10s", elapsed)
	}
}
