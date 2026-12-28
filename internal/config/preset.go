// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	_ "embed"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// PresetName is a built-in column mapping.
type PresetName string

// The known presets.
const PresetPowerSchool PresetName = "powerschool"

// ExperimentalNotice goes with every command that uses a preset.
const ExperimentalNotice = "The PowerSchool preset is experimental: it follows public documentation and has not been checked against a real export."

//go:embed powerschool.yaml
var powerSchoolSettings []byte

// Template returns a commented settings file for a preset. The settings that only
// the district can decide have no value, so Parse refuses the file until they
// are filled in. It returns false if there is no such preset.
func Template(name PresetName) ([]byte, bool) {
	if name != PresetPowerSchool {
		return nil, false
	}
	return powerSchoolSettings, true
}

// powerSchool returns the mapping for a Data Export Manager export of the
// Students table. docs/sis/powerschool.md has the source for each field and code.
func powerSchool() *Mapping {
	pk, err := core.ParseGrade("PK")
	if err != nil {
		panic(err) // the text above is fixed
	}
	kindergarten, _ := pk.Next()
	return &Mapping{
		Columns: map[Field]string{
			FieldStudentNumber: "Student_Number",
			FieldStatus:        "Enroll_Status",
			FieldFirstName:     "First_Name",
			FieldMiddleName:    "Middle_Name",
			FieldLastName:      "Last_Name",
			FieldGrade:         "Grade_Level",
			FieldSchoolCode:    "SchoolID",
			FieldExitDate:      "ExitDate",
			FieldExitReason:    "ExitCode",
		},
		DateLayout: time.DateOnly,
		Statuses: map[string]core.Status{
			"0":  core.StatusActive,
			"-1": core.StatusPreEnrolled,
			"-2": core.StatusInactive,
			"1":  core.StatusInactive,
			"2":  core.StatusInactive,
			"3":  core.StatusInactive,
		},
		Grades: map[string]core.Grade{"0": kindergarten, "-1": pk, "-2": pk},
		Preset: &Preset{
			Name:           PresetPowerSchool,
			HeaderPrefix:   "STUDENTS.",
			SkipStatus:     "4",
			GraduateStatus: "3",
			GraduateGrade:  "99",
		},
	}
}
