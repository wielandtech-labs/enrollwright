// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Kind says what happened. Changes to accounts use the core.ChangeKind.
type Kind string

// KindNewKey means the audit key was replaced. Older events can't be checked.
const KindNewKey Kind = "new_key"

var kindPattern = regexp.MustCompile(`^[a-z][a-z_]*$`)

// Result says how something ended. It is one of these fixed words, because a
// directory's own message can contain a student's name.
type Result string

// After ResultTemporaryFailure and ResultFailed, the directory may still have
// made the change.
const (
	ResultStarted          Result = "started" // the result follows in another event
	ResultOK               Result = "ok"
	ResultRefused          Result = "refused"
	ResultAccountChanged   Result = "account_changed"
	ResultNotFound         Result = "not_found"
	ResultTemporaryFailure Result = "temporary_failure"
	ResultFailed           Result = "failed"
)

func (r Result) valid() bool {
	switch r {
	case ResultStarted, ResultOK, ResultRefused, ResultAccountChanged,
		ResultNotFound, ResultTemporaryFailure, ResultFailed:
		return true
	}
	return false
}

func resultOf(err error) Result {
	var retry *core.RetryableError
	switch {
	case err == nil:
		return ResultOK
	case errors.Is(err, core.ErrRefused):
		return ResultRefused
	case errors.Is(err, core.ErrStaleVersion):
		return ResultAccountChanged
	case errors.Is(err, core.ErrNotFound):
		return ResultNotFound
	case errors.As(err, &retry):
		return ResultTemporaryFailure
	default:
		return ResultFailed
	}
}

var (
	// ErrNotSent means a change was not made, because its first event could not be
	// saved.
	ErrNotSent = errors.New("the change was not made, because it could not be saved in the audit log")
	// ErrResultNotSaved means a change was sent to the directory but its result
	// is not in the log. Stop the run: the log only shows that it started.
	ErrResultNotSaved = errors.New("the change was sent, but its result could not be saved in the audit log")
	// ErrKeyInUse means the current audit key works, so there is no reason to
	// start a new one.
	ErrKeyInUse = errors.New("the audit key works, so it was not replaced")

	errPassword = errors.New("refused to write a password to the audit log")
)

// book is the part of a database that holds the log.
type book interface {
	LastAuditEvent(context.Context) (*store.AuditEvent, error)
	AppendAuditEvent(context.Context, func(last *store.AuditEvent) (store.AuditEvent, error)) error
}

// Log adds events to the audit log.
type Log struct {
	store book
	key   []byte
	now   func() time.Time
}

// Open gets the log ready for writing. It creates the audit key for an empty
// log. If the log's key is lost, it fails, and nothing can be changed until
// someone runs NewKey.
func Open(ctx context.Context, db *store.Store, keys *secrets.Store, now func() time.Time) (*Log, error) {
	return open(ctx, db, keys, now)
}

// SignInLog adds events about signing in to the dashboard. It can't make changes
// to accounts, which need the store's lock.
type SignInLog struct{ log *Log }

// OpenSignIns is like Open, but works while a run holds the store's lock.
func OpenSignIns(ctx context.Context, db *store.SignIns, keys *secrets.Store, now func() time.Time) (*SignInLog, error) {
	l, err := open(ctx, db, keys, now)
	if err != nil {
		return nil, err
	}
	return &SignInLog{l}, nil
}

// Record is like Log.Record.
func (l *SignInLog) Record(ctx context.Context, e Event) error { return l.log.Record(ctx, e) }

func open(ctx context.Context, db book, keys *secrets.Store, now func() time.Time) (*Log, error) {
	last, err := db.LastAuditEvent(ctx)
	if err != nil {
		return nil, err
	}
	find := keys.AuditKey
	if last == nil {
		find = keys.EnsureAuditKey
	}
	key, err := find()
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrUnusable) {
		return nil, fmt.Errorf("can't add to the audit log: %w. Check --secrets first. "+
			`If the key is lost, "enrollwright audit new-key" starts a new one`, err)
	}
	if err != nil {
		return nil, fmt.Errorf("can't add to the audit log: %w", err)
	}
	if last != nil && last.KeyID != keyID(key) {
		return nil, fmt.Errorf("can't add to the audit log: %w", errOtherKey)
	}
	return &Log{db, key, now}, nil
}

// NewKey starts a new audit key after the old one was lost, and records who did
// it and why. Older events stay, but can no longer be checked. If the current
// key works, it returns ErrKeyInUse.
func NewKey(ctx context.Context, db *store.Store, keys *secrets.Store, now func() time.Time, person, reason string) error {
	if strings.TrimSpace(person) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("a person and a reason are required")
	}
	last, err := db.LastAuditEvent(ctx)
	if err != nil {
		return err
	}
	key, err := keys.AuditKey()
	switch {
	case errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrUnusable):
		if key, err = keys.ReplaceAuditKey(); err != nil {
			return err
		}
	case err != nil:
		return err
	case last == nil || last.KeyID == keyID(key):
		return ErrKeyInUse
	default:
		// The key is new to this log if an earlier try stopped halfway, or if
		// "secrets set --service-account" created it. Otherwise someone may have
		// edited the newest event, and a new key would hide that.
		used, err := db.AuditKeyUsed(ctx, keyID(key))
		if err != nil {
			return err
		}
		if used {
			return errors.New(`the audit key matches older events but not the newest one. Run "enrollwright audit verify" ` +
				"to see if the log was edited. If a newer key really is lost, move the file audit-key out of the secrets folder and try again")
		}
	}
	l := &Log{db, key, now}
	return l.add(ctx, store.AuditEvent{
		Kind: string(KindNewKey), Person: person, Reason: reason, Result: string(ResultOK),
	})
}

