// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Import describes one SIS export that was accepted.
type Import struct {
	ID           int64  // set by SaveImport
	Source       string // where it came from, such as the file name
	FileHash     string
	MappingHash  string // of the settings used to read the file
	ImportedAt   time.Time
	StudentCount int // set by SaveImport
	ActiveCount  int // set by SaveImport
}

// SavedStudent is a student as last imported.
type SavedStudent struct {
	core.Student
	// LastImportID is the last import that included the student. It is older
	// than the latest import if the student has gone missing.
	LastImportID int64
	// InactiveSince is when the student was first imported as inactive, without
	// having another status since. It is zero for every other student.
	InactiveSince time.Time
}

// SaveImport saves an import and its students together, or nothing at all.
// Students who are not in it stay as they were. Only the date of an ExitDate is
// kept.
//
// Errors name a student by number only, so they are safe to log.
func (s *Store) SaveImport(ctx context.Context, imp Import, students []core.Student) (Import, error) {
	if len(students) == 0 {
		return Import{}, errors.New("save import: it has no students")
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		imp, err = saveImport(ctx, tx, imp, students)
		return err
	})
	if err != nil {
		return Import{}, fmt.Errorf("save import: %w", err)
	}
	return imp, nil
}

func saveImport(ctx context.Context, tx *sql.Tx, imp Import, students []core.Student) (Import, error) {
	imp.StudentCount, imp.ActiveCount = len(students), 0
	for _, student := range students {
		if student.Status == core.StatusActive {
			imp.ActiveCount++
		}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO imports (source, file_hash, mapping_hash, imported_at, student_count, active_count)
		VALUES (?, ?, ?, ?, ?, ?)`,
		imp.Source, imp.FileHash, imp.MappingHash, formatTime(imp.ImportedAt), imp.StudentCount, imp.ActiveCount)
	if err != nil {
		return Import{}, err
	}
	if imp.ID, err = res.LastInsertId(); err != nil {
		return Import{}, err
	}

	upsert, err := tx.PrepareContext(ctx, `
		INSERT INTO students (student_number, status, first_name, middle_name, last_name, preferred_name,
			grade, school_code, grad_year, exit_date, exit_reason, extra, last_import_id, inactive_import_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (student_number) DO UPDATE SET
			status = excluded.status, first_name = excluded.first_name, middle_name = excluded.middle_name,
			last_name = excluded.last_name, preferred_name = excluded.preferred_name, grade = excluded.grade,
			school_code = excluded.school_code, grad_year = excluded.grad_year, exit_date = excluded.exit_date,
			exit_reason = excluded.exit_reason, extra = excluded.extra, last_import_id = excluded.last_import_id,
			inactive_import_id = CASE WHEN excluded.inactive_import_id IS NULL THEN NULL
				ELSE coalesce(students.inactive_import_id, excluded.inactive_import_id) END`)
	if err != nil {
		return Import{}, err
	}
	defer func() { _ = upsert.Close() }() // the transaction reports any failure

	seen := make(map[string]bool, len(students))
	for i, student := range students {
		if err := student.Validate(); err != nil {
			return Import{}, fmt.Errorf("student %d of %d (number %q): %w", i+1, len(students), student.StudentNumber, err)
		}
		if seen[student.StudentNumber] {
			return Import{}, fmt.Errorf("student number %q appears twice", student.StudentNumber)
		}
		seen[student.StudentNumber] = true

		extra := student.Extra
		if extra == nil {
			extra = map[string]string{}
		}
		extraJSON, err := json.Marshal(extra)
		if err != nil {
			return Import{}, fmt.Errorf("student number %q: %w", student.StudentNumber, err)
		}
		var exitDate sql.NullString
		if student.ExitDate != nil {
			exitDate = sql.NullString{String: student.ExitDate.Format(dateFormat), Valid: true}
		}
		inactive := sql.NullInt64{Int64: imp.ID, Valid: student.Status == core.StatusInactive}
		if _, err := upsert.ExecContext(ctx, student.StudentNumber, string(student.Status),
			student.First, student.Middle, student.Last, student.Preferred,
			student.Grade.String(), student.School, student.GradYear, exitDate, student.ExitReason,
			string(extraJSON), imp.ID, inactive); err != nil {
			return Import{}, fmt.Errorf("student number %q: %w", student.StudentNumber, err)
		}
	}
	return imp, nil
}

// LatestImport returns the newest import, or false if there is none.
func (v *View) LatestImport(ctx context.Context) (Import, bool, error) {
	imp, found, err := v.queryImport(ctx, "ORDER BY id DESC LIMIT 1")
	if err != nil {
		return Import{}, false, fmt.Errorf("read the latest import: %w", err)
	}
	return imp, found, nil
}

// ImportsAfter returns the imports that are newer than the one with this ID,
// oldest first.
func (v *View) ImportsAfter(ctx context.Context, id int64) ([]Import, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT id, source, file_hash, mapping_hash, imported_at, student_count, active_count
		FROM imports WHERE id > ? ORDER BY id`, id)
	if err != nil {
		return nil, fmt.Errorf("read the imports: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure
	var imports []Import
	for rows.Next() {
		imp, err := scanImport(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("read the imports: %w", err)
		}
		imports = append(imports, imp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the imports: %w", err)
	}
	return imports, nil
}

func scanImport(scan func(...any) error) (Import, error) {
	var imp Import
	var importedAt string
	if err := scan(&imp.ID, &imp.Source, &imp.FileHash, &imp.MappingHash, &importedAt, &imp.StudentCount, &imp.ActiveCount); err != nil {
		return Import{}, err
	}
	var err error
	if imp.ImportedAt, err = time.Parse(timeFormat, importedAt); err != nil {
		return Import{}, err
	}
	return imp, nil
}

// Import returns one import by its ID, such as SavedStudent.LastImportID.
func (v *View) Import(ctx context.Context, id int64) (Import, error) {
	imp, found, err := v.queryImport(ctx, "WHERE id = ?", id)
	if err == nil && !found {
		err = errors.New("it is not in the database")
	}
	if err != nil {
		return Import{}, fmt.Errorf("read import %d: %w", id, err)
	}
	return imp, nil
}

// queryImport returns the import that the end of the query picks, or false if
// there is none.
func (v *View) queryImport(ctx context.Context, where string, args ...any) (Import, bool, error) {
	imp, err := scanImport(v.db.QueryRowContext(ctx, `
		SELECT id, source, file_hash, mapping_hash, imported_at, student_count, active_count
		FROM imports `+where, args...).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Import{}, false, nil
	}
	if err != nil {
		return Import{}, false, err
	}
	return imp, true, nil
}

// Students returns every student ever imported, in student number order.
func (v *View) Students(ctx context.Context) ([]SavedStudent, error) {
	rows, err := v.db.QueryContext(ctx, `
		SELECT student_number, status, first_name, middle_name, last_name, preferred_name, grade,
			school_code, grad_year, exit_date, exit_reason, extra, last_import_id, i.imported_at
		FROM students LEFT JOIN imports i ON i.id = inactive_import_id ORDER BY student_number`)
	if err != nil {
		return nil, fmt.Errorf("read students: %w", err)
	}
	defer func() { _ = rows.Close() }() // rows.Err reports any failure

	var students []SavedStudent
	for rows.Next() {
		student, err := scanStudent(rows)
		if err != nil {
			return nil, fmt.Errorf("read students: %w", err)
		}
		students = append(students, student)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read students: %w", err)
	}
	return students, nil
}

func scanStudent(rows *sql.Rows) (SavedStudent, error) {
	var s SavedStudent
	var grade, extra string
	var exitDate, inactiveSince sql.NullString
	if err := rows.Scan(&s.StudentNumber, &s.Status, &s.First, &s.Middle, &s.Last, &s.Preferred, &grade,
		&s.School, &s.GradYear, &exitDate, &s.ExitReason, &extra, &s.LastImportID, &inactiveSince); err != nil {
		return SavedStudent{}, err
	}
	var err error
	if s.Grade, err = core.ParseGrade(grade); err != nil {
		return SavedStudent{}, fmt.Errorf("student number %q: %w", s.StudentNumber, err)
	}
	if exitDate.Valid {
		date, err := time.Parse(dateFormat, exitDate.String)
		if err != nil {
			return SavedStudent{}, fmt.Errorf("student number %q: the saved exit date is not a date", s.StudentNumber)
		}
		s.ExitDate = &date
	}
	if inactiveSince.Valid {
		if s.InactiveSince, err = time.Parse(timeFormat, inactiveSince.String); err != nil {
			return SavedStudent{}, fmt.Errorf("student number %q: the saved time of an import is wrong", s.StudentNumber)
		}
	}
	if err := json.Unmarshal([]byte(extra), &s.Extra); err != nil {
		return SavedStudent{}, fmt.Errorf("student number %q: the saved extra fields can't be read", s.StudentNumber)
	}
	if len(s.Extra) == 0 {
		s.Extra = nil
	}
	return s, nil
}
