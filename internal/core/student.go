// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"errors"
	"strings"
	"time"
)

// Status is a student's enrollment status.
type Status string

// The known statuses.
const (
	StatusActive      Status = "active"
	StatusInactive    Status = "inactive"
	StatusPreEnrolled Status = "pre_enrolled"
)

// Valid reports whether the status is one of the known ones.
func (s Status) Valid() bool {
	switch s {
	case StatusActive, StatusInactive, StatusPreEnrolled:
		return true
	}
	return false
}

// Student is the record that every importer produces.
type Student struct {
	StudentNumber string // permanent key; keep leading zeros
	Status        Status
	First         string
	Middle        string
	Last          string
	Preferred     string
	Grade         Grade
	School        string
	GradYear      int // zero if the SIS does not give it
	ExitDate      *time.Time
	ExitReason    string
	Extra         map[string]string
}

// Validate checks that the required fields are present and that the status and
// grade are known. It reports every problem, by field name. Errors never
// include the student's data, so they are safe to log.
func (s Student) Validate() error {
	var problems []error
	require := func(field, value string) {
		if strings.TrimSpace(value) == "" {
			problems = append(problems, errors.New(field+" is required"))
		}
	}
	require("student_number", s.StudentNumber)
	require("status", string(s.Status))
	if strings.TrimSpace(string(s.Status)) != "" && !s.Status.Valid() {
		problems = append(problems, errors.New("status is unknown: use active, inactive or pre_enrolled"))
	}
	require("first_name", s.First)
	require("last_name", s.Last)
	if !s.Grade.Valid() {
		problems = append(problems, errors.New("grade is required"))
	}
	require("school_code", s.School)
	return errors.Join(problems...)
}
