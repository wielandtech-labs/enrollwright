// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build race

package apply

// The race detector makes the database about 12 times slower, so a whole district
// would take minutes. Without it, the test has 10,000 students.
const districtSize = 1_000
