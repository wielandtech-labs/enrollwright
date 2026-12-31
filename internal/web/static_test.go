// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// A copied file is the one that a person approved, and its README says so.
func TestCopiedFiles(t *testing.T) {
	for path, want := range map[string]string{
		"static/htmx.min.js":                      "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717",
		"static/htmx.LICENSE":                     "d3d2456f76414f2456104660ebd65aff1c04cd7966b942bdabd63f3cdb316a38",
		"testdata/axe-core/axe.min.js":            "29348999450cdf2849a8e70b7912fc2da85a849da39c0d0d5394f51d4a9ed95c",
		"testdata/axe-core/LICENSE":               "af175b9d96ee93c21a036152e1b905b0b95304d4ae8c2c921c7609100ba8df7e",
		"testdata/axe-core/LICENSE-3RD-PARTY.txt": "4f8563870d0fca38bbc3e00b6f670cb7fa9f380ba9f26a7f7d1184a6b18b1653",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("the SHA-256 of %s is %s, want %s", path, got, want)
		}
		readme, err := os.ReadFile(filepath.Join(filepath.Dir(path), "README.md"))
		if err != nil || !strings.Contains(string(readme), want) {
			t.Errorf("README.md does not have the SHA-256 of %s: %v", path, err)
		}
	}
	b := newSite(t, config.SignInGoogle)
	if res := b.get("/static/htmx.min.js"); body(t, res) != string(htmx) || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") {
		t.Error("the script is not served as it is")
	}
}
