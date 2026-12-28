// SPDX-License-Identifier: AGPL-3.0-or-later

// Package connector holds what the connectors share. Each one is in a package
// below this one.
package connector

import "context"

// Checker is implemented by a connector that can test its own access, for
// "enrollwright target check".
type Checker interface {
	// Check tests each permission the connector needs, and changes nothing. The
	// error says why nothing could be tested, such as a refused sign-in.
	Check(ctx context.Context) ([]Check, error)
}

// Check is the result of testing one permission.
type Check struct {
	Permission string // in the words of the directory's own admin pages
	State      CheckState
	Detail     string // what to do about it; can be empty
}

// CheckState says whether a permission is there.
type CheckState string

// The results of a check.
const (
	CheckOK          CheckState = "ok"
	CheckMissing     CheckState = "missing"
	CheckUnconfirmed CheckState = "not confirmed"
	// CheckNote is something for a person to consider. A run works all the same.
	CheckNote CheckState = "note"
)
