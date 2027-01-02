// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// The events in the audit log for a person's decision about a plan.
const (
	KindApprove audit.Kind = "approve_plan"
	KindReject  audit.Kind = "reject_plan"
)

// Store saves plans and changes their state.
type Store struct {
	Reader
	db  *store.Store
	log *audit.Log
}

// Open gets the plans ready for writing. It creates the audit key if the audit
// log is still empty, and fails if that key was lost.
func Open(ctx context.Context, db *store.Store, keys *secrets.Store, settings *config.Settings, now func() time.Time) (*Store, error) {
	log, err := audit.Open(ctx, db, keys, now)
	if err != nil {
		return nil, err
	}
	reader, err := NewReader(&db.View, keys, settings, now)
	if err != nil {
		return nil, err
	}
	if reader.keyErr != nil {
		return nil, reader.keyErr
	}
	return &Store{Reader: *reader, db: db, log: log}, nil
}

// NewPlan is what Create saves.
type NewPlan struct {
	Checked  guard.Checked
	ImportID int64  // the last import, which the plan is based on
	Person   string // who made it
	// Usernames holds those of all students. Only the ones of accounts that the
	// plan creates are saved.
	Usernames   []rules.AssignedUsername
	TargetNames map[config.Target]string
	Groups      []string // see preview.Preview
	Servers     map[config.Target]string
	SchoolYear  int // the year it ends in, if the import date alone does not show it, or zero
	// RolloverYear is the year of the rollover that the plan is for, or zero. Such a
	// plan always needs approval, and is saved even if there is nothing to change,
	// because applying it ends the rollover.
	RolloverYear int
	ResetGrades  string // the grades that get new passwords in a rollover, such as "9,10"
	// Snapshots holds what each target held. It is saved only with a plan for a
	// rollover, for a rehearsal.
	Snapshots map[config.Target]plan.Snapshot
}

// Created is what Create did.
type Created struct {
	ID       int64 // zero if there was nothing to change, so nothing was saved
	State    State // of the new plan; empty if none was saved
	Kept     bool  // the plan with this ID was there already, and is the same
	Replaced []int64
	// Aged is the replaced plan that had the same changes, but too little time left
	// or none, or zero.
	Aged int64
	// Approved holds the replaced plans that a person had approved. Their approval
	// does not count for the new plan.
	Approved []int64
}

// Create saves a plan and reserves the usernames of its new accounts for good. It
// replaces every open plan, because those are based on an older look at the
// directory. A plan with the same changes that has not started is kept instead,
// with any approval it has, unless little of its time is left.
func (s *Store) Create(ctx context.Context, in NewPlan) (Created, error) {
	out, err := s.create(ctx, in)
	if err != nil {
		return Created{}, fmt.Errorf("save the plan: %w", err)
	}
	return out, nil
}

func (s *Store) create(ctx context.Context, in NewPlan) (Created, error) {
	if strings.TrimSpace(in.Person) == "" {
		return Created{}, errors.New("a person is required")
	}
	latest, err := s.latestImport(ctx)
	if err != nil {
		return Created{}, err
	}
	if in.ImportID == 0 || in.ImportID != latest {
		return Created{}, errors.New("it is not based on the last import")
	}
	if len(in.Snapshots) > 0 && in.RolloverYear == 0 {
		return Created{}, errors.New("only a plan for a rollover can have the accounts saved with it")
	}
	steps := in.Checked.Steps()
	changes, err := changeRows(steps)
	if err != nil {
		return Created{}, err
	}
	now := s.now()
	if in.RolloverYear == 0 {
		if err := CheckNoRollover(ctx, s.view, s.config, now); err != nil {
			return Created{}, err
		}
	}
	usernames, err := reservations(in, now)
	if err != nil {
		return Created{}, err
	}
	limits := []Limit{}
	state := StateReady
	if in.RolloverYear != 0 {
		state = StateNeedsApproval
	}
	for _, t := range in.Checked.Trips() {
		state = StateNeedsApproval
		limits = append(limits, Limit{t.Target, t.Kind, t.Count, t.Active, t.String()})
	}
	row := store.PlanRow{
		CreatedAt: store.FormatTime(now), CreatedBy: in.Person, State: string(state), ImportID: in.ImportID,
		SettingsHash: s.settings, TargetNames: toJSON(in.TargetNames), ChangeCount: int64(len(changes)), Limits: toJSON(limits),
		Review: toJSON(in.Checked.Review()), GroupNames: toJSON(in.Groups), KeyID: s.seal.keyID, Servers: noServers,
		SchoolYear: int64(in.SchoolYear), RolloverYear: int64(in.RolloverYear), ResetGrades: in.ResetGrades,
	}
	if len(in.Servers) > 0 {
		row.Servers = toJSON(in.Servers)
	}

	open, same, aged, err := s.openPlans(ctx, latest, row, changes)
	if err != nil {
		return Created{}, err
	}
	if same != 0 {
		return Created{ID: same, Kept: true}, nil
	}
	out := Created{Aged: aged}
	for _, p := range open {
		out.Replaced = append(out.Replaced, p.ID)
		if p.ApprovedBy != "" {
			out.Approved = append(out.Approved, p.ID)
		}
	}
	replace := func(why string) ([]store.PlanRow, error) {
		replaced := slices.Clone(open)
		for i := range replaced {
			if err := s.move(&replaced[i], StateExpired, func(p *store.PlanRow) { p.ClosedReason = why }); err != nil {
				return nil, err
			}
		}
		return replaced, nil
	}
	if len(steps) == 0 && in.RolloverYear == 0 {
		replaced, err := replace("a newer plan had nothing to change")
		if err != nil {
			return Created{}, err
		}
		// There will be no run to save the groups.
		return out, s.db.UpdatePlans(ctx, replaced, in.Groups)
	}
	snapshots, err := snapshotRows(in.Snapshots)
	if err != nil {
		return Created{}, err
	}
	err = s.db.SavePlan(ctx, usernames, changes, func(id int64) (store.NewPlanRows, error) {
		replaced, err := replace(fmt.Sprintf("plan %d replaced it", id))
		if err != nil {
			return store.NewPlanRows{}, err
		}
		out.ID, out.State, row.ID = id, state, id
		row.ChangesMAC = s.seal.changes(id, changes)
		row.MAC = s.seal.plan(row)
		for i := range snapshots {
			snapshots[i].MAC = s.seal.snapshot(id, snapshots[i])
		}
		return store.NewPlanRows{Plan: row, Replaced: replaced, Snapshots: snapshots}, nil
	})
	if err != nil {
		return Created{}, err
	}
	return out, nil
}

