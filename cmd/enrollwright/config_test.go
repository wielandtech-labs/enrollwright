// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigCheck(t *testing.T) {
	valid := filepath.Join("..", "..", "internal", "config", "testdata", "example.yaml")
	invalid := filepath.Join(t.TempDir(), "enrollwright.yaml")
	if err := os.WriteFile(invalid, []byte("colour: blue\nemail:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	tests := []struct {
		name       string
		args       []string
		code       int
		wantStdout string
		wantStderr []string // each must appear
	}{
		{"valid", []string{"--config", valid}, 0, valid + ": settings are valid\n", nil},
		{"every problem", []string{"--config", invalid}, 2, "", []string{invalid + ":1: colour: ", invalid + ":2: email: ", "source.path: "}},
		{"unreadable", []string{"--config", missing}, 1, "", []string{"can't read the settings file", missing}},
		{"no path", nil, 2, "", []string{usage}},
		{"extra argument", []string{"--config", valid, "extra"}, 2, "", []string{usage}},
		{"unknown flag", []string{"--config", valid, "--force"}, 2, "", []string{usage}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(append([]string{"config", "check"}, tt.args...), &stdout, &stderr); code != tt.code {
				t.Errorf("exit code = %d, want %d", code, tt.code)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			for _, want := range tt.wantStderr {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), want)
				}
			}
			if tt.wantStderr == nil && stderr.Len() != 0 {
				t.Errorf("stderr = %q, want it empty", stderr.String())
			}
		})
	}
}
