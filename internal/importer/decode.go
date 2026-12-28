// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"bytes"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// decode returns the file as UTF-8 without a byte order mark. It accepts UTF-8
// and Windows-1252, and refuses a file that could be either: reading UTF-8 as
// Windows-1252 would garble every accented name.
func decode(data []byte) ([]byte, error) {
	text, marked := bytes.CutPrefix(data, []byte("\ufeff"))
	switch {
	case len(bytes.TrimSpace(text)) == 0:
		return nil, reject("the file is empty")
	// UTF-16 text has a zero byte beside every plain letter.
	case bytes.IndexByte(text, 0) >= 0:
		return nil, reject("the file is not plain text in UTF-8 or Windows-1252; it may be UTF-16 or a spreadsheet")
	case utf8.Valid(text):
		return text, nil
	case marked || hasUTF8Letter(text):
		return nil, reject("the file is UTF-8 with damaged characters; export it again")
	// Windows-1252 gives these bytes no meaning.
	case containsAnyByte(text, 0x81, 0x8d, 0x8f, 0x90, 0x9d):
		return nil, reject("the file is not in UTF-8 or Windows-1252")
	}
	return charmap.Windows1252.NewDecoder().Bytes(text)
}

// hasUTF8Letter reports whether any character is stored as UTF-8 stores
// accented letters. In real Windows-1252 text, those bytes would be an unlikely
// pair such as Ã©.
func hasUTF8Letter(text []byte) bool {
	for len(text) > 0 {
		r, size := utf8.DecodeRune(text)
		if r != utf8.RuneError && size > 1 {
			return true
		}
		text = text[size:]
	}
	return false
}

func containsAnyByte(text []byte, bad ...byte) bool {
	for _, b := range bad {
		if bytes.IndexByte(text, b) >= 0 {
			return true
		}
	}
	return false
}