// openPlans returns the plans that a new one replaces, or the ID of the one that
// is the same and can be kept. Aged is one to replace that is the same, but has too
// little time left. An edited plan is none of these: it can't be used anyway.
func (s *Store) openPlans(ctx context.Context, latestImport int64, row store.PlanRow, changes []store.PlanChangeRow) (open []store.PlanRow, same, aged int64, err error) {
	rows, err := s.view.Plans(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, old := range rows {
		if !State(old.State).Open() || s.check(old) != nil {
			continue
		}
		open = append(open, old)
		p, err := s.describe(old, latestImport)
		if err != nil {
			return nil, 0, 0, err
		}
		// One that is too old is compared only to say so.
		// The review items can differ, such as after a username was saved.
		if !p.State.Open() && p.ClosedReason != tooOld || State(old.State).started() || old.Limits != row.Limits || old.TargetNames != row.TargetNames || old.Servers != row.Servers ||
			old.RolloverYear != row.RolloverYear || old.ResetGrades != row.ResetGrades ||
			// A year that someone gave for no reason makes no difference.
			old.SchoolYear != row.SchoolYear && old.SchoolYear != 0 && row.SchoolYear != 0 {
			continue
		}
		oldChanges, err := s.view.PlanChanges(ctx, old.ID)
		if err != nil {
			return nil, 0, 0, err
		}
		if slices.Equal(oldChanges, changes) && string(old.ChangesMAC) == string(s.seal.changes(old.ID, oldChanges)) {
			if p.worthKeeping(s.now()) {
				return nil, old.ID, 0, nil
			}
			aged = old.ID
		}
	}
	return open, 0, aged, nil
}

// reservations returns the username of each account that the plan creates.
func reservations(in NewPlan, now time.Time) ([]store.Reservation, error) {
	names := map[string]rules.AssignedUsername{}
	for _, u := range in.Usernames {
		names[u.StudentNumber] = u
	}
	var out []store.Reservation
	seen := map[string]bool{} // a student can get an account in several targets
	for _, step := range in.Checked.Steps() {
		c := step.Change
		if c.Kind != core.ChangeCreate {
			continue
		}
		u, ok := names[c.StudentNumber]
		if !ok || u.Username.Username != c.After[core.KeyUsername] {
			return nil, fmt.Errorf("student number %q: the new account's username is not the assigned one", c.StudentNumber)
		}
		if !seen[c.StudentNumber] && u.Unsaved {
			out = append(out, store.Reservation{
				Username: u.Username.Username, StudentNumber: u.StudentNumber, First: u.First, Last: u.Last, ReservedAt: now,
			})
		}
		seen[c.StudentNumber] = true
	}
	return out, nil
}

// Approve lets a plan that is over a limit, or for a rollover, be applied. The
// person and the reason go in the audit log too.
func (s *Store) Approve(ctx context.Context, id int64, person, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errors.New("a reason is required")
	}
	return s.decide(ctx, id, KindApprove, StateApproved, person, reason, func(p *store.PlanRow) {
		p.ApprovedBy, p.ApprovedAt, p.ApprovalReason = person, store.FormatTime(s.now()), reason
	})
}

// Reject closes a plan that has not started. The reason can be empty.
func (s *Store) Reject(ctx context.Context, id int64, person, reason string) error {
	return s.decide(ctx, id, KindReject, StateRejected, person, reason, func(p *store.PlanRow) {
		p.ClosedBy, p.ClosedReason = person, reason
	})
}

