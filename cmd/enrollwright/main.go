// SPDX-License-Identifier: AGPL-3.0-or-later

// Command enrollwright keeps student accounts in step with a school district's
// student information system.
package main

import (
	"fmt"
	"io"
	"os"
)

const usage = `Usage: enrollwright <command>

Commands:
  devdata   Write made-up student exports for development and tests
  version   Print the version, commit and build date
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run carries out one command and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		if _, err := fmt.Fprint(stdout, currentBuild()); err != nil {
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "devdata" {
		return runDevdata(args[1:], stdout, stderr)
	}
	// Nothing useful can be done if writing to stderr fails.
	_, _ = fmt.Fprint(stderr, usage)
	return 2
}
