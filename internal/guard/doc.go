// SPDX-License-Identifier: AGPL-3.0-or-later

// Package guard enforces the limits and refusals that stop an unsafe import or
// plan. It is pure: no network, no database, no clock.
//
// CheckImport runs before an import is saved. Check runs twice on a plan: when
// it is made, and again immediately before it is applied, with the accounts as
// they are then. Code that applies changes must accept only a Checked, which
// nothing but Check can fill.
//
// Three things are up to whoever applies a plan:
//
//   - If the second check needs approval and the plan has none, nothing may be
//     applied, even if the first check needed no approval.
//   - A plan that is resumed holds only the changes that are left. The ones for
//     an account that was already created need its ID, or they are refused.
//   - A create is refused if the student has an account by now. The one exception
//     is an account with every value that the create would set: an earlier run
//     made it, but its result was lost. Repeating the create must find it.
//   - Check doesn't compare versions. Connectors refuse a change to an account
//     that is no longer as it was.
package guard
