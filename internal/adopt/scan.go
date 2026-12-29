// SPDX-License-Identifier: AGPL-3.0-or-later

package adopt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rollover"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// The results of a row.
const (
	ResultProposed = "proposed"
	ResultConflict = "conflict"
	ResultNone     = "no match"
)

// The events in the audit log, besides the change that links an account.
const (
	KindScan   audit.Kind = "adopt_scan"
	KindReject audit.Kind = "adopt_reject"
)

// ScanInput is what a scan needs. The database's lock must be held.
type ScanInput struct {
	Settings *config.Settings
	DB       *store.Store
	Log      *audit.Log
	Readers  map[config.Target]core.Reader // every target in the settings
	Person   string
	Now      func() time.Time
	// SchoolYearEnd is as in preview.Input.
	SchoolYearEnd int
	// Write saves the file. If it fails, the scan doesn't count as finished.
	Write func([]byte) error
}

// Counts says what a scan found in one target.
type Counts struct {
	Target config.Target
	Name   string // as the connector calls it
	// Linked counts the accounts that have the number of a student. None counts those
	// in the managed OUs that fit nobody.
	Linked, Proposed, Conflicts, None int
}

// ScanReport is what a scan found.
type ScanReport struct {
	ID        int64
	Targets   []Counts
	Conflicts []rules.Match
}

// Scan reads every target, writes the file and saves the scan. It changes no
// account. From then on, new accounts can be created in these targets.
func Scan(ctx context.Context, in ScanInput) (*ScanReport, error) {
	report, err := scan(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("scan for existing accounts: %w", err)
	}
	return report, nil
}

func scan(ctx context.Context, in ScanInput) (*ScanReport, error) {
	year, err := schoolYear(ctx, &in.DB.View, in.Settings, in.Now(), in.SchoolYearEnd)
	if err != nil {
		return nil, err
	}
	existing, names := map[config.Target]plan.Existing{}, map[config.Target]string{}
	for _, target := range in.Settings.Targets {
		reader := in.Readers[target]
		if reader == nil {
			return nil, fmt.Errorf("there is no connection to %s", target)
		}
		names[target] = reader.Name()
		if existing[target], err = preview.ReadTarget(ctx, reader); err != nil {
			return nil, err
		}
	}
	matches, err := preview.FindMatches(ctx, preview.MatchInput{
		Settings: in.Settings, Students: &in.DB.View, Existing: existing, Names: names, SchoolYearEnd: year,
	})
	if err != nil {
		return nil, err
	}
	if matches.YearProblem != nil {
		return nil, matches.YearProblem
	}
	report := &ScanReport{}
	saved, rows, err := in.rows(report, existing, names, matches)
	if err != nil {
		return nil, err
	}

	event := audit.Event{Kind: KindScan, Person: in.Person, Result: audit.ResultStarted,
		Reason: "Look for accounts that exist but are not linked to a student."}
	if err := in.Log.Record(ctx, event); err != nil {
		return nil, err
	}
	err = in.DB.SaveAdoptScan(ctx, func(id int64) (store.AdoptScan, error) {
		report.ID = id
		data, err := writeFile(id, rows)
		if err == nil {
			err = in.Write(data)
		}
		targets := map[string]string{}
		for target, name := range names {
			targets[name] = string(target)
		}
		return store.AdoptScan{FinishedAt: in.Now(), Person: in.Person, SchoolYear: year, Targets: targets, Rows: saved}, err
	})
	event.Result = audit.ResultOK
	if err != nil {
		event.Result = audit.ResultFailed
	}
	return report, errors.Join(err, in.Log.Record(context.WithoutCancel(ctx), event))
}

// schoolYear returns the year that the school year of the last import ends in, or
// zero if it is not certain.
func schoolYear(ctx context.Context, view *store.View, settings *config.Settings, now time.Time, given int) (int, error) {
	latest, found, err := view.LatestImport(ctx)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, preview.ErrNoStudents
	}
	if given != 0 {
		return given, nil
	}
	status, err := rollover.Load(ctx, view, settings, now)
	if err != nil {
		return 0, err
	}
	year, _ := status.SchoolYearEnd(latest.ImportedAt)
	return year, nil
}

