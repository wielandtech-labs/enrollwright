// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

const madeUpSecret = "Hunter2-made-up"

// runSecretsTest fails if the output contains the secret.
func runSecretsTest(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runSecrets(args, strings.NewReader(stdin), &out, &errOut)
	if strings.Contains(out.String()+errOut.String(), madeUpSecret) {
		t.Errorf("secrets %q printed the secret", args)
	}
	return code, out.String(), errOut.String()
}

func TestSecretsCommands(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "secrets")
	steps := []struct {
		stdin          string
		args           []string
		code           int
		stdout, stderr string
	}{
		{"", []string{"list", "--secrets", folder}, 0, "", "No credentials"},
		{madeUpSecret + "\n", []string{"set", "google", "--secrets", folder}, 0, "Stored google.\n", ""},
		{madeUpSecret, []string{"set", "--secrets", folder, "entra"}, 0, "Stored entra.\n", ""},
		{"", []string{"list", "--secrets", folder}, 0, "entra\ngoogle\n", ""},
		{"", []string{"delete", "entra", "--secrets", folder}, 0, "Deleted entra", ""},
		{"", []string{"delete", "entra", "--secrets", folder}, 1, "", "secret not found"},
		{"", []string{"set", "google", "--secrets", folder}, 1, "", "empty"},
		{strings.Repeat("x", maxSecretSize+1), []string{"set", "google", "--secrets", folder}, 1, "", "64 KiB"},
		{"x", []string{"set", "data-key", "--secrets", folder}, 1, "", "itself"},
		{"x", []string{"set", "audit-key", "--secrets", folder}, 1, "", "itself"},
		// Credentials typed in the wrong place.
		{"", []string{"set", "google", madeUpSecret, "--secrets", folder}, 2, "", "command history"},
		{"", []string{"set", "google", "-" + madeUpSecret}, 2, "", secretsUsage},
		{"", []string{"set", madeUpSecret, "--secrets", folder}, 1, "", "not a usable secret name"},
		{"", []string{madeUpSecret}, 2, "", secretsUsage},
		{"", nil, 2, "", secretsUsage},
		{"", []string{"set"}, 2, "", secretsUsage},
		{"", []string{"get", "google"}, 2, "", secretsUsage},
		{"", []string{"list", "google"}, 2, "", secretsUsage},
		{"", []string{"list", "--service-account", "x"}, 2, "", secretsUsage},
	}
	for _, tt := range steps {
		code, stdout, stderr := runSecretsTest(t, tt.stdin, tt.args...)
		if code != tt.code || !strings.Contains(stdout, tt.stdout) || !strings.Contains(stderr, tt.stderr) ||
			(tt.stdout == "") != (stdout == "") || (tt.stderr == "") != (stderr == "") {
			t.Errorf("secrets %d args: code = %d, want %d\nstdout: %s\nstderr: %s", len(tt.args), code, tt.code, stdout, stderr)
		}
	}

	s, err := secrets.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get("google"); err != nil || got.Reveal() != madeUpSecret {
		t.Errorf("the failed commands changed the stored value: %v", err)
	}
}

func TestRunSecretsIsConnected(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"secrets"}, &stdout, &stderr); code != 2 || stderr.String() != secretsUsage {
		t.Errorf("code = %d, stderr = %q", code, stderr.String())
	}
}

func TestPromptTwice(t *testing.T) {
	for _, second := range []string{madeUpSecret, "typo"} {
		answers := []string{madeUpSecret, second}
		var stderr bytes.Buffer
		got, err := promptTwice("google", &stderr, func() ([]byte, error) {
			answer := answers[0]
			answers = answers[1:]
			return []byte(answer), nil
		})
		if same := second == madeUpSecret; same != (err == nil) || same != (got.Reveal() == madeUpSecret) {
			t.Errorf("second answer %q: %v", second, err)
		}
		if strings.Contains(stderr.String(), madeUpSecret) {
			t.Error("the prompt shows the value")
		}
	}
	failed := errors.New("terminal closed")
	if _, err := promptTwice("google", &bytes.Buffer{}, func() ([]byte, error) { return nil, failed }); !errors.Is(err, failed) {
		t.Error(err)
	}
}
