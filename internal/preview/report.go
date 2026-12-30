// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/lifecycle"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Status says what a run would need.
type Status string

// The known statuses.
const (
	StatusNoChanges     Status = "no_changes"
	StatusReady         Status = "changes_ready"
	StatusNeedsApproval Status = "needs_approval"
)

// Status returns what a run would need. Review items don't count, because a run
// changes nothing for them.
func (p *Preview) Status() Status {
	return status(len(p.Checked.Trips()), len(p.Checked.Steps()))
}

func status(limits, changes int) Status {
	switch {
	case limits > 0:
		return StatusNeedsApproval
	case changes > 0:
		return StatusReady
	}
	return StatusNoChanges
}

// Report is a preview for people and spreadsheets. Unless names were asked for,
// it has none in it, and no usernames or email addresses.
type Report struct {
	Status      Status         `json:"status"`
	Import      ImportReport   `json:"import"`
	Limits      []LimitReport  `json:"limits"` // those the plan is over
	Summary     []Count        `json:"summary"`
	Changes     []ChangeReport `json:"changes"` // in the order they would be made
	Review      []ReviewReport `json:"review"`
	Waiting     []WaitReport   `json:"waiting"`
	Missing     []MissReport   `json:"missing"` // active before, but not in the last import
	Rollover    RolloverReport `json:"rollover"`
	NamesHidden bool           `json:"names_hidden"`
}

// RolloverReport says what waits for the yearly rollover.
type RolloverReport struct {
	Year        int                     `json:"year"`
	State       lifecycle.RolloverState `json:"state"`
	Held        []Count                 `json:"held"`
	HeldProblem string                  `json:"held_problem,omitempty"` // why Held is empty, if it can't be worked out
}

// ImportReport describes the import that a preview is based on.
type ImportReport struct {
	Source   string    `json:"source"`
	At       time.Time `json:"imported_at"`
	Students int       `json:"students"`
	Active   int       `json:"active"`
}

// LimitReport is a limit that makes the plan wait for approval.
type LimitReport struct {
	Target         string          `json:"target"`
	Kind           core.ChangeKind `json:"change"`
	Accounts       int             `json:"accounts"`
	ActiveAccounts int             `json:"active_accounts"`
	Detail         string          `json:"detail"`
}

// Count is how many changes of one kind there are for a school in a target.
type Count struct {
	Target string `json:"target"`
	School string `json:"school"` // empty for new OUs
	// Grade is only for a rollover. It is the one that the SIS shows now.
	Grade string          `json:"grade,omitempty"`
	Kind  core.ChangeKind `json:"change"`
	Count int             `json:"count"`
}

// Student says who a line is about. All of it is empty for a line that is about
// no student.
type Student struct {
	Number string `json:"student_number"`
	Name   string `json:"student_name,omitempty"`
	School string `json:"school"`
}

// ChangeReport is one change.
type ChangeReport struct {
	Target string          `json:"target"`
	Kind   core.ChangeKind `json:"change"`
	Student
	// Fields names everything the change sets. Before and After leave out the
	// values that are hidden.
	Fields []string          `json:"fields"`
	Before map[string]string `json:"before"`
	After  map[string]string `json:"after"`
	Reason string            `json:"reason"`
}

// ReviewReport is something for a person to look at.
type ReviewReport struct {
	Kind rules.ReviewKind `json:"kind"`
	Student
	Detail string `json:"detail"`
}

// WaitReport is a student whose accounts will be disabled later.
type WaitReport struct {
	Student
	Due    string `json:"due"` // such as 2027-08-03; empty if there is no date to count from
	Reason string `json:"reason"`
}

// MissReport is an active student who is not in the last import.
type MissReport struct {
	Student
	Imports int `json:"missed_imports"` // how many count toward the setting
}

// kinds is every kind of change, in the order of a plan.
var kinds = []core.ChangeKind{
	core.ChangeCreateOU, core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup,
	core.ChangeRemoveGroup, core.ChangeSetPassword, core.ChangeEnable, core.ChangeDisable,
}

// Limits returns the limits that the plan is over, for output.
func (p *Preview) Limits() []LimitReport {
	limits := []LimitReport{}
	for _, t := range p.Checked.Trips() {
		limits = append(limits, LimitReport{p.TargetNames[t.Target], t.Kind, t.Count, t.Active, t.String()})
	}
	return limits
}

// Contents is what a report is made from.
type Contents struct {
	Settings    *config.Settings
	Import      store.Import
	TargetNames map[config.Target]string
	Students    map[string]core.Student // by student number, for names and schools
	Steps       []plan.Step
	Review      []rules.ReviewItem
	Limits      []LimitReport // not nil
	Waiting     []Waiting
	Missing     []Missing
	ByGrade     bool // count the changes for each grade too, as for a rollover
}

// Report prepares the preview for output. ShowNames puts in names, usernames and
// email addresses.
func (p *Preview) Report(showNames bool) (Report, error) {
	report, err := NewReport(Contents{
		Settings: p.settings, Import: p.Import, TargetNames: p.TargetNames, Students: p.students,
		Steps: p.Checked.Steps(), Review: p.Checked.Review(), Limits: p.Limits(),
		Waiting: p.Waiting, Missing: p.Missing,
	}, showNames)
	report.Rollover = p.RolloverReport()
	return report, err
}

// RolloverReport counts what waits for the rollover.
func (p *Preview) RolloverReport() RolloverReport {
	return RolloverReport{p.Rollover.Year, p.Rollover.State, summarize(p.Held, p.settings, p.TargetNames, p.students, false), p.HeldProblem}
}

