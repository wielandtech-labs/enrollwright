// SPDX-License-Identifier: AGPL-3.0-or-later

package passwords

import (
	"crypto/rand"
	_ "embed" // for the word lists
	"math/big"
	"slices"
	"strings"
	"unicode"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

//go:embed words-short.txt
var shortText string

//go:embed words-long.txt
var longText string

var (
	shortWords = strings.Fields(shortText)
	longWords  = strings.Fields(longText)
)

// Without 0 and 1, which look like letters on paper.
const digits = "23456789"

const maxTries = 10_000

// generate makes a passphrase such as Maple-River-Candle-47, or a simpler one
// such as Frog-Lamp-27. It has at least minLength characters, and none of the
// names in it. It returns false if it finds none, which only happens if the names
// leave hardly any words.
func generate(simple bool, minLength int, names []string) (core.Secret, bool) {
	words, count := longWords, 3
	if simple {
		words, count = shortWords, 2
	}
	parts := nameParts(names)
	for range maxTries {
		text := phrase(words, count, minLength)
		folded := strings.ToLower(text)
		if len(text) <= config.MaxPasswordLength &&
			!slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(folded, part) }) {
			return core.NewSecret(text), true
		}
	}
	return core.Secret{}, false
}

// Passphrase makes a new passphrase for a student, also in a district that uses a
// template for first passwords. The usernames are those of all the student's
// accounts.
func Passphrase(s core.Student, usernames []string, minLength int) (core.Secret, error) {
	password, ok := generate(simpleFor(s.Grade), minLength, append([]string{s.First, s.Middle, s.Last, s.Preferred}, usernames...))
	if !ok {
		return core.Secret{}, noPassphrase
	}
	return password, nil
}

// phrase uses each word at most once.
func phrase(words []string, count, minLength int) string {
	number := string([]byte{digits[random(len(digits))], digits[random(len(digits))]})
	var b strings.Builder
	used := map[string]bool{}
	for len(used) < count || b.Len()+len(number) < minLength {
		word := words[random(len(words))]
		if used[word] {
			continue
		}
		used[word] = true
		b.WriteString(strings.ToUpper(word[:1]) + word[1:] + "-")
	}
	return b.String() + number
}

func random(n int) int {
	i, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err) // crypto/rand never fails
	}
	return int(i.Int64())
}

// nameParts splits names as AD does. By default AD refuses a password that has
// the username or a part of the display name in it, in any letter case. It
// ignores parts of fewer than three characters.
func nameParts(names []string) []string {
	var parts []string
	for _, name := range names {
		for _, part := range append(strings.FieldsFunc(name, func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(",.-_#'’", r)
		}), name) {
			if len([]rune(part)) >= 3 {
				parts = append(parts, strings.ToLower(part))
			}
		}
	}
	return parts
}
