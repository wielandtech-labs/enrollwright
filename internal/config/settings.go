// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Settings is a checked enrollwright.yaml. Templates are kept as written,
// and internal/rules/tmpl has accepted them.
type Settings struct {
	District  District
	Source    Source
	Targets   []Target // at least one, without repeats
	Username  Username
	Email     string // template
	Password  Password
	Placement Placement
	Groups    []Group
	Fields    map[string]string // core.FieldDepartment and so on, to template
	Lifecycle Lifecycle
	Rollover  Rollover
	Limits    Limits
	Dashboard *Dashboard // nil if the settings have none
	// Schedule is nil if the settings have none. It never counts for the hash.
	Schedule *Schedule `json:",omitempty"`
	// Alerts is nil if the settings have none. It never counts for the hash.
	Alerts *Alerts `json:",omitempty"`
	Google Google  // empty unless the settings have the section
	// Entra is nil if the settings have no such section. Leaving it out of the
	// JSON then keeps the hash as it was before there was one.
	Entra *Entra `json:",omitempty"`

	// AllowADAndEntra permits writing to both AD and Entra, for a district
	// where some students exist only in the cloud.
	AllowADAndEntra bool

	// FileTargets gives the CSV file that stands in for a target, for
	// development and tests. Targets that are not here are real directories.
	FileTargets map[Target]string // not checked to exist

	// Nil if the settings don't say how to reach it. Leaving it out of the JSON
	// then keeps the hash of such settings as it was.
	ActiveDirectory *ActiveDirectory `json:",omitempty"`

	// NumberFields says where a target already has the student number, apart from
	// the place where Enrollwright keeps it. It is nil if the settings don't say.
	NumberFields map[Target]NumberField `json:",omitempty"`
}

// Google says which Google Workspace a district has.
type Google struct {
	CustomerID  string // set if the google target is a real directory
	GroupDomain string // for groups named without a domain; set if there are groups
}

// District describes the district itself.
type District struct {
	Timezone *time.Location
}

// Source says where SIS exports arrive and what happens to them.
type Source struct {
	Type        SourceType
	Path        string        // a folder; not checked to exist
	SettleFor   time.Duration // how long a file must stay unchanged before it is read
	AfterImport AfterImport
	ArchivePath string // a folder; empty unless AfterImport is AfterImportArchive

	// These two are set only for SourceMapped.
	File    string // a file name, which may contain * and ?
	Mapping *Mapping

	OneRoster *OneRoster // set only for SourceOneRoster
}

// ExtraNames returns the names that templates may use after .Extra, sorted.
func (s Source) ExtraNames() []string {
	if s.Mapping == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(s.Mapping.Extra))
}

// SameHeader gives equal names for headers that mean the same column.
func (p *Preset) SameHeader(name string) string {
	return strings.TrimPrefix(strings.ToLower(name), strings.ToLower(p.HeaderPrefix))
}

// Preset returns the name of the built-in mapping in use, or nothing.
func (s Source) Preset() PresetName {
	if s.Mapping == nil || s.Mapping.Preset == nil {
		return ""
	}
	return s.Mapping.Preset.Name
}

// AfterImport is what to do with a file once it has been imported.
type AfterImport string

// The known actions. There is no default: deleting can't be undone, and an
// archive builds up files of student names.
const (
	AfterImportDelete  AfterImport = "delete"
	AfterImportArchive AfterImport = "archive"
)

// Field is a field of the student record that a column can be mapped to.
type Field string

// The fields, named as in docs/SPEC.md.
const (
	FieldStudentNumber Field = "student_number"
	FieldStatus        Field = "status"
	FieldFirstName     Field = "first_name"
	FieldMiddleName    Field = "middle_name"
	FieldLastName      Field = "last_name"
	FieldPreferredName Field = "preferred_first_name"
	FieldGrade         Field = "grade"
	FieldSchoolCode    Field = "school_code"
	FieldGradYear      Field = "grad_year"
	FieldExitDate      Field = "exit_date"
	FieldExitReason    Field = "exit_reason"
)

