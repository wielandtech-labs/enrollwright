// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"encoding/binary"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// Microsoft's list of protected groups. They are recognized by their security IDs,
// because their names are translated. See Appendix C of Microsoft's "Best
// Practices for Securing Active Directory".
var (
	// Groups that every domain has under the same ID, S-1-5-32-N.
	protectedBuiltin = []uint32{
		544, // Administrators
		548, // Account Operators
		549, // Server Operators
		550, // Print Operators
		551, // Backup Operators
		552, // Replicator
	}
	// Groups whose ID is that of their domain and one of these numbers.
	protectedInDomain = []uint32{
		512, // Domain Admins
		516, // Domain Controllers
		518, // Schema Admins
		519, // Enterprise Admins
		521, // Read-only Domain Controllers
		526, // Key Admins
		527, // Enterprise Key Admins
	}
	// Accounts that come with the domain: Administrator, Guest and krbtgt.
	protectedAccounts = []uint32{500, 501, 502}
)

const builtinPrefix = "S-1-5-32"

// sidText writes a security ID in the usual way, such as S-1-5-32-544.
func sidText(raw []byte) (string, error) {
	if len(raw) < 8 || len(raw) != 8+4*int(raw[1]) {
		return "", errors.New("the server sent a security ID that can't be read")
	}
	var authority uint64
	for _, b := range raw[2:8] {
		authority = authority<<8 | uint64(b)
	}
	var s strings.Builder
	s.WriteString("S-" + strconv.Itoa(int(raw[0])) + "-" + strconv.FormatUint(authority, 10))
	for part := raw[8:]; len(part) > 0; part = part[4:] {
		s.WriteString("-" + strconv.FormatUint(uint64(binary.LittleEndian.Uint32(part)), 10))
	}
	return s.String(), nil
}

// splitSID returns the domain's part of a security ID, and the last number.
func splitSID(sid string) (string, uint32) {
	i := strings.LastIndexByte(sid, '-')
	if i < 0 {
		return sid, 0
	}
	n, err := strconv.ParseUint(sid[i+1:], 10, 32)
	if err != nil {
		return sid, 0
	}
	return sid[:i], uint32(n)
}

// protectedGroup reports whether a group is on Microsoft's list. It accepts the ID
// of any domain, because Enterprise Admins belongs to the first one of the forest.
func protectedGroup(sid string) bool {
	prefix, n := splitSID(sid)
	if prefix == builtinPrefix {
		return slices.Contains(protectedBuiltin, n)
	}
	return strings.HasPrefix(prefix, "S-1-5-21-") && slices.Contains(protectedInDomain, n)
}

func protectedAccount(sid string) bool {
	prefix, n := splitSID(sid)
	return strings.HasPrefix(prefix, "S-1-5-21-") && slices.Contains(protectedAccounts, n)
}

// group is what is known about a group in the domain.
type group struct {
	name      string // sAMAccountName
	dn        string
	sid       string
	admin     bool     // has adminCount=1
	parents   []string // folded names of the groups it is in
	protected bool     // on the list, or in such a group, however deep
}

// groupSet holds every group of the domain, by folded name.
type groupSet map[string]*group

// mark finds the groups that are protected through another one.
func (s groupSet) mark() {
	for changed := true; changed; {
		changed = false
		for _, g := range s {
			if g.protected {
				continue
			}
			if g.admin || protectedGroup(g.sid) || slices.ContainsFunc(g.parents, func(dn string) bool {
				return s[dn] != nil && s[dn].protected
			}) {
				g.protected, changed = true, true
			}
		}
	}
}
