// SPDX-License-Identifier: AGPL-3.0-or-later

package preview

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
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
	switch {
	case p.Checked.NeedsApproval():
		return StatusNeedsApproval
	case len(p.Checked.Steps()) > 0:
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
	Missing     []Student      `json:"missing"` // active before, but not in the last import
	NamesHidden bool           `json:"names_hidden"`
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
	Target string          `json:"target"`
	School string          `json:"school"` // empty for new OUs
	Kind   core.ChangeKind `json:"change"`
	Count  int             `json:"count"`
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
	Due    string `json:"due"` // such as 2027-08-03; empty if there is no exit date
	Reason string `json:"reason"`
}

// kinds is every kind of change, in the order of a plan.
var kinds = []core.ChangeKind{
	core.ChangeCreateOU, core.ChangeCreate, core.ChangeUpdate, core.ChangeMove, core.ChangeAddGroup,
	core.ChangeRemoveGroup, core.ChangeSetPassword, core.ChangeEnable, core.ChangeDisable,
}

// Report prepares the preview for output. ShowNames puts in names, usernames and
// email addresses.
func (p *Preview) Report(showNames bool) (Report, error) {
	shown, err := p.shownKeys(showNames)
	if err != nil {
		return Report{}, err
	}
	r := Report{
		Status: p.Status(),
		Import: ImportReport{p.Import.Source, p.Import.ImportedAt, p.Import.StudentCount, p.Import.ActiveCount},
		Limits: []LimitReport{}, Summary: []Count{}, Changes: []ChangeReport{}, Review: []ReviewReport{}, Waiting: []WaitReport{},
		Missing: []Student{}, NamesHidden: !showNames,
	}
	student := func(number string) Student {
		s, known := p.students[number]
		out := Student{Number: number, School: s.School}
		if known && showNames {
			out.Name = displayName(s)
		}
		return out
	}
	for _, t := range p.Checked.Trips() {
		r.Limits = append(r.Limits, LimitReport{p.names[t.Target], t.Kind, t.Count, t.Active, t.String()})
	}

	type group struct {
		target, school string
		kind           core.ChangeKind
	}
	counts := map[group]int{}
	for _, step := range p.Checked.Steps() {
		c := step.Change
		line := ChangeReport{
			Target: p.names[step.Target], Kind: c.Kind, Student: student(c.StudentNumber),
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
		counts[group{line.Target, line.School, c.Kind}]++
	}
	for g, n := range counts {
		r.Summary = append(r.Summary, Count{g.target, g.school, g.kind, n})
	}
	rank := map[string]int{}
	for i, target := range p.settings.Targets {
		rank[p.names[target]] = i
	}
	slices.SortFunc(r.Summary, func(x, y Count) int {
		return cmp.Or(cmp.Compare(rank[x.Target], rank[y.Target]), cmp.Compare(x.School, y.School),
			cmp.Compare(slices.Index(kinds, x.Kind), slices.Index(kinds, y.Kind)))
	})

	for _, item := range p.Checked.Review() {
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
	for _, w := range p.Waiting {
		line := WaitReport{Student: student(w.StudentNumber), Reason: w.Reason}
		if !w.Due.IsZero() {
			line.Due = w.Due.Format(time.DateOnly)
		}
		r.Waiting = append(r.Waiting, line)
	}
	for _, number := range p.Missing {
		r.Missing = append(r.Missing, student(number))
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
func (p *Preview) shownKeys(showNames bool) (func(key string) bool, error) {
	if showNames {
		return func(string) bool { return true }, nil
	}
	templates, err := rules.ParseTemplates(p.settings)
	if err != nil {
		return nil, err
	}
	named := func(uses func(string) bool) bool {
		return slices.ContainsFunc([]string{"First", "Middle", "Last", "Preferred", "Username", "Extra"}, uses)
	}
	shown := map[string]bool{
		core.KeyEnabled:   true,
		core.KeyPlacement: !named(templates.OU.Uses),
		core.KeyGroup:     !slices.ContainsFunc(templates.Groups, func(t *tmpl.Template) bool { return named(t.Uses) }),
	}
	return func(key string) bool { return shown[key] }, nil
}
