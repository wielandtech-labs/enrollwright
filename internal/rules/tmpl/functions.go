// SPDX-License-Identifier: AGPL-3.0-or-later

package tmpl

import (
	"strings"
	"text/template"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// argument is a kind of function argument.
type argument int

const (
	text    argument = iota // a field, quoted text or a bracketed expression
	literal                 // quoted text that is not empty
	quoted                  // quoted text
	count                   // a whole number from 1 to MaxOutput
)

// signatures lists what each function takes before the value it works on, which
// always comes last.
var signatures = map[string][]argument{
	"lower":   {},
	"upper":   {},
	"initial": {},
	"slug":    {},
	"max":     {count},
	"first":   {count},
	"last":    {count},
	"pad":     {count},
	"replace": {literal, quoted},
	"default": {text},
}

// Parse adds these two to every template. They can't be used by name.
const (
	outputFunc = "_output"
	filledFunc = "_filled"
)

var functions = template.FuncMap{
	"lower":   on(strings.ToLower),
	"upper":   on(strings.ToUpper),
	"slug":    on(slug),
	"initial": on(func(s string) string { return first(1, slug(s)) }),
	"max":     onCount(first),
	"first":   onCount(first),
	"last":    onCount(last),
	"pad":     onCount(pad),
	"replace": func(from, to string, v any) (string, error) {
		return on(func(s string) string { return strings.ReplaceAll(s, from, to) })(v)
	},
	"default": func(fallback, v any) (string, error) {
		if filled(v) {
			return textOf(v)
		}
		return textOf(fallback)
	},
	outputFunc: textOf,
	filledFunc: filled,
}

// on turns a text function into a template function. Limiting the result here,
// and not only at the end, stops chained replace calls from using up memory.
func on(f func(string) string) func(any) (string, error) {
	return func(v any) (string, error) {
		s, err := textOf(v)
		if err != nil {
			return "", err
		}
		s = f(s)
		if utf8.RuneCountInString(s) > MaxOutput {
			return "", errTooLong
		}
		return s, nil
	}
}

func onCount(f func(int, string) string) func(int, any) (string, error) {
	return func(n int, v any) (string, error) {
		return on(func(s string) string { return f(n, s) })(v)
	}
}

func textOf(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	case value:
		if v.missing {
			return "", renderError("the student has no value for ." + v.field)
		}
		if v.used != nil {
			v.used[v.field] = v.text
		}
		return v.text, nil
	}
	return "", renderError("the template uses a value that is not text")
}

func filled(v any) bool {
	if field, ok := v.(value); ok {
		return !field.missing && field.text != "" // checking a field is not using it
	}
	s, err := textOf(v)
	return err == nil && s != ""
}

func first(n int, s string) string {
	r := []rune(s)
	return string(r[:min(n, len(r))])
}

func last(n int, s string) string {
	r := []rune(s)
	return string(r[max(0, len(r)-n):])
}

func pad(n int, s string) string {
	return strings.Repeat("0", max(0, n-utf8.RuneCountInString(s))) + s
}

// undecomposed holds Latin letters that Unicode does not treat as a plain
// letter with an accent.
var undecomposed = map[rune]string{
	'ß': "ss", 'æ': "ae", 'œ': "oe", 'þ': "th",
	'ø': "o", 'đ': "d", 'ð': "d", 'ħ': "h", 'ı': "i", 'ł': "l", 'ŋ': "n", 'ŧ': "t",
	'ɓ': "b", 'ɗ': "d", 'ƙ': "k", 'ƴ': "y",
}

// slug keeps only a to z and 0 to 9, after lowercasing and removing accents.
// Letters from other alphabets are dropped, so the result can be empty.
func slug(s string) string {
	return simplify(s, func(rune) bool { return false })
}

// NameKey returns the same text for two spellings of a name that differ only by
// case, accents, spaces or punctuation. Unlike slug it keeps the letters of
// every alphabet.
func NameKey(name string) string {
	return simplify(name, func(r rune) bool {
		// Accents belong to no alphabet. Other marks, such as Hindi vowels,
		// are part of the spelling.
		return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) && !unicode.Is(unicode.Inherited, r)
	})
}

// simplify lowercases s and spells it with a to z and 0 to 9 where it can. Of
// the other characters, it keeps only those that keep accepts.
func simplify(s string, keep func(rune) bool) string {
	var b strings.Builder
	// Decomposing splits an accented letter into the letter and its accent,
	// which can then be dropped by itself.
	for _, r := range norm.NFKD.String(s) {
		r = unicode.ToLower(r)
		if plain, ok := undecomposed[r]; ok {
			b.WriteString(plain)
		} else if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || keep(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
