// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Lifetime is how long after it was made a plan can be approved and started.
const Lifetime = 24 * time.Hour

// A new plan with the same changes replaces an open one that has less time left than
// this. Otherwise a daily run would keep a plan that expires seconds later. An
// approved plan stays longer, because a person would have to approve the same changes
// again. An hour would be too short for it: on the day that the clocks go forward,
// yesterday's plan has that much left at the same time of day.
const (
	keepFor         = 12 * time.Hour
	keepApprovedFor = 4 * time.Hour
)

var (
	// ErrEdited means a plan is not as Enrollwright saved it.
	ErrEdited = errors.New("the plan was changed in the database, so it can't be used")
	// ErrOtherKey means a plan can't be checked, because it was made with
	// another audit key.
	ErrOtherKey = errors.New("the plan was made with another audit key, so it can't be checked or used")
	// ErrExpired means a plan is too old, or something newer replaced it.
	ErrExpired = errors.New("the plan has expired")
	// ErrWrongState means the plan's state doesn't allow what was asked.
	ErrWrongState = errors.New("the plan's state does not allow this")
)

// Plan describes a saved plan without its changes.
type Plan struct {
	ID        int64
	State     State // StateExpired as soon as it is, even if that is not saved yet
	CreatedAt time.Time
	CreatedBy string
	ImportID  int64
	Changes   int
	// SchoolYear is the year that the school year ends in, if the date of the
	// import doesn't show it: a person said so, or the SIS had moved everyone up.
	// Otherwise it is zero.
	SchoolYear int
	// RolloverYear is the year of the rollover that the plan is for, or zero.
	RolloverYear int
	ResetGrades  string // see NewPlan

	// These three are empty unless a person approved the plan.
	ApprovedBy     string
	ApprovedAt     time.Time
	ApprovalReason string

	RejectedBy   string
	ClosedReason string // why it was rejected or expired; may be empty if rejected
}

// Expires returns when the plan gets too old.
func (p Plan) Expires() time.Time { return p.CreatedAt.Add(Lifetime) }

// tooOld is why a plan expired that nothing newer replaced.
const tooOld = "it is more than 24 hours old"

// worthKeeping reports whether an open plan has enough time left that a new one with
// the same changes isn't needed.
func (p Plan) worthKeeping(now time.Time) bool {
	least := keepFor
	if p.State == StateApproved {
		least = keepApprovedFor
	}
	return p.Expires().Sub(now) >= least
}

// Limit is a limit that a plan is over in one target. See guard.Trip.
type Limit struct {
	Target config.Target   `json:"target"`
	Kind   core.ChangeKind `json:"change"`
	Count  int             `json:"count"`
	Active int             `json:"active"`
	Detail string          `json:"detail"`
}

// FullPlan is a plan with everything in it.
type FullPlan struct {
	Plan
	Steps       []plan.Step // in the order to carry them out
	Review      []rules.ReviewItem
	Limits      []Limit
	TargetNames map[config.Target]string
	// Servers holds the server that a target was read from, if the plan can be
	// applied only there.
	Servers map[config.Target]string
}

// Listed is a plan in a list. If Problem is not nil, the plan can't be used and
// what Plan says may be wrong.
type Listed struct {
	Plan
	Problem error // ErrEdited or ErrOtherKey
}

// Reader reads saved plans. It can't change them.
type Reader struct {
	view     *store.View
	seal     *sealer
	keyErr   error  // if seal is nil
	settings string // the hash of config
	config   *config.Settings
	now      func() time.Time
}

// NewReader needs the settings because a plan expires when they change.
func NewReader(view *store.View, keys *secrets.Store, settings *config.Settings, now func() time.Time) (*Reader, error) {
	hash, err := settings.Hash()
	if err != nil {
		return nil, err
	}
	r := &Reader{view: view, settings: hash, config: settings, now: now}
	key, err := keys.AuditKey()
	if err != nil {
		// Not a problem yet: before the first plan there is no key.
		r.keyErr = fmt.Errorf("can't check the saved plans: %w. Check --secrets", err)
		return r, nil
	}
	r.seal, err = newSealer(key)
	return r, err
}

