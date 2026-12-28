// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"strings"
	"testing"
)

func TestFoldCaseMatchesEqualFold(t *testing.T) {
	words := []string{"asmith", "ASmith", "bsmith", "é", "É", "e", "ß", "ẞ", "k", "K", "\u212a", "σ", "ς", "Σ", "7"}
	for _, a := range words {
		for _, b := range words {
			if got, want := FoldCase(a) == FoldCase(b), strings.EqualFold(a, b); got != want {
				t.Errorf("%q and %q: same key = %v, want %v", a, b, got, want)
			}
		}
	}
}
