// SPDX-License-Identifier: AGPL-3.0-or-later

package rollover

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// The events in the audit log about a rollover. Approving its plan has the same
// event as for any other plan.
const (
	KindMissed audit.Kind = "rollover_missed" // the window closed without approval
	KindFinish audit.Kind = "finish_rollover" // a person ended one that was not all done
)

// Status is how far the rollover is that counts now.
type Status struct {
	Year  int
	State lifecycle.RolloverState
	// Hold means that changes that depend on the grade have to wait.
	Hold bool
	// Moved means that the SIS has clearly moved to the new school year, which
	// ends in Year+1.
	Moved       bool
	GoodImports int // how many in a row show that
	// Comparable is false if there are no grades from before the summer.
	Comparable bool
	Latest     *lifecycle.GradeCheck // nil if no import was compared yet
	NoGrades   bool                  // see lifecycle.Rollover
	// Plans says how far the plans for the rollover are.
	Plans planstore.RolloverProgress

	settings *config.Settings
	reported bool // the audit log has the event for a missed window
}

// Load works out the status from what is saved.
func Load(ctx context.Context, db *store.View, settings *config.Settings, now time.Time) (Status, error) {
	matters, err := rules.RolloverMatters(settings)
	if err != nil {
		return Status{}, err
	}
	first, _, err := db.FirstImport(ctx)
	if err != nil {
		return Status{}, err
	}
	s := Status{Year: lifecycle.RolloverYear(now, settings), NoGrades: !matters, settings: settings}
	saved, _, err := db.Rollover(ctx, s.Year)
	if err != nil {
		return Status{}, err
	}
	if s.Plans, err = planstore.ReadRollover(ctx, db, settings, s.Year, now); err != nil {
		return Status{}, err
	}
	r := lifecycle.Rollover{Saved: savedState(saved.State, s.Plans), FirstImport: first.ImportedAt, NoGrades: s.NoGrades}
	for _, c := range saved.Checks {
		r.Checks = append(r.Checks, lifecycle.GradeCheck{At: c.At, Students: c.Students, MovedUp: c.MovedUp})
	}
	if n := len(r.Checks); n > 0 {
		s.Latest = &r.Checks[n-1]
	}
	s.State, s.Hold = r.State(settings, now)
	s.Moved, s.GoodImports = r.Moved(settings), r.GoodImports(settings)
	s.Comparable, s.reported = saved.StartImportID != 0, !saved.MissedAt.IsZero()
	return s, nil
}

// savedState returns how far people have taken the rollover, or an empty state. An
// approval is lost again if its plan expires before it starts. Once a plan has
// started, some students may have moved, so the rest still has to follow.
func savedState(saved string, plans planstore.RolloverProgress) lifecycle.RolloverState {
	switch {
	case saved != "":
		return lifecycle.RolloverState(saved)
	case plans.Applied:
		return lifecycle.RolloverComplete
	case plans.Started:
		return lifecycle.RolloverApplying
	case plans.Open != nil:
		return lifecycle.RolloverApproved
	}
	return ""
}

// Prepare keeps the grades from before the summer. Call it before each import,
// which replaces them.
func Prepare(ctx context.Context, db *store.Store, settings *config.Settings, now time.Time) error {
	s, err := Load(ctx, &db.View, settings, now)
	if err != nil || !s.Hold {
		return err
	}
	if _, found, err := db.Rollover(ctx, s.Year); err != nil || found {
		return err
	}
	latest, imported, err := db.LatestImport(ctx)
	if err != nil {
		return err
	}
	var start int64
	// The grades have to be from the school year that is ending.
	if year, certain := rules.SchoolYearEnd(latest.ImportedAt, settings); imported && certain && year == s.Year {
		start = latest.ID
	}
	return db.StartRollover(ctx, s.Year, start)
}

