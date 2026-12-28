// SPDX-License-Identifier: AGPL-3.0-or-later

// Package planstore saves plans, and decides what may happen to each one.
//
// A plan can be edited in the database, so codes made with a key outside the
// database cover all of it. Nothing here returns the changes of a plan that was
// edited, and only Start allows a plan to be applied.
package planstore
