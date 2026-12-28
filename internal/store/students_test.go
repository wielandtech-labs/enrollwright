// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func TestSaveImportRoundTrip(t *testing.T) {
	s, _ := newStore(t)
	if _, found, err := s.LatestImport(t.Context()); err != nil || found {
		t.Errorf("LatestImport of an empty database = %v, %v", found, err)
	}
	exit := time.Date(2027, 6, 4, 0, 0, 0, 0, time.UTC)
	full := core.Student{
		StudentNumber: "001003", Status: core.StatusInactive,
		First: "José", Middle: "Ángel", Last: "O'Brien-Núñez", Preferred: "Pepe",
		Grade: mustGrade("PK"), School: "100", GradYear: 2040,
		ExitDate: &exit, ExitReason: "transferred", Extra: map[string]string{"homeroom": "12B"},
	}
	first := saveTestImport(t, s, full, student("1003"))
	if first.StudentCount != 2 || first.ActiveCount != 1 {
		t.Errorf("counts = %d and %d, want 2 and 1", first.StudentCount, first.ActiveCount)
	}
	latest, found, err := s.LatestImport(t.Context())
	if err != nil || !found || latest != first {
		t.Errorf("LatestImport = %+v, %v, %v, want %+v", latest, found, err, first)
	}

	// The second import changes one student and leaves the other out.
	changed := student("1003")
	changed.Grade = mustGrade("10")
	second := saveTestImport(t, s, changed)
	if got, err := s.Import(t.Context(), first.ID); err != nil || got != first {
		t.Errorf("Import = %+v, %v, want %+v", got, err, first)
	}
	if _, err := s.Import(t.Context(), second.ID+1); err == nil {
		t.Error("an unknown import gave no error")
	}

	got, err := s.Students(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []SavedStudent{{Student: full, LastImportID: first.ID, InactiveSince: first.ImportedAt}, {Student: changed, LastImportID: second.ID}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestRejectedImportChangesNothing(t *testing.T) {
	invalid := student("3")
	invalid.School = ""
	tests := map[string]struct {
		students []core.Student
		want     string
	}{
		"empty":     {nil, "no students"},
		"duplicate": {[]core.Student{student("2"), student("3"), student("2")}, `"2" appears twice`},
		"invalid":   {[]core.Student{student("2"), invalid}, "school_code is required"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s, _ := newStore(t)
			saveTestImport(t, s, student("1"))
			_, err := s.SaveImport(t.Context(), Import{ImportedAt: testTime}, tt.students)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("SaveImport = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "Alex") || strings.Contains(err.Error(), "Smith") {
				t.Errorf("the error names the student: %v", err)
			}
			if i, n := count(t, s.db, "imports"), count(t, s.db, "students"); i != 1 || n != 1 {
				t.Errorf("imports = %d and students = %d, want 1 and 1", i, n)
			}
		})
	}
}

func TestKilledImportLeavesNothing(t *testing.T) {
	s, path := newStore(t)
	first := saveTestImport(t, s, student("000001"))
	closeStore(t, s)

	kill := startHelper(t, "import", path)
	kill()
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("the unfinished import never reached the disk, so this test proves nothing: %v", err)
	}

	s = open(t, path)
	if i, n := count(t, s.db, "imports"), count(t, s.db, "students"); i != 1 || n != 1 {
		t.Errorf("imports = %d and students = %d, want 1 and 1", i, n)
	}
	students, err := s.Students(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if students[0].LastImportID != first.ID {
		t.Errorf("the student now belongs to import %d, want %d", students[0].LastImportID, first.ID)
	}
	if err := checkIntegrity(t.Context(), s.db); err != nil {
		t.Error(err)
	}
}