// Record compares the latest import with the grades from before the summer. Call
// it after each import, also if the export was the same as the last one: that it
// came again on another day shows that the SIS has settled.
func Record(ctx context.Context, db *store.Store, settings *config.Settings, now time.Time) error {
	s, err := Load(ctx, &db.View, settings, now)
	if err != nil || !s.Hold || !s.Comparable {
		return err
	}
	latest, found, err := db.LatestImport(ctx)
	if err != nil || !found {
		return err
	}
	before, err := db.RolloverGrades(ctx)
	if err != nil {
		return err
	}
	students, err := db.Students(ctx)
	if err != nil {
		return err
	}
	current, missing := make([]core.Student, len(students)), map[string]bool{}
	for i, student := range students {
		current[i] = student.Student
		missing[student.StudentNumber] = student.LastImportID != latest.ID
	}
	check := lifecycle.CheckGrades(before, current, missing, now)
	return db.AddRolloverCheck(ctx, store.RolloverCheck{ImportID: latest.ID, At: now, Students: check.Students, MovedUp: check.MovedUp})
}

// ReportMissed adds one event to the audit log for each missed window.
func ReportMissed(ctx context.Context, db *store.Store, log *audit.Log, settings *config.Settings, person string, now time.Time) error {
	s, err := Load(ctx, &db.View, settings, now)
	if err != nil || s.State != lifecycle.RolloverMissed || s.reported {
		return err
	}
	// The event comes first, so that it is never lost. If the program is killed
	// in between, there are two.
	if err := log.Record(ctx, audit.Event{Kind: KindMissed, Person: person, Result: audit.ResultOK, Reason: s.missed()}); err != nil {
		return err
	}
	return db.SaveRolloverMissed(ctx, s.Year, now)
}

// SchoolYearEnd is rules.SchoolYearEnd for the latest import. It also gives the
// new year in summer, once the SIS has clearly moved to it.
func (s Status) SchoolYearEnd(imported time.Time) (int, bool) {
	if year, certain := rules.SchoolYearEnd(imported, s.settings); certain {
		return year, true
	}
	if (s.Moved || s.State == lifecycle.RolloverComplete) && lifecycle.RolloverYear(imported, s.settings) == s.Year {
		return s.Year + 1, true
	}
	return 0, false
}

// NeedsPerson reports whether someone has to do something about the rollover.
func (s Status) NeedsPerson() bool {
	switch s.State {
	case lifecycle.RolloverReady, lifecycle.RolloverApproved, lifecycle.RolloverApplying, lifecycle.RolloverMissed:
		return true
	}
	return false
}

// Problem says why there can be no rollover plan now, or nothing if there can.
func (s Status) Problem() string {
	switch s.State {
	case lifecycle.RolloverClosed:
		if s.Hold {
			return fmt.Sprintf("the window for the rollover of %d opens on %s", s.Year, s.date(s.settings.Rollover.Opens))
		}
		return fmt.Sprintf("the window is closed, and nothing waits for the rollover of %d", s.Year)
	case lifecycle.RolloverComplete:
		return fmt.Sprintf("the rollover of %d is finished", s.Year)
	}
	return ""
}

// CheckSchoolYear fails if the grades may still be those of the old school year.
// Given is the year that a person said the new one ends in, or zero.
func (s Status) CheckSchoolYear(given int) error {
	switch {
	case given == s.Year+1, given == 0 && s.Moved:
		return nil
	case given != 0:
		return fmt.Errorf("--school-year is %d, but the rollover of %d leads to the school year that ends in %d", given, s.Year, s.Year+1)
	}
	why := "there are no grades from before the summer to compare with"
	if s.Latest != nil {
		why = fmt.Sprintf("in the last import, %d of %d students had moved up one grade (%.1f%%)", s.Latest.MovedUp, s.Latest.Students, s.Latest.Percent())
	}
	return &NotMovedError{Why: fmt.Sprintf("the SIS has not clearly moved to the new school year: %s. Check it in the SIS", why), SchoolYear: s.Year + 1}
}

// NotMovedError means that a person has to say that the SIS has moved to the new
// school year.
type NotMovedError struct {
	Why        string // has no student in it
	SchoolYear int    // the year in which the new one ends
}

func (e *NotMovedError) Error() string {
	return fmt.Sprintf("%s. If it has moved, add --school-year %d", e.Why, e.SchoolYear)
}

