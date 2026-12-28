// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
)

// Set by `make build` through -ldflags "-X main.version=...".
var (
	version string
	commit  string
	date    string
	source  string // where to get the exact source of a changed build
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

const repository = "https://github.com/wielandtech-labs/enrollwright"

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// sourceURL returns the link to the exact source of this build, which the AGPL
// says a network service must offer its users. A build with its own link uses
// that one.
func (b build) sourceURL(own string, info *debug.BuildInfo) (string, error) {
	if own != "" {
		return own, nil
	}
	// "git describe" does not notice new files, but Go does.
	changed := info != nil && strings.HasSuffix(embeddedCommit(info), "-dirty")
	if changed || !fullCommit.MatchString(b.commit) || strings.Contains(b.version, "dirty") {
		return "", errors.New("this program was built from changed or unknown source, and the dashboard has to link to its exact source. " +
			"Build it from a clean commit, or with 'make build SOURCE_URL=https://...' and the address of your source")
	}
	return repository + "/tree/" + b.commit, nil
}
