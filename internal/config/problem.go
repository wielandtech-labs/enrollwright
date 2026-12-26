// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
)

// Problem is one mistake in a settings file. It never holds the value from the
// file, which could be a credential.
type Problem struct {
	File    string
	Line    int
	Key     string // such as username.templates[0]; empty for the whole file
	Message string // includes what is allowed
}

// String returns the problem as file:line: key: message.
func (p Problem) String() string {
	if p.Key == "" {
		return fmt.Sprintf("%s:%d: %s", p.File, p.Line, p.Message)
	}
	return fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Key, p.Message)
}

// Problems is the error for an invalid settings file. It holds every problem
// found, in line order.
type Problems []Problem

// Error returns one problem on each line.
func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}