// Mapping says how to read a district's own CSV layout. Anything that changes
// what a file means belongs here, because the importer reads an identical file
// again when its mapping has changed.
type Mapping struct {
	Columns    map[Field]string  // field to column header; has every required field
	Extra      map[string]string // name after .Extra in templates, to column header
	DateLayout string            // for time.Parse

	// These translate a cell. A cell that is not listed is used as it is.
	Statuses    map[string]core.Status
	Grades      map[string]core.Grade
	SchoolCodes map[string]string
	ExitReasons map[string]string

	// Nil if the settings give the whole mapping. Leaving it out of the JSON then
	// keeps the hash of such a mapping as it was before there were presets.
	Preset *Preset `json:",omitempty"`
}

// Preset is what a built-in mapping does beyond Mapping's other fields, which it
// has already filled in.
type Preset struct {
	Name PresetName

	// Columns match a header in any letter case, with or without this prefix.
	HeaderPrefix string

	SkipStatus string // leave out rows with this status; empty for none

	// An inactive student with GraduateStatus has graduated, unless
	// Mapping.ExitReasons lists the row's exit code. For that status,
	// GraduateGrade means grade 12, unless Mapping.Grades lists it.
	GraduateStatus string
	GraduateGrade  string

	// AllowNoInactive accepts an export without any inactive student. Usually
	// that means the export leaves them out, and nobody would be disabled on time.
	AllowNoInactive bool
}

// OneRoster holds the choices that the OneRoster standard leaves open. Like
// Mapping, it has everything that changes what a file means.
type OneRoster struct {
	StudentKey StudentKey

	// These translate a cell. A value that is not listed is used as it is.
	Grades      map[string]core.Grade
	SchoolCodes map[string]string
}

// StudentKey says which OneRoster ID is the permanent student number.
type StudentKey struct {
	Column string // one of the Key columns
	Type   string // the type of ID to use, only for KeyUserIDs
}

// The columns of users.csv that can hold the student number.
const (
	KeyIdentifier = "identifier"
	KeySourcedID  = "sourcedId"
	KeyUserIDs    = "userIds" // holds several IDs, each with a type
)

// SourceType is a format of SIS export.
type SourceType string

// The known export formats.
const (
	SourceOneRoster SourceType = "oneroster-csv"
	SourceMapped    SourceType = "mapped-csv"
)

// Target is a directory that Enrollwright writes to.
type Target string

// The known targets.
const (
	TargetAD     Target = "active_directory"
	TargetEntra  Target = "entra"
	TargetGoogle Target = "google"
)

// Username says how usernames are made.
type Username struct {
	Templates    []string // tried in order; at least one
	OnCollision  CollisionAction
	OnNameChange NameChangeAction
}

// CollisionAction is what to do when every username template is taken.
type CollisionAction string

// CollisionAppendNumber adds a number to the username.
const CollisionAppendNumber CollisionAction = "append_number"

// NameChangeAction is what to do when a student's name changes. None of them
// renames the account.
type NameChangeAction string

// The known actions for a name change.
const (
	NameChangeKeep NameChangeAction = "keep"
	NameChangeFlag NameChangeAction = "flag"
)

// PasswordPassphrase is the Password.Initial value that asks for a generated
// passphrase.
const PasswordPassphrase = "passphrase"

// Password says how first passwords are made.
type Password struct {
	Initial   string // PasswordPassphrase or a template
	MinLength int    // MinPasswordLength to MaxPasswordLength
	// ForceChangeFromGrade is not set if nobody has to change the password.
	ForceChangeFromGrade core.Grade
}

// Google allows 8 to 100 characters.
const (
	MinPasswordLength = 8
	MaxPasswordLength = 100
)

// Placement says which OU an account goes in.
type Placement struct {
	Mode PlacementMode
	OU   string // template

	// ManagedOUs lists the OUs whose accounts Enrollwright may touch, with
	// everything below them. Each is the names from the top down. There is at
	// least one, and none is the top level itself.
	ManagedOUs [][]string
}

// PlacementMode is what student OUs are based on.
type PlacementMode string

// The known placement modes.
const (
	PlacementGrade  PlacementMode = "grade"
	PlacementCohort PlacementMode = "cohort"
)