// Warning is not empty if the window was missed.
func (s Status) Warning() string {
	if s.State != lifecycle.RolloverMissed {
		return ""
	}
	return s.missed() + ` See "enrollwright rollover status".`
}

func (s Status) missed() string {
	return fmt.Sprintf("The rollover window of %d closed on %s and nobody approved a rollover. Changes that depend on the grade, school or graduation year still wait, and no student was moved.",
		s.Year, s.date(s.settings.Rollover.Closes))
}

func (s Status) date(d config.MonthDay) string { return fmt.Sprintf("%s %d", d.Month, d.Day) }

func (s Status) expires() string {
	return s.Plans.Open.Expires().In(s.settings.District.Timezone).Format("January 2 at 15:04")
}

// Text explains the status to a person who uses the command line.
func (s Status) Text() string {
	return s.Explain("run \"enrollwright rollover preview\"", func(plan int64) string {
		return fmt.Sprintf("run \"enrollwright rollover apply %d\"", plan)
	})
}

// Explain is Text with other words for what the person has to do: make a plan for the
// rollover, or apply one.
func (s Status) Explain(preview string, apply func(plan int64) string) string {
	window := s.settings.Rollover
	var b strings.Builder
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\n", args...) }
	line("Rollover of %d: %s", s.Year, s.State)
	line("The window is from %s to %s.\n", s.date(window.Opens), s.date(window.Closes))

	switch s.State {
	case lifecycle.RolloverClosed:
		switch {
		case s.Hold && s.Moved:
			line("The window is not open yet, but the SIS has already moved to the new school year.")
		case s.Hold:
			line("The window is not open yet, but the SIS could move students up any day now.")
		default:
			line("There is nothing to do.")
		}
	case lifecycle.RolloverWaiting:
		line("The window is open. The SIS does not seem to have moved to the new school year yet.")
	case lifecycle.RolloverReady:
		line("The SIS has moved to the new school year. A person can review and approve the rollover: %s.", preview)
	case lifecycle.RolloverApproved:
		line("A person approved the rollover. It has not started. To start it before %s, %s.", s.expires(), apply(s.Plans.Open.ID))
	case lifecycle.RolloverApplying:
		if s.Plans.Open != nil {
			line("The rollover has started and is not finished. To go on before %s, %s.", s.expires(), apply(s.Plans.Open.ID))
		} else {
			line("The rollover has started and is not finished, and its plan has expired. For a plan with the rest, %s.", preview)
		}
	case lifecycle.RolloverComplete:
		line("The rollover is finished.")
	case lifecycle.RolloverMissed:
		line("The window closed and nobody approved a rollover. No student was moved. A person has to run the rollover late: %s.", preview)
	}

	switch {
	case s.NoGrades:
		line("The settings use no grade, school or graduation year for OUs, groups or fields, so a rollover changes no account.")
	case s.Hold:
		line("Accounts keep their OU, groups and fields where these depend on the grade, school or graduation year. " +
			"New accounts, name changes and disables go on as usual.")
	default:
		line("Runs handle grade changes as usual.")
	}
	if !s.Hold {
		return b.String()
	}

	line("")
	if !s.Comparable {
		line("There is no import from the school year before to compare the grades with. So Enrollwright can't tell whether the SIS has moved. Check it in the SIS.")
		return b.String()
	}
	if s.Latest == nil {
		line("No import has been compared with the grades from before %s yet.", s.date(window.SISMayMove()))
		return b.String()
	}
	line("In the import checked on %s, %d of %d students moved up one grade (%.1f%%). These are the students below grade 12 who were active before %s and have not left.",
		s.Latest.At.In(s.settings.District.Timezone).Format("January 2, 2006"), s.Latest.MovedUp, s.Latest.Students, s.Latest.Percent(), s.date(window.SISMayMove()))
	line("The SIS counts as moved at %g%% or more in %d imports in a row, on different days. So far: %d.",
		window.ReadyPercent, window.ReadyImports, min(s.GoodImports, window.ReadyImports))
	return b.String()
}
