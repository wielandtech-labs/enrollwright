// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"strings"
	"unicode"
)

// FoldCase returns the same text for any two strings that strings.EqualFold
// calls equal. Use it to compare usernames, so that every package agrees on
// which ones are the same.
func FoldCase(s string) string {
	return strings.Map(func(r rune) rune {
		// SimpleFold steps through the letters that differ only by case, and
		// starts over after the last. Pick the lowest.
		lowest := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			lowest = min(lowest, next)
		}
		return lowest
	}, s)
}