func (s *Store) decide(ctx context.Context, id int64, kind audit.Kind, to State, person, reason string, edit func(*store.PlanRow)) error {
	if strings.TrimSpace(person) == "" {
		return errors.New("a person is required")
	}
	row, _, err := s.current(ctx, id)
	if err != nil {
		return err
	}
	if err := s.move(&row, to, edit); err != nil {
		return err
	}
	event := audit.Event{Kind: kind, PlanID: id, Person: person, Reason: reason, Result: audit.ResultStarted}
	if err := s.log.Record(ctx, event); err != nil {
		return err
	}
	event.Result = audit.ResultOK
	err = s.db.UpdatePlans(ctx, []store.PlanRow{row}, nil)
	if err != nil {
		event.Result = audit.ResultFailed
	}
	// Stopping the program must not lose the result.
	if logErr := s.log.Record(context.WithoutCancel(ctx), event); logErr != nil {
		if err == nil {
			logErr = fmt.Errorf("plan %d is now %s, but the result could not be saved in the audit log: %w", id, to, logErr)
		}
		err = errors.Join(err, logErr)
	}
	return err
}

// Check returns a plan that Start would accept now, and leaves it as it is, except
// that one found to have expired is saved as such.
func (s *Store) Check(ctx context.Context, id int64) (*FullPlan, error) {
	row, full, err := s.current(ctx, id)
	if err != nil {
		return nil, err
	}
	return full, s.move(&row, StateApplying, nil) // the row is only a copy
}

// Start returns a plan that may be applied now, and marks it as being applied.
// It works for a plan that is ready or approved, and for one that stopped before
// it was done. The error matches ErrEdited, ErrOtherKey, ErrExpired,
// ErrWrongState or store.ErrNoPlan if the plan must not be applied.
//
// The plan may be applied only while the store's lock is held. Call Finish at the
// end. A run may go on after the plan's 24 hours are over.
func (s *Store) Start(ctx context.Context, id int64) (*FullPlan, error) {
	row, full, err := s.current(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.move(&row, StateApplying, func(p *store.PlanRow) {
		if p.StartedAt == "" {
			p.StartedAt = store.FormatTime(s.now())
		}
	}); err != nil {
		return nil, err
	}
	groups, err := groupNames(row)
	if err != nil {
		return nil, err
	}
	if err := s.db.UpdatePlans(ctx, []store.PlanRow{row}, groups); err != nil {
		return nil, err
	}
	full.State = StateApplying
	return full, nil
}

// Made records that a change of a started plan was made. If the change turned the
// account on or off, turned says so. If it gave the account a password, password
// says which. Otherwise they are nil.
func (s *Store) Made(ctx context.Context, id int64, changeID string, position int, result core.Result, turned *store.Switch, password *store.PasswordUse) error {
	row := store.ProgressRow{
		PlanID: id, Position: int64(position), ChangeID: changeID, TargetID: result.TargetID, Version: result.Version,
		MadeAt: store.FormatTime(s.now()),
	}
	row.MAC = s.seal.progress(row)
	return s.db.SaveProgress(ctx, row, turned, password)
}

// Finish records how a run ended. If not all of the plan is done, it can be
// started again until it expires.
func (s *Store) Finish(ctx context.Context, id int64, all bool) error {
	row, _, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	to := StatePartial
	if all {
		to = StateApplied
	}
	if err := s.move(&row, to, nil); err != nil {
		return err
	}
	return s.db.UpdatePlans(ctx, []store.PlanRow{row}, nil)
}

// current returns a plan that has not expired. If it has, that becomes final.
func (s *Store) current(ctx context.Context, id int64) (store.PlanRow, *FullPlan, error) {
	row, full, err := s.load(ctx, id)
	if err != nil {
		return store.PlanRow{}, nil, err
	}
	if full.State != StateExpired {
		return row, full, nil
	}
	err = fmt.Errorf("plan %d: %w: %s. Make a new one with \"enrollwright plan create\"", id, ErrExpired, full.ClosedReason)
	if State(row.State).Open() {
		moveErr := s.move(&row, StateExpired, func(p *store.PlanRow) { p.ClosedReason = full.ClosedReason })
		if moveErr == nil {
			moveErr = s.db.UpdatePlans(ctx, []store.PlanRow{row}, nil)
		}
		err = errors.Join(err, moveErr)
	}
	return store.PlanRow{}, nil, err
}

// move is the only way to change the state of a plan. It does not save it.
func (s *Store) move(p *store.PlanRow, to State, edit func(*store.PlanRow)) error {
	from := State(p.State)
	if !from.canBecome(to) {
		return fmt.Errorf("plan %d: %w: it is %s, so it can't become %s", p.ID, ErrWrongState, from, to)
	}
	p.State = string(to)
	if edit != nil {
		edit(p)
	}
	p.MAC = s.seal.plan(*p)
	return nil
}

func groupNames(p store.PlanRow) ([]string, error) {
	var names []string
	if err := json.Unmarshal([]byte(p.GroupNames), &names); err != nil {
		return nil, fmt.Errorf("plan %d: %w", p.ID, err)
	}
	return names, nil
}
