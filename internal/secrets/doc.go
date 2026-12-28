// SPDX-License-Identifier: AGPL-3.0-or-later

// Package secrets stores connector credentials, and encrypts first passwords
// before they go into the database.
//
// Each credential is one file in a folder. On Windows the file is encrypted
// with DPAPI for that machine. Elsewhere it is protected only by its
// permissions, so that a mounted folder of secrets works too.
package secrets