// NewRunID returns a new ID for one start of "apply". A plan that is resumed
// has several runs. IDs sort by time.
func NewRunID(start time.Time) string {
	return start.UTC().Format("20060102T150405Z") + "-" + rand.Text()[:8]
}

// By says which run makes a change and on whose behalf.
type By struct {
	Run    string
	PlanID int64
	Person string // who, or which service, started the run
	// Approver approved the plan. It is empty if the plan needed no approval.
	Approver string
}

// Change makes one change through the connector, with an event before it and
// another with its result. If the first can't be saved, the connector is not
// called, and the error matches ErrNotSent. If the second can't be saved, the error matches ErrResultNotSaved,
// and the connector's error too if there was one.
//
// The connector's error is returned as it is and may contain names.
func (l *Log) Change(ctx context.Context, by By, target core.Connector, c core.Change) (core.Result, error) {
	e, err := changeEvent(by, target.Name(), c)
	if err != nil {
		return core.Result{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	if err := l.add(ctx, e); err != nil {
		return core.Result{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	result, err := target.Apply(ctx, c)
	e.Result = string(resultOf(err))
	// Stopping the program must not lose the result of a change already made.
	if saveErr := l.add(context.WithoutCancel(ctx), e); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("%w: %w", ErrResultNotSaved, saveErr))
	}
	return result, err
}

func changeEvent(by By, target string, c core.Change) (store.AuditEvent, error) {
	if !c.Kind.Valid() {
		return store.AuditEvent{}, errors.New("audit: unknown kind of change")
	}
	if by.Run == "" || by.Person == "" || target == "" || c.Reason == "" ||
		(c.StudentNumber == "") != (c.Kind == core.ChangeCreateOU) {
		return store.AuditEvent{}, errors.New("audit: a change needs a run, a person, a target, a reason and a student number (but create_ou has no student)")
	}
	names := slices.AppendSeq([]string{}, maps.Keys(c.Before)) // never nil, which JSON writes as null
	names = slices.AppendSeq(names, maps.Keys(c.After))
	slices.Sort(names)
	names = slices.Compact(names)

	texts := append([]string{by.Run, by.Person, by.Approver, target, c.ID, c.Reason}, names...)
	before, after := recorded(c.Before), recorded(c.After)
	texts = slices.AppendSeq(texts, maps.Values(before))
	texts = slices.AppendSeq(texts, maps.Values(after))
	// A district may use the student number as the first password. It has to be
	// in the log anyway, and does not say that it is a password.
	if password := c.Password.Reveal(); password != "" && !strings.Contains(c.StudentNumber, password) {
		for _, text := range texts {
			if strings.Contains(text, password) {
				return store.AuditEvent{}, errPassword
			}
		}
	}
	return store.AuditEvent{
		Run: by.Run, PlanID: by.PlanID, ChangeID: c.ID, Target: target, StudentNumber: c.StudentNumber,
		Kind: string(c.Kind), Fields: toJSON(names), Before: toJSON(before), After: toJSON(after),
		Reason: c.Reason, Person: by.Person, Approver: by.Approver, Result: string(ResultStarted),
	}, nil
}

// recorded keeps only the values the log may hold: OU, status and group.
func recorded(values map[string]string) map[string]string {
	kept := map[string]string{}
	for _, key := range []string{core.KeyPlacement, core.KeyEnabled, core.KeyGroup} {
		if value, ok := values[key]; ok {
			kept[key] = value
		}
	}
	return kept
}

// Event is something other than a change to an account, such as a sign-in. It
// must not contain passwords or students' names.
type Event struct {
	Kind          Kind
	Run           string // these four can be empty
	PlanID        int64
	Target        string
	StudentNumber string
	Reason        string
	Person        string // required
	Approver      string
	Result        Result
}

// Record adds an event that is not a change to an account.
func (l *Log) Record(ctx context.Context, e Event) error {
	if !kindPattern.MatchString(string(e.Kind)) || core.ChangeKind(e.Kind).Valid() || e.Kind == KindNewKey {
		return fmt.Errorf("audit: %q can't be recorded as an event of its own", e.Kind)
	}
	if e.Person == "" || !e.Result.valid() {
		return errors.New("audit: an event needs a person and a known result")
	}
	return l.add(ctx, store.AuditEvent{
		Run: e.Run, PlanID: e.PlanID, Target: e.Target, StudentNumber: e.StudentNumber, Kind: string(e.Kind),
		Reason: e.Reason, Person: e.Person, Approver: e.Approver, Result: string(e.Result),
	})
}

// add completes an event and saves it after the newest one.
func (l *Log) add(ctx context.Context, e store.AuditEvent) error {
	return l.store.AppendAuditEvent(ctx, func(last *store.AuditEvent) (store.AuditEvent, error) {
		if last == nil {
			last = &store.AuditEvent{}
		} else if last.KeyID != keyID(l.key) && e.Kind != string(KindNewKey) {
			return store.AuditEvent{}, errOtherKey
		}
		e.ID = last.ID + 1
		e.Format = formatV1
		e.At = store.FormatTime(l.now())
		e.KeyID = keyID(l.key)
		if e.Fields == "" {
			e.Fields, e.Before, e.After = "[]", "{}", "{}"
		}
		e.MAC = seal(l.key, last.MAC, e)
		return e, nil
	})
}

func toJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // text can always be written as JSON
	}
	return string(data)
}
