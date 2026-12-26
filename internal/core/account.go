// SPDX-License-Identifier: AGPL-3.0-or-later

package core

// Account is an account that exists in a target directory.
type Account struct {
	TargetID      string // the directory's own lasting ID
	StudentNumber string // empty if not linked
	Username      string
	Aliases       []string // other names that can't be given to anyone else
	Email         string
	Enabled       bool
	Placement     string
	Groups        []string
	Fields        map[string]string
	Privileged    bool   // has any admin role
	ReadOnly      bool   // managed by another system
	Version       string // changes whenever the account changes
}

// DesiredAccount is the account a student should have in one target.
type DesiredAccount struct {
	Target        string // the target's name in the settings
	StudentNumber string
	Username      string
	Email         string
	Enabled       bool
	Placement     string
	Groups        []string
	Fields        map[string]string // only fields Enrollwright owns
}
