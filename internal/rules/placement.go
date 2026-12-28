// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// maxADOU is the most characters an OU name can have in AD.
const maxADOU = 64

// Placement writes OU names, from the top down, the way a target spells them.
// Connectors must report placements in the same spelling.
//
// AD gets an LDAP name without the domain, such as OU=Grade 9,OU=Students.
// Google gets a path, such as /Students/Grade 9. So does Entra, which has no
// OUs; its connector decides what the path stands for.
//
// Errors don't repeat the names.
func Placement(target config.Target, names []string) (string, error) {
	if len(names) == 0 {
		return "", errors.New("there is no OU")
	}
	for _, name := range names {
		if name == "" || strings.TrimSpace(name) != name {
			return "", errors.New("an OU name is empty, or starts or ends with a space")
		}
	}
	switch target {
	case config.TargetAD:
		parts := make([]string, len(names))
		for i, name := range names {
			if utf8.RuneCountInString(name) > maxADOU {
				return "", fmt.Errorf("an OU name is longer than %d characters, the limit in AD", maxADOU)
			}
			parts[i] = "OU=" + escapeRDN(name)
		}
		slices.Reverse(parts)
		return strings.Join(parts, ","), nil
	case config.TargetGoogle, config.TargetEntra:
		// Google doesn't allow a slash in an OU name, and there is no way to
		// escape one.
		if slices.ContainsFunc(names, func(name string) bool { return strings.Contains(name, "/") }) {
			return "", errors.New(`an OU name has a slash in it: use replace "/" "-" in placement.ou, or translate the school code`)
		}
		return "/" + strings.Join(names, "/"), nil
	}
	return "", fmt.Errorf("unknown target %q", target)
}

// escapeRDN escapes a value for an LDAP name, following RFC 4514. Placement has
// already refused spaces at either end, and templates refuse control characters.
func escapeRDN(value string) string {
	var b strings.Builder
	for i, r := range value {
		if strings.ContainsRune(`,+"\<>;=`, r) || i == 0 && r == '#' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
