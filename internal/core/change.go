// SPDX-License-Identifier: AGPL-3.0-or-later

package core

// ChangeKind says what a Change does. There is no kind that deletes.
type ChangeKind string

// The known kinds of change.
const (
	ChangeCreate      ChangeKind = "create"
	ChangeUpdate      ChangeKind = "update"
	ChangeMove        ChangeKind = "move"
	ChangeDisable     ChangeKind = "disable"
	ChangeEnable      ChangeKind = "enable"
	ChangeSetPassword ChangeKind = "set_password"
	ChangeAddGroup    ChangeKind = "add_group"
	ChangeRemoveGroup ChangeKind = "remove_group"
	ChangeCreateOU    ChangeKind = "create_ou"
)

// Valid reports whether the kind is one of the known ones.
func (k ChangeKind) Valid() bool {
	switch k {
	case ChangeCreate, ChangeUpdate, ChangeMove, ChangeDisable, ChangeEnable,
		ChangeSetPassword, ChangeAddGroup, ChangeRemoveGroup, ChangeCreateOU:
		return true
	}
	return false
}

// Keys for Change.Before and Change.After. The planner and every connector use
// these, so that they agree on what each value means. Use FieldKey for a key
// from Account.Fields.
const (
	KeyStudentNumber = "student_number"
	KeyUsername      = "username"
	KeyEmail         = "email"
	KeyEnabled       = "enabled"   // "true" or "false"
	KeyPlacement     = "placement" // also the path for create_ou
	KeyGroup         = "group"     // one group for each change

	// KeyMustChangePassword is only for create and set_password, and only with
	// the value "true". The student must then choose a new password at the next
	// sign-in. Without it, the account doesn't ask for one after the change.
	KeyMustChangePassword = "must_change_password"
)

// Names for Account.Fields and DesiredAccount.Fields. Each connector maps them
// to the attributes of its own directory.
const (
	FieldFirstName   = "first_name"
	FieldLastName    = "last_name"
	FieldDisplayName = "display_name"
	FieldDepartment  = "department"
	FieldTitle       = "title"
	FieldOffice      = "office"
	FieldCompany     = "company"
)

// FieldKey returns the Before and After key for a name in Account.Fields. The
// prefix keeps a district's own field, such as "email", apart from the keys
// above.
func FieldKey(name string) string {
	return "field." + name
}

// Change is one step of a plan, for one target.
type Change struct {
	ID            string // the same on every retry
	Kind          ChangeKind
	StudentNumber string // empty for create_ou
	TargetID      string // empty for create and create_ou
	Before        map[string]string
	After         map[string]string
	Password      Secret // only for create and set_password
	BaseVersion   string // the Account.Version the change was based on
	Reason        string
}

// Result describes an account after a change. Later changes to the same account
// in the same plan need both values.
type Result struct {
	TargetID string
	Version  string
}
