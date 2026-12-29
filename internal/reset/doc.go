// SPDX-License-Identifier: AGPL-3.0-or-later

// Package reset gives one student a new password in every target.
//
// The password is saved, encrypted, before anything is sent. If a later target
// can't be written, it stays saved until Retry has written that one too.
package reset
