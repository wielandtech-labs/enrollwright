// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Entra says how to reach the district's Entra tenant, and which part of it
// Enrollwright manages.
type Entra struct {
	Tenant   string // these three are IDs in lowercase
	ClientID string
	// AdministrativeUnit holds the student accounts and their groups. Nothing
	// outside it is ever changed.
	AdministrativeUnit string
	PlacementGroups    []PlacementGroup // no OU and no group appears twice
}

// PlacementGroup is a group that stands for an OU, because Entra has none.
type PlacementGroup struct {
	OU    []string // from the top down, inside a managed OU
	Group string
}

// EntraPlacement returns the OU that stands for a placement in Entra: the
// nearest one with a group, or else the first managed OU, which stands for the
// whole administrative unit. A placement outside the managed OUs stays as it is,
// so that the guard refuses it.
func (s *Settings) EntraPlacement(names []string) []string {
	isInside := func(ou []string) bool { return within(names, ou) }
	if s.Entra == nil || !slices.ContainsFunc(s.Placement.ManagedOUs, isInside) {
		return names
	}
	nearest := s.Placement.ManagedOUs[0]
	depth := 0
	for _, p := range s.Entra.PlacementGroups {
		if isInside(p.OU) && len(p.OU) > depth {
			nearest, depth = p.OU, len(p.OU)
		}
	}
	return nearest
}

// within reports whether an OU is another one or below it.
func within(names, ou []string) bool {
	return len(names) >= len(ou) && slices.EqualFunc(names[:len(ou)], ou, sameName)
}

func sameName(a, b string) bool { return core.FoldCase(a) == core.FoldCase(b) }

func (c *checker) entra(root *section, out *Settings) {
	node := root.fields["entra"]
	_, isFile := out.FileTargets[TargetEntra]
	isTarget := slices.Contains(out.Targets, TargetEntra)
	const ids = ", such as 11111111-2222-3333-4444-555555555555"
	if node == nil {
		// Without allow_ad_and_entra, listing both is a mistake that is already
		// reported, and the way out may be to remove entra.
		refused := slices.Contains(out.Targets, TargetAD) && !out.AllowADAndEntra
		if isTarget && !isFile && !refused {
			root.missing("entra", "a section with tenant, client_id and administrative_unit, because entra is listed under targets")
		}
		return
	}
	if !isTarget && len(out.Targets) > 0 {
		c.add(node.Line, "entra", "entra is not listed under targets; add it there or remove this section")
	}
	var e Entra
	s := root.section("entra", "tenant", "client_id", "administrative_unit", "placement_groups")
	required(s, "tenant", "the district's tenant ID"+ids, &e.Tenant, func(s string) (string, bool) {
		id, ok := parseGUID(s)
		return id, ok && id != personalTenant
	})
	required(s, "client_id", "the application (client) ID of the app"+ids, &e.ClientID, parseGUID)
	required(s, "administrative_unit", "the object ID of the administrative unit that holds the students"+ids, &e.AdministrativeUnit, parseGUID)

	const paths = "a path such as '/Students/High'. It can't be a template"
	plain := func(s string) (string, bool) {
		_, ok := parseOU(s)
		return s, ok
	}
	for _, entry := range s.entries("placement_groups", "a map from OU paths to groups, such as '/Students/High': students-high", paths, plain) {
		ou, _ := parseOU(entry.key)
		group, ok := value(c, entry.node, entry.path, "the name of a group. It can't be a template", func(s string) (string, bool) {
			_, ok := parseText(s)
			return s, ok && !strings.Contains(s, "{{") && strings.TrimSpace(s) == s
		})
		if !ok {
			continue
		}
		line := entry.node.Line
		isInside := func(managed []string) bool { return within(ou, managed) }
		if len(out.Placement.ManagedOUs) > 0 && !slices.ContainsFunc(out.Placement.ManagedOUs, isInside) {
			c.add(line, entry.path, "this OU is not inside any of placement.managed_ous")
		}
		for _, other := range e.PlacementGroups {
			if slices.EqualFunc(other.OU, ou, sameName) {
				c.add(line, entry.path, "this OU is listed twice; letter case makes no difference")
			}
			if sameName(other.Group, group) {
				c.add(line, entry.path, "another OU has the same group; each OU needs its own")
			}
		}
		for i, other := range out.Groups {
			if sameName(other.Name, group) {
				c.add(line, entry.path, fmt.Sprintf("groups[%d] has the same group; use it in only one of the two places", i))
			}
		}
		e.PlacementGroups = append(e.PlacementGroups, PlacementGroup{OU: ou, Group: group})
	}
	out.Entra = &e
}
