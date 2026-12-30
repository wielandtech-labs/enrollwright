// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"context"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// KeepGradYears fills in the graduation year of each student for whom the SIS
// gives none and one is saved. SchoolYear is the year that the last import's
// school year ends in, or zero if it isn't known. Settled is false while grade
// changes wait for the rollover.
//
// It returns the years to save with the next plan: those that changed, and those
// of active students who have none yet.
func KeepGradYears(ctx context.Context, view *store.View, students []store.SavedStudent, schoolYear int, settled bool) ([]store.GradYear, error) {
	saved, err := view.GradYears(ctx)
	if err != nil {
		return nil, err
	}
	latest, _, err := view.LatestImport(ctx)
	if err != nil {
		return nil, err
	}
	var changed []store.GradYear
	for i := range students {
		s := &students[i]
		if s.GradYear != 0 {
			continue // the SIS decides
		}
		current := s.Status == core.StatusActive && s.LastImportID == latest.ID
		was, found := saved[s.StudentNumber]
		if !found {
			if !current {
				continue
			}
			// The rest of the run works it out in the same way.
			if year, err := rules.GraduationYear(s.Student, schoolYear); err == nil {
				changed = append(changed, store.GradYear{StudentNumber: s.StudentNumber, Year: year, Grade: s.Grade, SchoolYear: schoolYear})
			}
			continue
		}
		kept := rules.KeptGradYear{Year: was.Year, Grade: was.Grade, SchoolYear: was.SchoolYear}
		if current {
			kept = kept.Compare(s.Grade, schoolYear, settled)
		}
		s.GradYear = kept.Year
		if now := (store.GradYear{StudentNumber: s.StudentNumber, Year: kept.Year, Grade: kept.Grade, SchoolYear: kept.SchoolYear}); now != was {
			changed = append(changed, now)
		}
	}
	return changed, nil
}