// summarize counts changes by target, school and kind, and by grade if asked to.
func summarize(steps []plan.Step, settings *config.Settings, targetNames map[config.Target]string, students map[string]core.Student, byGrade bool) []Count {
	type group struct {
		target, school string
		grade          core.Grade
		kind           core.ChangeKind
	}
	counts := map[group]int{}
	for _, step := range steps {
		s := students[step.Change.StudentNumber]
		if !byGrade {
			s.Grade = core.Grade{}
		}
		counts[group{targetNames[step.Target], s.School, s.Grade, step.Change.Kind}]++
	}
	grades := map[string]core.Grade{}
	summary := []Count{}
	for g, n := range counts {
		grades[g.grade.String()] = g.grade
		summary = append(summary, Count{g.target, g.school, g.grade.String(), g.kind, n})
	}
	rank := map[string]int{}
	for i, target := range settings.Targets {
		rank[targetNames[target]] = i
	}
	slices.SortFunc(summary, func(x, y Count) int {
		return cmp.Or(cmp.Compare(rank[x.Target], rank[y.Target]), cmp.Compare(x.School, y.School),
			grades[x.Grade].Compare(grades[y.Grade]), cmp.Compare(slices.Index(kinds, x.Kind), slices.Index(kinds, y.Kind)))
	})
	return summary
}

// NewReport prepares a preview or a saved plan for output. ShowNames is as in
// Preview.Report.
func NewReport(in Contents, showNames bool) (Report, error) {
	shown, err := shownKeys(in.Settings, showNames)
	if err != nil {
		return Report{}, err
	}
	r := Report{
		Status: status(len(in.Limits), len(in.Steps)),
		Import: ImportReport{in.Import.Source, in.Import.ImportedAt, in.Import.StudentCount, in.Import.ActiveCount},
		Limits: in.Limits, Summary: summarize(in.Steps, in.Settings, in.TargetNames, in.Students, in.ByGrade), Changes: []ChangeReport{}, Review: []ReviewReport{}, Waiting: []WaitReport{},
		Missing: []MissReport{}, NamesHidden: !showNames,
	}
	student := func(number string) Student {
		s, known := in.Students[number]
		out := Student{Number: number, School: s.School}
		if known && showNames {
			out.Name = displayName(s)
		}
		return out
	}

	for _, step := range in.Steps {
		c := step.Change
		line := ChangeReport{
			Target: in.TargetNames[step.Target], Kind: c.Kind, Student: student(c.StudentNumber),
			Fields: []string{}, Before: map[string]string{}, After: map[string]string{}, Reason: c.Reason,
		}
		both := maps.Clone(c.After)
		if both == nil {
			both = map[string]string{}
		}
		maps.Copy(both, c.Before)
		for _, key := range slices.Sorted(maps.Keys(both)) {
			if key == core.KeyStudentNumber {
				continue // every line has it
			}
			line.Fields = append(line.Fields, key)
			if !shown(key) {
				continue
			}
			if v, ok := c.Before[key]; ok {
				line.Before[key] = v
			}
			if v, ok := c.After[key]; ok {
				line.After[key] = v
			}
		}
		r.Changes = append(r.Changes, line)
	}
	for _, item := range in.Review {
		line := ReviewReport{item.Kind, student(item.StudentNumber), item.Detail}
		// Of all review items, only these two repeat the result of a template.
		switch {
		case item.Kind == plan.ReviewMissingGroup && !shown(core.KeyGroup):
			line.Detail = "a group that students should be added to does not exist. Its name may contain a student's name, so it is hidden"
		case item.Kind == guard.ReviewOutsideManagedOUs && item.StudentNumber == "" && !shown(core.KeyPlacement):
			line.Detail = "an OU that does not exist is outside placement.managed_ous. Its name may contain a student's name, so it is hidden"
		}
		r.Review = append(r.Review, line)
	}
	for _, w := range in.Waiting {
		line := WaitReport{Student: student(w.StudentNumber), Reason: w.Reason}
		if !w.Due.IsZero() {
			line.Due = w.Due.Format(time.DateOnly)
		}
		r.Waiting = append(r.Waiting, line)
	}
	for _, m := range in.Missing {
		r.Missing = append(r.Missing, MissReport{student(m.StudentNumber), m.Imports})
	}
	return r, nil
}

// displayName is the name that the directory shows.
func displayName(s core.Student) string {
	first := s.First
	if strings.TrimSpace(s.Preferred) != "" {
		first = s.Preferred
	}
	return first + " " + s.Last
}

// shownKeys returns which values of a change may be shown. Without names, these
// are the status, and the OU and groups unless their templates could put a name
// in them. An extra column can hold anything, so it counts as a name.
func shownKeys(settings *config.Settings, showNames bool) (func(key string) bool, error) {
	if showNames {
		return func(string) bool { return true }, nil
	}
	templates, err := rules.ParseTemplates(settings)
	if err != nil {
		return nil, err
	}
	named := func(uses func(string) bool) bool {
		return slices.ContainsFunc([]string{"First", "Middle", "Last", "Preferred", "Username", "Extra"}, uses)
	}
	shown := map[string]bool{
		core.KeyEnabled:            true,
		core.KeyMustChangePassword: true,
		core.KeyPlacement:          !named(templates.OU.Uses),
		core.KeyGroup:              !slices.ContainsFunc(templates.Groups, func(t *tmpl.Template) bool { return named(t.Uses) }),
	}
	return func(key string) bool { return shown[key] }, nil
}
