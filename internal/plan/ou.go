// SPDX-License-Identifier: AGPL-3.0-or-later

package plan

import (
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// ouTree knows which OUs a target has, or will have by the time an account is
// put in one. Directories ignore letter case in OU names.
type ouTree struct {
	target config.Target
	paths  map[string]string // from the folded path to its spelling
}

func newOUTree(target config.Target, existing []string) *ouTree {
	t := &ouTree{target: target, paths: map[string]string{}}
	for _, path := range slices.Sorted(slices.Values(existing)) {
		t.paths[core.FoldCase(path)] = path
	}
	return t
}

// need returns the placement in the spelling of the OUs that exist, and the
// OUs that are missing for it, parents first. From then on they count as
// existing.
func (t *ouTree) need(placement string) (string, []string) {
	path := ""
	var missing []string
	for _, name := range rules.SplitPlacement(t.target, placement) {
		path = rules.JoinPlacement(t.target, path, name)
		key := core.FoldCase(path)
		if spelling, ok := t.paths[key]; ok {
			path = spelling
			continue
		}
		t.paths[key] = path
		missing = append(missing, path)
	}
	return path, missing
}
