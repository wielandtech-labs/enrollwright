// SPDX-License-Identifier: AGPL-3.0-or-later

package plan

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

// Snapshot is what a target held when a plan was made. It shows later what somebody
// else changed.
type Snapshot struct {
	// Accounts holds those that Watched picks, sorted by ID.
	Accounts []SnapshotAccount `json:"accounts"`
	// Others holds only the IDs of the rest, such as those of staff, sorted.
	Others []string `json:"others"`
}

// SnapshotAccount is the part of an account that a plan could change. Fields holds
// only those that Enrollwright writes.
type SnapshotAccount struct {
	TargetID      string            `json:"id"`
	StudentNumber string            `json:"student_number,omitempty"`
	Username      string            `json:"username"`
	Email         string            `json:"email,omitempty"`
	Enabled       bool              `json:"enabled"`
	Placement     string            `json:"placement,omitempty"`
	Groups        []string          `json:"groups,omitempty"`
	Fields        map[string]string `json:"fields,omitempty"`
}

// Watched returns a function that says whether a change to an account by somebody
// else matters: it is linked to one of these students, or in a managed OU. An Entra
// account that AD syncs doesn't count if AD is a target too, because the change was
// made there.
func Watched(settings *config.Settings, target config.Target, students []string) (func(core.Account) bool, error) {
	managed, err := rules.NewManaged(target, settings.Placement.ManagedOUs)
	if err != nil {
		return nil, fmt.Errorf("find the student accounts: %w", err)
	}
	known := set(students)
	skipSynced := target == config.TargetEntra && slices.Contains(settings.Targets, config.TargetAD)
	return func(a core.Account) bool {
		if a.ReadOnly && skipSynced {
			return false
		}
		return known[a.StudentNumber] || managed.Contains(a.Placement)
	}, nil
}

// WrittenFields returns the names of the fields that Enrollwright writes, sorted.
func WrittenFields(settings *config.Settings) []string {
	names := append(slices.Collect(maps.Keys(settings.Fields)), core.FieldFirstName, core.FieldLastName, core.FieldDisplayName)
	slices.Sort(names)
	return slices.Compact(names)
}

// TakeSnapshot returns what a target holds now. Students are as in Input.
func TakeSnapshot(settings *config.Settings, target config.Target, accounts []core.Account, students []string) (Snapshot, error) {
	watched, err := Watched(settings, target, students)
	if err != nil {
		return Snapshot{}, err
	}
	names := WrittenFields(settings)
	s := Snapshot{Accounts: []SnapshotAccount{}, Others: []string{}}
	for _, a := range accounts {
		if !watched(a) {
			s.Others = append(s.Others, a.TargetID)
			continue
		}
		fields := map[string]string{}
		for _, name := range names {
			if value := a.Fields[name]; value != "" {
				fields[name] = value
			}
		}
		s.Accounts = append(s.Accounts, SnapshotAccount{
			TargetID: a.TargetID, StudentNumber: a.StudentNumber, Username: a.Username, Email: a.Email, Enabled: a.Enabled,
			Placement: a.Placement, Groups: slices.Sorted(slices.Values(a.Groups)), Fields: fields,
		})
	}
	slices.Sort(s.Others)
	slices.SortFunc(s.Accounts, func(x, y SnapshotAccount) int {
		return cmp.Compare(x.TargetID, y.TargetID)
	})
	return s, nil
}
