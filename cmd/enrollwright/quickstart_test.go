// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Every command in docs/quickstart.md runs in the shell that a reader would use:
// PowerShell on Windows, sh elsewhere. Only getting the source is left out.
func TestQuickstart(t *testing.T) {
	t.Parallel() // it waits ten real seconds for the export to settle
	const root = "../.."
	folder := t.TempDir()
	for _, name := range []string{"docs/quickstart.yaml", "testdata/directory/empty.csv"} {
		write(t, filepath.Join(folder, name), readFile(t, filepath.Join(root, name)))
	}

	guide := strings.ReplaceAll(readFile(t, filepath.Join(root, "docs/quickstart.md")), "\r\n", "\n")
	previews := 0
	for i, block := range strings.Split(guide, "```sh\n") {
		if i == 0 {
			continue
		}
		commands, _, _ := strings.Cut(block, "\n```")
		for command := range strings.SplitSeq(commands, "\n") {
			dir, wantCode := folder, 0
			switch {
			case strings.HasPrefix(command, "git clone "), command == "cd enrollwright":
				continue
			case strings.HasPrefix(command, "go build "):
				dir = root
				command = strings.Replace(command, "-o bin/", "-o '"+filepath.ToSlash(folder)+"/bin/'", 1)
			case strings.Contains(command, " preview "):
				previews++
				if wantCode = 11; previews == 4 { // the broken export
					wantCode = 2
				}
			}
			shell := exec.CommandContext(t.Context(), "sh", "-c", command)
			if runtime.GOOS == "windows" {
				shell = exec.CommandContext(t.Context(), "powershell", "-NoProfile", "-NonInteractive", "-Command",
					"$ErrorActionPreference = 'Stop'; "+command+"; exit $LASTEXITCODE")
			}
			shell.Dir = dir
			out, err := shell.Output() // PowerShell treats stderr differently if it is merged
			code := 0
			if exit, ok := errors.AsType[*exec.ExitError](err); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("%s: %v", command, err)
			}
			if code != wantCode {
				t.Fatalf("%s: exit code %d, want %d\n%s", command, code, wantCode, out)
			}
			if previews == 1 && wantCode == 11 {
				sample := strings.SplitAfter(guide, "```text\n")[1]
				sample, _, _ = strings.Cut(sample, "```")
				got := strings.ReplaceAll(string(out), "\r\n", "\n")
				if i := strings.Index(got, "Changes by"); i > 0 {
					got = got[i:] // the lines before have a date
				}
				if got != sample {
					t.Errorf("the guide shows\n%s\nbut the preview prints\n%s", sample, got)
				}
			}
		}
	}
	if previews != 4 {
		t.Errorf("the guide has %d previews, so this test reads it wrongly", previews)
	}
	if _, err := os.Stat(filepath.Join(folder, "demo", "changes.csv")); err != nil {
		t.Error(err)
	}
}
