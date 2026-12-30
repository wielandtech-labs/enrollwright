// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package main

import (
	"fmt"
	"io"
)

// serveAsService is only for Windows. Systemd runs "serve" like any other command.
func serveAsService([]string) (code int, isService bool) { return 0, false }

func serviceCommand(_ serviceOptions, _, stderr io.Writer) int {
	_, _ = fmt.Fprint(stderr, `enrollwright: the service commands are for Windows. On Linux, use systemd:
  systemctl enable --now enrollwright   install and start
  systemctl stop enrollwright           stop after the current change
  journalctl -u enrollwright            read the messages
docs/background-service.md explains the setup.
`)
	return 2
}
