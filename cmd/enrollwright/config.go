// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// configCheck returns 0 for valid settings, 2 for invalid ones or wrong
// arguments, and 1 if the file can't be read.
func configCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("config", "", "")
	if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}

	_, err := config.Load(*path)
	var problems config.Problems
	switch {
	case errors.As(err, &problems):
		_, _ = fmt.Fprintln(stderr, problems)
		return 2
	case err != nil:
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s: settings are valid\n", *path); err != nil {
		return 1
	}
	return 0
}
