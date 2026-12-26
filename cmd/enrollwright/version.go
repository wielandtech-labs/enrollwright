// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"runtime/debug"
)

// Set by `make build` through -ldflags "-X main.version=...".
var (
	version string
	commit  string
	date    string
)

const unknown = "unknown"

type build struct {
	version, commit, date string
}

func (b build) String() string {
	return fmt.Sprintf("enrollwright %s\ncommit: %s\nbuilt:  %s\n", b.version, b.commit, b.date)
}

func currentBuild() build {
	info, _ := debug.ReadBuildInfo()
	return resolveBuild(build{version, commit, date}, info)
}

// resolveBuild fills whatever the linker flags left empty from the information
// Go embeds in the binary. Go does not record a build date, so that one stays
// unknown rather than passing off the commit date as the build date.
func resolveBuild(b build, info *debug.BuildInfo) build {
	if info != nil {
		if b.version == "" && info.Main.Version != "(devel)" {
			b.version = info.Main.Version
		}
		if b.commit == "" {
			b.commit = embeddedCommit(info)
		}
	}
	for _, field := range []*string{&b.version, &b.commit, &b.date} {
		if *field == "" {
			*field = unknown
		}
	}
	return b
}

func embeddedCommit(info *debug.BuildInfo) string {
	var revision string
	var modified bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision != "" && modified {
		return revision + "-dirty"
	}
	return revision
}