// List returns every plan, newest first.
func (r *Reader) List(ctx context.Context) ([]Listed, error) {
	rows, err := r.view.Plans(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 && r.keyErr != nil {
		return nil, r.keyErr
	}
	latest, err := r.latestImport(ctx)
	if err != nil {
		return nil, err
	}
	plans := make([]Listed, len(rows))
	for i, row := range rows {
		problem := r.check(row)
		p, err := r.describe(row, latest)
		if problem == nil {
			problem = err
		}
		plans[i] = Listed{p, problem}
	}
	return plans, nil
}

// LastServers returns the server that each target was last read from for a plan.
// Names holds the targets as their connectors name them now: a server of another
// domain is of no use. Plans that can't be checked are passed over.
func (r *Reader) LastServers(ctx context.Context, names map[config.Target]string) (map[config.Target]string, error) {
	last := map[config.Target]string{}
	if r.keyErr != nil {
		return last, nil // there is no plan that can be trusted
	}
	rows, err := r.view.Plans(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows { // newest first
		if row.Servers == noServers || r.check(row) != nil {
			continue
		}
		var servers, then map[config.Target]string
		if err := errors.Join(json.Unmarshal([]byte(row.Servers), &servers), json.Unmarshal([]byte(row.TargetNames), &then)); err != nil {
			return nil, fmt.Errorf("plan %d: %w", row.ID, err)
		}
		for target, server := range servers {
			if last[target] == "" && then[target] == names[target] {
				last[target] = server
			}
		}
	}
	return last, nil
}

// Get returns one plan. The error matches store.ErrNoPlan if there is none, and
// ErrEdited or ErrOtherKey if it can't be trusted.
func (r *Reader) Get(ctx context.Context, id int64) (*FullPlan, error) {
	_, full, err := r.load(ctx, id)
	return full, err
}

// load returns a plan that is exactly as it was saved.
func (r *Reader) load(ctx context.Context, id int64) (store.PlanRow, *FullPlan, error) {
	fail := func(err error) (store.PlanRow, *FullPlan, error) {
		return store.PlanRow{}, nil, fmt.Errorf("plan %d: %w", id, err)
	}
	row, err := r.view.Plan(ctx, id)
	if errors.Is(err, store.ErrNoPlan) {
		return fail(store.ErrNoPlan)
	}
	if err != nil {
		return fail(err)
	}
	if r.keyErr != nil {
		return fail(r.keyErr)
	}
	if err := r.check(row); err != nil {
		return fail(err)
	}
	changes, err := r.view.PlanChanges(ctx, id)
	if err != nil {
		return fail(err)
	}
	if int64(len(changes)) != row.ChangeCount || !hmac.Equal(row.ChangesMAC, r.seal.changes(id, changes)) {
		return fail(ErrEdited)
	}
	latest, err := r.latestImport(ctx)
	if err != nil {
		return fail(err)
	}
	full := &FullPlan{}
	if full.Plan, err = r.describe(row, latest); err != nil {
		return fail(err)
	}
	if err := errors.Join(
		json.Unmarshal([]byte(row.Review), &full.Review),
		json.Unmarshal([]byte(row.Limits), &full.Limits),
		json.Unmarshal([]byte(row.TargetNames), &full.TargetNames),
		json.Unmarshal([]byte(row.Servers), &full.Servers),
	); err != nil {
		return fail(err)
	}
	for _, c := range changes {
		step, err := parseChange(c)
		if err != nil {
			return fail(err)
		}
		full.Steps = append(full.Steps, step)
	}
	return row, full, nil
}

// Progress returns the result of each change of the plan that was made, by change
// ID. The error matches ErrEdited if it is not as it was saved.
func (r *Reader) Progress(ctx context.Context, p *FullPlan) (map[string]core.Result, error) {
	rows, err := r.view.PlanProgress(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 && r.keyErr != nil {
		return nil, r.keyErr
	}
	made := make(map[string]core.Result, len(rows))
	for _, row := range rows {
		if row.Position < 1 || row.Position > int64(len(p.Steps)) || p.Steps[row.Position-1].Change.ID != row.ChangeID ||
			!hmac.Equal(row.MAC, r.seal.progress(row)) {
			return nil, fmt.Errorf("plan %d: %w", p.ID, ErrEdited)
		}
		made[row.ChangeID] = core.Result{TargetID: row.TargetID, Version: row.Version}
	}
	return made, nil
}

// check reports whether the plan's own columns are as they were saved. Its
// changes are checked only when they are read.
func (r *Reader) check(row store.PlanRow) error {
	switch {
	case row.KeyID != r.seal.keyID:
		return ErrOtherKey
	case !hmac.Equal(row.MAC, r.seal.plan(row)):
		return ErrEdited
	}
	return nil
}

func (r *Reader) latestImport(ctx context.Context) (int64, error) {
	latest, _, err := r.view.LatestImport(ctx)
	return latest.ID, err
}

func (r *Reader) describe(row store.PlanRow, latestImport int64) (Plan, error) {
	p := Plan{
		ID: row.ID, State: State(row.State), CreatedBy: row.CreatedBy, ImportID: row.ImportID, Changes: int(row.ChangeCount),
		ApprovedBy: row.ApprovedBy, ApprovalReason: row.ApprovalReason, RejectedBy: row.ClosedBy, ClosedReason: row.ClosedReason,
		SchoolYear: int(row.SchoolYear), RolloverYear: int(row.RolloverYear), ResetGrades: row.ResetGrades,
	}
	var err error
	if p.CreatedAt, err = store.ParseTime(row.CreatedAt); err != nil {
		return p, err
	}
	if row.ApprovedAt != "" {
		if p.ApprovedAt, err = store.ParseTime(row.ApprovedAt); err != nil {
			return p, err
		}
	}
	if why := r.outOfDate(p, row, latestImport); p.State.Open() && why != "" {
		p.State, p.ClosedReason = StateExpired, why
	}
	return p, nil
}

// outOfDate says why an open plan has expired, or nothing if it hasn't.
func (r *Reader) outOfDate(p Plan, row store.PlanRow, latestImport int64) string {
	now := r.now()
	switch {
	case row.ImportID != latestImport:
		return "a newer import replaced it"
	case row.SettingsHash != r.settings:
		return "the settings changed"
	case !now.Before(p.Expires()):
		return tooOld
	case now.Add(time.Millisecond).Before(p.CreatedAt):
		return "the clock was turned back since it was made"
	}
	return ""
}

func parseChange(c store.PlanChangeRow) (plan.Step, error) {
	step := plan.Step{Target: config.Target(c.Target), Change: core.Change{
		ID: c.ChangeID, Kind: core.ChangeKind(c.Kind), StudentNumber: c.StudentNumber, TargetID: c.TargetID,
		BaseVersion: c.BaseVersion, Reason: c.Reason,
	}}
	err := errors.Join(json.Unmarshal([]byte(c.Before), &step.Change.Before), json.Unmarshal([]byte(c.After), &step.Change.After))
	return step, err
}

func changeRows(steps []plan.Step) ([]store.PlanChangeRow, error) {
	rows := make([]store.PlanChangeRow, len(steps))
	for i, step := range steps {
		c := step.Change
		if !c.Password.IsZero() {
			return nil, errors.New("refused to save a password in a plan")
		}
		rows[i] = store.PlanChangeRow{
			Position: int64(i + 1), ChangeID: c.ID, Target: string(step.Target), Kind: string(c.Kind),
			StudentNumber: c.StudentNumber, TargetID: c.TargetID, Before: toJSON(c.Before), After: toJSON(c.After),
			BaseVersion: c.BaseVersion, Reason: c.Reason,
		}
	}
	return rows, nil
}

func toJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // text and numbers can always be written as JSON
	}
	return string(data)
}
