// SPDX-License-Identifier: AGPL-3.0-or-later

package contracttest

import (
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/memory"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

func openMemory(t *testing.T) Target {
	t.Helper()
	return memoryTarget(config.TargetGoogle, func(path string) string { return path })
}

// memoryTarget spells the paths as the target does.
func memoryTarget(target config.Target, spell func(string) string) Target {
	groups := []string{"group-a", "group-b", "group-c", "group-d"}
	d := memory.New(target, []string{spell("/Staff"), spell("/Students"), spell("/Students/A"), spell("/Students/B")}, groups)
	d.Add(core.Account{TargetID: "admin", Username: "itadmin", Placement: spell("/Staff"), Privileged: true, Version: "0"})
	d.Add(core.Account{TargetID: "synced", Username: "synced", Placement: spell("/Students/A"), ReadOnly: true, Version: "0"})
	return Target{
		Connector:       d,
		Prefix:          "ct",
		EmailDomain:     "students.example.org",
		Placements:      [2]string{spell("/Students/A"), spell("/Students/B")},
		Groups:          [2]string{groups[0], groups[1]},
		MoreGroups:      groups[2:],
		Field:           "first_name",
		NewOUs:          [2]string{spell("/Students/New"), spell("/Students/New/Grade 9")},
		ManyAccounts:    5,
		CheckPassword:   d.CheckPassword,
		CheckMustChange: d.CheckMustChange,
		Protected:       []string{"admin", "synced"},
	}
}

func TestMemoryPassesTheSuite(t *testing.T) { Run(t, openMemory) }

// AD writes its OUs the other way round.
func TestMemoryPassesTheSuiteAsAD(t *testing.T) {
	paths := map[string]string{
		"/Staff": "OU=Staff", "/Students": "OU=Students", "/Students/A": "OU=A,OU=Students", "/Students/B": "OU=B,OU=Students",
		"/Students/New": "OU=New,OU=Students", "/Students/New/Grade 9": "OU=Grade 9,OU=New,OU=Students",
	}
	Run(t, func(*testing.T) Target {
		return memoryTarget(config.TargetAD, func(path string) string { return paths[path] })
	})
}
