// SPDX-License-Identifier: AGPL-3.0-or-later

// Package ad reads and changes student accounts in Active Directory.
//
// It always uses LDAPS and checks the domain controller's certificate. One
// controller is used from the plan to the end of its run, because the others get
// changes only after a delay.
//
// An error can contain a directory's own message, and so a student's name. It
// must not be logged.
package ad
