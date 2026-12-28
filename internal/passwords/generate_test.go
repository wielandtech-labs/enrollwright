// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"regexp"
	"strings"
	"testing"
)

func TestWordLists(t *testing.T) {
	for name, tt := range map[string]struct {
		words   []string
		pattern string
		atLeast int
	}{
		"short": {shortWords, `^[a-z]{3,4}$`, 300},
		"long":  {longWords, `^[a-z]{4,6}$`, 700},
	} {
		pattern, seen := regexp.MustCompile(tt.pattern), map[string]bool{}
		for _, w := range tt.words {
			if !pattern.MatchString(w) || seen[w] {
				t.Errorf("%s: %q is a duplicate or doesn't fit %s", name, w, tt.pattern)
			}
			seen[w] = true
		}
		if len(seen) < tt.atLeast {
			t.Errorf("%s: only %d words", name, len(seen))
		}
	}
}

func TestGenerate(t *testing.T) {
	for _, tt := range []struct {
		simple    bool
		minLength int
		pattern   string
	}{
		{true, 8, `^([A-Z][a-z]{2,3}-){2}[2-9]{2}$`},
		{false, 8, `^([A-Z][a-z]{3,5}-){3}[2-9]{2}$`},
		{true, 30, `^([A-Z][a-z]{2,3}-){5,7}[2-9]{2}$`},
		{false, 94, `^([A-Z][a-z]{3,5}-){13,19}[2-9]{2}$`},
	} {
		pattern, seen := regexp.MustCompile(tt.pattern), map[string]bool{}
		for range 500 {
			password, ok := generate(tt.simple, tt.minLength, []string{"Al"})
			text := password.Reveal()
			if !ok || !pattern.MatchString(text) || len(text) < tt.minLength || len(text) > 100 {
				t.Fatalf("simple %v, at least %d: %q", tt.simple, tt.minLength, text)
			}
			seen[text] = true
		}
		if len(seen) < 490 { // two short words give about 8 million
			t.Errorf("simple %v: only %d of 500 differ", tt.simple, len(seen))
		}
	}
	if _, ok := generate(false, 100, nil); !ok {
		t.Error("no password of the greatest length")
	}
}

// AD refuses a password with the username or a part of the name in it.
func TestGenerateLeavesOutNames(t *testing.T) {
	names := []string{"Maple", "O'River-Stone", "Candle Lake", "27mstone"}
	for range 3000 {
		password, ok := generate(false, 8, names)
		if !ok {
			t.Fatal("no password")
		}
		for _, part := range []string{"maple", "river", "stone", "candle", "lake"} {
			if strings.Contains(strings.ToLower(password.Reveal()), part) {
				t.Fatalf("%q has %q in it", password.Reveal(), part)
			}
		}
	}
	// A name that no password can avoid must not run forever.
	if _, ok := generate(false, 8, strings.Fields(longText)); ok {
		t.Error("a password without any word of the list")
	}
}
