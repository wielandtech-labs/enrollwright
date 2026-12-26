// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"strings"
	"testing"
)

func validStudent(t *testing.T) Student {
	t.Helper()
	return Student{
		StudentNumber: "001001",
		Status:        StatusActive,
		First:         "Alex",
		Last:          "Smith",
		Grade:         mustGrade(t, "9"),
		School:        "300",
	}
}

func TestStudentValid(t *testing.T) {
	for _, status := range []Status{StatusActive, StatusInactive, StatusPreEnrolled} {
		s := validStudent(t)
		s.Status = status
		if err := s.Validate(); err != nil {
			t.Errorf("%s: %v", status, err)
		}
	}
}

func TestStudentInvalid(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*Student)
		field string
	}{
		{"no student number", func(s *Student) { s.StudentNumber = "" }, "student_number is required"},
		{"blank student number", func(s *Student) { s.StudentNumber = " \t" }, "student_number is required"},
		{"no status", func(s *Student) { s.Status = "" }, "status is required"},
		{"unknown status", func(s *Student) { s.Status = "Active" }, "status is unknown"},
		{"no first name", func(s *Student) { s.First = "" }, "first_name is required"},
		{"no last name", func(s *Student) { s.Last = "" }, "last_name is required"},
		{"no grade", func(s *Student) { s.Grade = Grade{} }, "grade is required"},
		{"no school", func(s *Student) { s.School = "" }, "school_code is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validStudent(t)
			tt.edit(&s)
			err := s.Validate()
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.HasPrefix(err.Error(), tt.field) || strings.Contains(err.Error(), "\n") {
				t.Errorf("error = %q, want only %q", err, tt.field)
			}
		})
	}
}

func TestStudentReportsEveryProblem(t *testing.T) {
	err := Student{}.Validate()
	if err == nil {
		t.Fatal("no error")
	}
	if got := len(strings.Split(err.Error(), "\n")); got != 6 {
		t.Errorf("got %d problems, want 6:\n%v", got, err)
	}
}

func TestStudentErrorHidesData(t *testing.T) {
	s := Student{StudentNumber: "001011", Status: "Zstatus", First: "Theo", Last: "Marsh"}
	err := s.Validate()
	if err == nil {
		t.Fatal("no error")
	}
	for _, data := range []string{"001011", "Zstatus", "Theo", "Marsh"} {
		if strings.Contains(err.Error(), data) {
			t.Errorf("error contains %q: %v", data, err)
		}
	}
}
