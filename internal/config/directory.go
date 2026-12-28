// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"slices"
	"strings"
)

// ActiveDirectory says how to reach the domain. The password is not here: it is
// stored with "enrollwright secrets set".
type ActiveDirectory struct {
	Domain     string // in lowercase
	User       string
	Controller string // in lowercase; empty to ask DNS
	CAFile     string // empty to trust what the operating system does; not checked to exist
}

func (c *checker) activeDirectory(root *section, out *Settings) {
	const key = "active_directory"
	if root.fields[key] == nil {
		return // refused later, when something has to connect
	}
	if len(out.Targets) > 0 && !slices.Contains(out.Targets, TargetAD) {
		c.add(root.fields[key].Line, key, "active_directory is not listed under targets; add it there or remove this section")
	}
	var d ActiveDirectory
	name := func(s string) (string, bool) {
		s = strings.ToLower(s)
		return s, domainPattern.MatchString(s)
	}
	s := root.section(key, "domain", "user", "controller", "ca_file")
	required(s, "domain", "the domain's DNS name, such as ad.example.org", &d.Domain, name)
	required(s, "user", "the service account as name@domain, such as enrollwright@ad.example.org", &d.User, func(s string) (string, bool) {
		return s, emailPattern.MatchString(s)
	})
	optional(s, "controller", "a domain controller's full name, such as dc1.ad.example.org, without a port or ldaps://. "+
		"The connection is always LDAPS", &d.Controller, name)
	optional(s, "ca_file", "the path of a PEM file, in 'single quotes'", &d.CAFile, parseText)
	out.ActiveDirectory = &d
}