// Group is a group that students are added to.
type Group struct {
	Name string // template
}

// Lifecycle says when accounts are disabled.
type Lifecycle struct {
	InactiveDisableAfter         Days
	GraduateDisableAfter         Days
	MissingImportsBeforeInactive int // at least 1
	CreatePreEnrolled            bool
	// GraduatesFrom is the first day on which a student in grade 12 who leaves
	// counts as a graduate, even if the SIS doesn't say so. The last one is
	// Rollover.Closes.
	GraduatesFrom MonthDay
	// HoldingOU is where disabled accounts go, from the top down. It is inside a
	// managed OU. If it is empty, they stay where they are.
	HoldingOU []string
}

// IsGraduation reports whether a day is one on which a whole class may leave.
func (s *Settings) IsGraduation(t time.Time) bool {
	day := MonthDay{t.Month(), t.Day()}
	return !day.Before(s.Lifecycle.GraduatesFrom) && !s.Rollover.Closes.Before(day)
}

// Days is a number of calendar days in the district's time zone. It is not a
// time.Duration, because a day is not always 24 hours.
type Days int

// Rollover describes the yearly grade change. Opens is always before Closes in
// the same calendar year.
type Rollover struct {
	Opens          MonthDay
	Closes         MonthDay
	ResetPasswords bool
	// The SIS counts as moved to the new year once ReadyPercent of the students
	// went up one grade in ReadyImports imports in a row.
	ReadyPercent float64
	ReadyImports int
}

// SISMayMove returns the first day on which the SIS can move students up: June 1,
// or the start of the window if that is earlier. It can be any day from then
// until the window closes.
func (r Rollover) SISMayMove() MonthDay {
	june := MonthDay{time.June, 1}
	if r.Opens.Before(june) {
		return r.Opens
	}
	return june
}

// MonthDay is a date that comes round every year. It is never February 29.
type MonthDay struct {
	Month time.Month
	Day   int
}

// Before reports whether m comes earlier in the calendar year than other.
func (m MonthDay) Before(other MonthDay) bool {
	if m.Month != other.Month {
		return m.Month < other.Month
	}
	return m.Day < other.Day
}

// String returns the date as MM-DD.
func (m MonthDay) String() string {
	return fmt.Sprintf("%02d-%02d", int(m.Month), m.Day)
}

// Limits holds the safety limits a district can tune.
type Limits struct {
	MaxDisablePercent    float64
	MaxImportDropPercent float64
	// StopAfterFailures is how many changes in a row can fail before a run stops.
	StopAfterFailures int
}

// MaxLimitPercent is the highest value for either limit. At 100 percent a
// limit could never trip.
const MaxLimitPercent = 25

// The range of Rollover.ReadyPercent, and the highest Rollover.ReadyImports. Below
// half, a few corrections in a small district could look like a rollover.
const (
	MinReadyPercent = 50
	MaxReadyImports = 10
)

// MaxStopAfterFailures is the highest value for Limits.StopAfterFailures.
const MaxStopAfterFailures = 100

// defaults returns the settings used for keys that are left out. Required keys
// have no default.
func defaults() Settings {
	grade3, err := core.ParseGrade("3")
	if err != nil {
		panic(err) // can't happen
	}
	return Settings{
		Source:    Source{SettleFor: time.Minute},
		Username:  Username{OnCollision: CollisionAppendNumber, OnNameChange: NameChangeKeep},
		Password:  Password{Initial: PasswordPassphrase, MinLength: MinPasswordLength, ForceChangeFromGrade: grade3},
		Lifecycle: Lifecycle{InactiveDisableAfter: 0, GraduateDisableAfter: 60, MissingImportsBeforeInactive: 3, GraduatesFrom: MonthDay{time.May, 1}},
		Rollover:  Rollover{Opens: MonthDay{time.July, 1}, Closes: MonthDay{time.August, 31}, ReadyPercent: 80, ReadyImports: 2},
		Limits:    Limits{MaxDisablePercent: 2, MaxImportDropPercent: 5, StopAfterFailures: 20},
	}
}
