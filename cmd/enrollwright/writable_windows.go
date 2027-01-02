// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// writable can't tell on Windows without making a file.
func writable(string) (ok, known bool) { return false, false }
