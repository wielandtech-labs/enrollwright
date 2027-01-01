// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package main

import "golang.org/x/sys/unix"

// writable reports whether this user may make and delete files in a folder, without
// trying it. Known is false if the system can't tell.
func writable(folder string) (ok, known bool) {
	return unix.Access(folder, unix.W_OK|unix.X_OK) == nil, true
}