type listed struct {
	target config.Target
	match  rules.Match // only the account's ID if nobody fits
	result string
}

// rows returns the rows to save and their values for the file, and fills in the
// counts of the report.
func (in ScanInput) rows(report *ScanReport, existing map[config.Target]plan.Existing, names map[config.Target]string, matches *preview.Matches) ([]store.AdoptRow, [][]string, error) {
	accounts := map[config.Target]map[string]core.Account{}
	var list []listed
	for _, target := range in.Settings.Targets {
		counts := Counts{Target: target, Name: names[target]}
		matched := map[string]bool{}
		for _, m := range matches.List {
			if m.Target != target {
				continue
			}
			matched[m.TargetID] = true
			result := ResultProposed
			if m.Problem != "" {
				result = ResultConflict
				counts.Conflicts++
				report.Conflicts = append(report.Conflicts, m)
			} else {
				counts.Proposed++
			}
			list = append(list, listed{target, m, result})
		}
		managed, err := rules.NewManaged(target, in.Settings.Placement.ManagedOUs)
		if err != nil {
			return nil, nil, err
		}
		accounts[target] = map[string]core.Account{}
		for _, a := range existing[target].Accounts {
			accounts[target][a.TargetID] = a
			_, known := matches.Students[a.StudentNumber]
			switch {
			case known:
				counts.Linked++
			case a.StudentNumber == "" && !matched[a.TargetID] && managed.Contains(a.Placement):
				counts.None++
				list = append(list, listed{target, rules.Match{Pair: rules.Pair{Target: target, TargetID: a.TargetID}}, ResultNone})
			}
		}
		report.Targets = append(report.Targets, counts)
	}
	order := []string{ResultProposed, ResultConflict, ResultNone}
	slices.SortStableFunc(list, func(a, b listed) int {
		return slices.Index(order, a.result) - slices.Index(order, b.result)
	})

	var saved []store.AdoptRow
	var rows [][]string
	for i, l := range list {
		a := accounts[l.target][l.match.TargetID]
		values := make([]string, 0, len(columns)-firstValue)
		add := func(more ...string) {
			for _, value := range more {
				values = append(values, clean(value))
			}
		}
		add(l.result, string(l.target), string(l.match.Sign))
		if s, ok := matches.Students[l.match.StudentNumber]; ok {
			name := strings.Join(strings.Fields(s.First+" "+s.Middle+" "+s.Last), " ")
			if s.Preferred != "" && s.Preferred != s.First {
				name += " (" + s.Preferred + ")"
			}
			add(s.StudentNumber, name, s.Grade.String(), s.School, string(s.Status))
		} else {
			add("", "", "", "", "")
		}
		add(a.Username, a.Email, accountName(a), a.Placement, strconv.FormatBool(a.Enabled), l.match.Problem, a.TargetID)
		rows = append(rows, values)
		saved = append(saved, store.AdoptRow{
			Position: int64(i + 1), Target: string(l.target), Connector: names[l.target], TargetID: a.TargetID,
			StudentNumber: l.match.StudentNumber, Result: l.result, Cells: hash(values...), Account: accountHash(a),
		})
	}
	return saved, rows, nil
}

func accountName(a core.Account) string {
	if name := a.Fields[core.FieldDisplayName]; name != "" {
		return name
	}
	return strings.TrimSpace(a.Fields[core.FieldFirstName] + " " + a.Fields[core.FieldLastName])
}

// accountHash covers what a person could see about the account when they decided. A
// connector's own version won't do: some change when the student sets a password.
func accountHash(a core.Account) string {
	return hash(a.TargetID, a.Username, a.Email, a.Fields[core.FieldFirstName], a.Fields[core.FieldLastName],
		a.Fields[core.FieldDisplayName], a.Placement, strconv.FormatBool(a.Enabled))
}
