// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"runtime/debug"
	"testing"
)

func TestRunVersion(t *testing.T) {
	oldVersion, oldCommit, oldDate := version, commit, date
	t.Cleanup(func() { version, commit, date = oldVersion, oldCommit, oldDate })
	version, commit, date = "v1.2.3", "abc123", "2027-07-01T00:00:00Z"

	var stdout, stderr bytes.Buffer
	if code := run([]string{"version"}, &stdout, &stderr); code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	want := "enrollwright v1.2.3\ncommit: abc123\nbuilt:  2027-07-01T00:00:00Z\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want it empty", stderr.String())
	}
}

func TestRunRefusesAnythingElse(t *testing.T) {
	for _, args := range [][]string{nil, {"nonsense"}, {"version", "extra"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit code = %d, want 2", args, code)
		}
		if stdout.Len() != 0 {
			t.Errorf("run(%q) stdout = %q, want it empty", args, stdout.String())
		}
		if stderr.String() != usage {
			t.Errorf("run(%q) stderr = %q, want the usage text", args, stderr.String())
		}
	}
}

func TestResolveBuild(t *testing.T) {
	info := func(version, modified string) *debug.BuildInfo {
		return &debug.BuildInfo{
			Main: debug.Module{Version: version},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "abc123"},
				{Key: "vcs.modified", Value: modified},
				{Key: "vcs.time", Value: "2027-01-01T00:00:00Z"},
			},
		}
	}
	tests := []struct {
		name  string
		flags build
		info  *debug.BuildInfo
		want  build
	}{
		{"nothing known", build{}, nil, build{unknown, unknown, unknown}},
		{"no version control", build{}, &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, build{unknown, unknown, unknown}},
		{"plain go build", build{}, info("v1.2.3", "false"), build{"v1.2.3", "abc123", unknown}},
		{"uncommitted changes", build{}, info("(devel)", "true"), build{unknown, "abc123-dirty", unknown}},
		{"linker flags win", build{"v2", "def456", "today"}, info("v1.2.3", "false"), build{"v2", "def456", "today"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveBuild(tt.flags, tt.info); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
