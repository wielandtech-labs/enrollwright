// SPDX-License-Identifier: AGPL-3.0-or-later

package ad

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/go-ldap/ldap/v3"
)

// escape escapes a value for an LDAP name, following RFC 4514. For the names that
// rules.Placement accepts, the result is the same.
func escape(value string) string {
	var b strings.Builder
	for i, r := range value {
		edge := i == 0 || i == len(value)-1
		switch {
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\%02X`, r)
			continue
		case strings.ContainsRune(`,+"\<>;=`, r), r == '#' && i == 0, r == ' ' && edge:
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// spell writes the parts of a name in the spelling of rules.Placement, whatever
// way the server escaped them.
func spell(rdns []*ldap.RelativeDN) string {
	parts := make([]string, len(rdns))
	for i, rdn := range rdns {
		values := make([]string, len(rdn.Attributes))
		for j, a := range rdn.Attributes {
			values[j] = strings.ToUpper(a.Type) + "=" + escape(a.Value)
		}
		parts[i] = strings.Join(values, "+")
	}
	return strings.Join(parts, ",")
}

// inside splits a full name into its parts below the domain. Ok is false if the
// name isn't in the domain.
func (d domain) inside(dn string) (rdns []*ldap.RelativeDN, ok bool) {
	parsed, err := ldap.ParseDN(dn)
	if err != nil {
		return nil, false
	}
	base, err := ldap.ParseDN(d.base)
	if err != nil {
		return nil, false
	}
	n := len(parsed.RDNs) - len(base.RDNs)
	if n < 0 || !(&ldap.DN{RDNs: parsed.RDNs[n:]}).EqualFold(base) {
		return nil, false
	}
	return parsed.RDNs[:n], true
}

// ouName turns a placement into the full name of an OU. It takes the placement
// apart and writes it again, so nothing in it can point somewhere else.
func (d domain) ouName(placement string) (string, error) {
	parsed, err := ldap.ParseDN(placement)
	if err != nil || len(parsed.RDNs) == 0 {
		return "", errors.New("the OU is not a valid LDAP name")
	}
	for _, rdn := range parsed.RDNs {
		if len(rdn.Attributes) != 1 || !strings.EqualFold(rdn.Attributes[0].Type, "OU") || rdn.Attributes[0].Value == "" {
			return "", errors.New("the placement has a part that is not an OU")
		}
	}
	return spell(parsed.RDNs) + "," + d.base, nil
}

// domainName returns the LDAP name of a domain, such as DC=ad,DC=example,DC=org.
func domainName(domain string) string {
	return "DC=" + strings.ReplaceAll(domain, ".", ",DC=")
}

// AD keeps the first three parts of a GUID with their bytes in reverse.
var guidOrder = [16]int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15}

// guidText writes an ID as AD's own tools show it.
func guidText(raw []byte) (string, error) {
	if len(raw) != 16 {
		return "", errors.New("the server sent an ID that is not a GUID")
	}
	var b [16]byte
	for i, from := range guidOrder {
		b[i] = raw[from]
	}
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

// guidName returns the LDAP name that finds an object by its ID, wherever it was
// moved to. Ok is false if the text is not a GUID.
func guidName(text string) (string, bool) {
	raw, err := hex.DecodeString(strings.ReplaceAll(text, "-", ""))
	if err != nil || len(raw) != 16 || len(text) != 36 {
		return "", false
	}
	var b [16]byte
	for i, to := range guidOrder {
		b[to] = raw[i]
	}
	return "<GUID=" + hex.EncodeToString(b[:]) + ">", true
}
