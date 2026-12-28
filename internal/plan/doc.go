// SPDX-License-Identifier: AGPL-3.0-or-later

// Package plan compares desired accounts with existing ones and orders the
// changes. It is pure: no network, no database, no clock.
//
// Whoever applies a plan has to know two things about its changes:
//
//   - Every BaseVersion is the version of the account when the plan was made.
//     Later changes to the same account need the version that the change before
//     them returned.
//   - A new account has no ID yet, so its add_group changes have no TargetID
//     and no BaseVersion. Both come from the result of its create.
package plan
