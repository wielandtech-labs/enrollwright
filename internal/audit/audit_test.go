// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

var (
	start = time.Date(2027, 7, 1, 4, 0, 0, 0, time.UTC)
	by    = By{Run: "run-1", Person: "tech", Approver: "director"}
)

func clock() time.Time { return start }

// fixture is a database with its secrets folder.
type fixture struct {
	path, folder string
	db           *store.Store
	keys         *secrets.Store
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{path: filepath.Join(dir, "test.db"), folder: filepath.Join(dir, "secrets")}
	var err error
	if f.db, err = store.Open(t.Context(), f.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	if f.keys, err = secrets.Open(f.folder); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) open(t *testing.T) *Log {
	t.Helper()
	l, err := Open(t.Context(), f.db, f.keys, clock)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// edit changes the database behind Enrollwright's back.
func (f *fixture) edit(t *testing.T, queries ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range queries {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

const (
	dropUpdate = "DROP TRIGGER audit_events_no_update"
	dropDelete = "DROP TRIGGER audit_events_no_delete"
)

func (f *fixture) events(t *testing.T) []store.AuditEvent {
	t.Helper()
	var events []store.AuditEvent
	err := f.db.EachAuditEvent(t.Context(), "", time.Time{}, func(e store.AuditEvent) error {
		events = append(events, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// directory is a connector that does what the test says.
type directory struct {
	core.Connector
	calls int
	apply func() error
}

func (d *directory) Name() string { return "google" }

func (d *directory) Apply(context.Context, core.Change) (core.Result, error) {
	d.calls++
	if d.apply == nil {
		return core.Result{TargetID: "id"}, nil
	}
	return core.Result{}, d.apply()
}

func move(student string) core.Change {
	return core.Change{
		ID: "change-" + student, Kind: core.ChangeMove, StudentNumber: student, TargetID: "id",
		Before: map[string]string{core.KeyPlacement: "/Old", core.KeyUsername: "hidden-old"},
		After:  map[string]string{core.KeyPlacement: "/New", core.KeyUsername: "hidden-new"},
		Reason: "grade changed",
	}
}

func fill(t *testing.T, l *Log, changes int) {
	t.Helper()
	for i := range changes {
		if _, err := l.Change(t.Context(), by, &directory{}, move(fmt.Sprintf("00%d", i+1))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChangeRecordsBothEvents(t *testing.T) {
	f := newFixture(t)
	result, err := f.open(t).Change(t.Context(), by, &directory{}, move("001"))
	if err != nil || result.TargetID != "id" {
		t.Fatalf("Change = %+v, %v", result, err)
	}
	events := f.events(t)
	if len(events) != 2 {
		t.Fatalf("%d events, want 2", len(events))
	}
	for i, e := range events {
		want := store.AuditEvent{
			ID: int64(i + 1), Format: 1, At: "2027-07-01T04:00:00.000Z", Run: "run-1", ChangeID: "change-001",
			Target: "google", StudentNumber: "001", Kind: "move", Fields: `["placement","username"]`,
			Before: `{"placement":"/Old"}`, After: `{"placement":"/New"}`, Reason: "grade changed",
			Person: "tech", Approver: "director", Result: []string{"started", "ok"}[i], KeyID: e.KeyID, MAC: e.MAC,
		}
		if fmt.Sprint(e) != fmt.Sprint(want) {
			t.Errorf("event %d\n got %+v\nwant %+v", i+1, e, want)
		}
	}
}

// A change without values, in a saved plan.
func TestPasswordChangeEvent(t *testing.T) {
	f := newFixture(t)
	f.edit(t, "INSERT INTO plans (id, created_at, state) VALUES (3, '', '')")
	who := by
	who.PlanID = 3
	c := core.Change{ID: "1", Kind: core.ChangeSetPassword, StudentNumber: "001", TargetID: "id", Reason: "returned"}
	if _, err := f.open(t).Change(t.Context(), who, &directory{}, c); err != nil {
		t.Fatal(err)
	}
	for _, e := range f.events(t) {
		if e.PlanID != 3 || e.Fields != "[]" || e.Before != "{}" || e.After != "{}" {
			t.Errorf("event %+v", e)
		}
	}
}

func TestResults(t *testing.T) {
	for want, err := range map[Result]error{
		ResultRefused:          fmt.Errorf("ad: %w", core.ErrRefused),
		ResultAccountChanged:   core.ErrStaleVersion,
		ResultNotFound:         core.ErrNotFound,
		ResultTemporaryFailure: &core.RetryableError{Err: errors.New("slow down")},
		ResultFailed:           errors.New("Ada Lovelace already exists"),
	} {
		f := newFixture(t)
		_, got := f.open(t).Change(t.Context(), by, &directory{apply: func() error { return err }}, move("001"))
		if got != err {
			t.Errorf("%s: Change returned %v, want the connector's own error", want, got)
		}
		if e := f.events(t)[1]; e.Result != string(want) {
			t.Errorf("result = %s, want %s", e.Result, want)
		}
	}
}

// If the audit write fails, the directory change does not happen.
func TestNoChangeWithoutAudit(t *testing.T) {
	fail := func(when string) string {
		return "CREATE TRIGGER fail BEFORE INSERT ON audit_events " + when + " BEGIN SELECT RAISE(ABORT, 'disk full'); END"
	}
	t.Run("before", func(t *testing.T) {
		f, d := newFixture(t), &directory{}
		l := f.open(t)
		f.edit(t, fail(""))
		if _, err := l.Change(t.Context(), by, d, move("001")); err == nil || errors.Is(err, ErrResultNotSaved) {
			t.Errorf("Change = %v, want the failed write", err)
		}
		if d.calls != 0 {
			t.Error("the directory was changed without an audit event")
		}
	})
	// Triggers that lose the event without an error.
	for name, trigger := range map[string]string{
		"ignored": "CREATE TRIGGER x BEFORE INSERT ON audit_events BEGIN SELECT RAISE(IGNORE); END",
		"deleted": "CREATE TRIGGER x AFTER INSERT ON audit_events BEGIN DELETE FROM audit_events WHERE id = NEW.id; END",
		"changed": "CREATE TRIGGER x AFTER INSERT ON audit_events BEGIN UPDATE audit_events SET reason = '' WHERE id = NEW.id; END",
	} {
		t.Run(name, func(t *testing.T) {
			f, d := newFixture(t), &directory{}
			l := f.open(t)
			f.edit(t, dropDelete, dropUpdate, trigger)
			if _, err := l.Change(t.Context(), by, d, move("001")); err == nil || d.calls != 0 {
				t.Errorf("Change = %v after %d calls", err, d.calls)
			}
		})
	}
	t.Run("stopped before", func(t *testing.T) {
		f, d := newFixture(t), &directory{}
		l := f.open(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := l.Change(ctx, by, d, move("001")); err == nil || d.calls != 0 {
			t.Errorf("Change = %v after %d calls", err, d.calls)
		}
	})
	t.Run("after", func(t *testing.T) {
		f := newFixture(t)
		l := f.open(t)
		f.edit(t, fail("WHEN NEW.result <> 'started'"))
		d := &directory{apply: func() error { return core.ErrRefused }}
		_, err := l.Change(t.Context(), by, d, move("001"))
		if !errors.Is(err, ErrResultNotSaved) || !errors.Is(err, core.ErrRefused) {
			t.Errorf("Change = %v, want both errors", err)
		}
	})
	t.Run("stopped during", func(t *testing.T) {
		f := newFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		d := &directory{apply: func() error { cancel(); return nil }}
		if _, err := f.open(t).Change(ctx, by, d, move("001")); err != nil {
			t.Error(err)
		}
		if events := f.events(t); len(events) != 2 || events[1].Result != "ok" {
			t.Errorf("the result was lost: %+v", events)
		}
	})
}

func TestVerifyFindsEdits(t *testing.T) {
	const middle = 5
	tests := map[string]struct {
		queries []string
		want    int64
	}{
		"nothing":       {nil, 0},
		"remove middle": {[]string{dropDelete, "DELETE FROM audit_events WHERE id = 5"}, middle},
		"remove first":  {[]string{dropDelete, "DELETE FROM audit_events WHERE id = 1"}, 1},
		"remove and renumber": {[]string{dropDelete, dropUpdate, "DELETE FROM audit_events WHERE id = 5",
			"UPDATE audit_events SET id = id - 1 WHERE id = 6", "UPDATE audit_events SET id = id - 1 WHERE id > 6"}, middle},
		"swap": {[]string{dropUpdate, "UPDATE audit_events SET id = 99 WHERE id = 5",
			"UPDATE audit_events SET id = 5 WHERE id = 6", "UPDATE audit_events SET id = 6 WHERE id = 99"}, middle},
		"add before":       {[]string{"INSERT INTO audit_events (id, at, target, student_number, kind, reason, approver, result) VALUES (0,'','','','','','','')"}, 0},
		"add after":        {[]string{"INSERT INTO audit_events (at, target, student_number, kind, reason, approver, result) VALUES ('','','','','','','')"}, 9},
		"change newest":    {[]string{dropUpdate, "UPDATE audit_events SET result = 'x' WHERE id = 8"}, 8},
		"first key":        {[]string{dropUpdate, "UPDATE audit_events SET key_id = 'x', reason = 'x' WHERE id = 1"}, 1},
		"first three keys": {[]string{dropUpdate, "UPDATE audit_events SET key_id = 'x' WHERE id < 4"}, 1},
		"move text":        {[]string{dropUpdate, "UPDATE audit_events SET person = 'techd', approver = 'irector' WHERE id = 5"}, middle},
	}
	for _, column := range []string{
		"at", "run", "change_id", "target", "student_number", "kind", "reason", "person", "approver", "result", "key_id",
	} {
		tests["change "+column] = struct {
			queries []string
			want    int64
		}{[]string{dropUpdate, "UPDATE audit_events SET " + column + " = 'x' WHERE id = 5"}, middle}
	}
	for column, value := range map[string]string{
		"format": "2", "plan_id": "1", "fields": "'[]'", "before_values": "'{}'", "after_values": "'{}'", "mac": "x'00'",
	} {
		tests["change "+column] = struct {
			queries []string
			want    int64
		}{[]string{dropUpdate, "UPDATE audit_events SET " + column + " = " + value + " WHERE id = 5"}, middle}
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			fill(t, f.open(t), 4) // 8 events
			f.edit(t, tt.queries...)
			report, err := Verify(t.Context(), &f.db.View, f.keys, nil)
			if tt.queries == nil {
				if err != nil || report.Events != 8 || report.Unchecked != 0 {
					t.Errorf("Verify = %+v, %v", report, err)
				}
				return
			}
			bad, ok := errors.AsType[*BadEventError](err)
			if !ok || bad.ID != tt.want {
				t.Errorf("Verify = %v, want event %d", err, tt.want)
			}
		})
	}
}

// An index that leaves out a student must not hide them from a search.
func TestSearchIgnoresTheIndex(t *testing.T) {
	f := newFixture(t)
	fill(t, f.open(t), 2)
	f.edit(t, "PRAGMA writable_schema = 1; "+
		"CREATE TEMP TABLE was AS SELECT sql FROM sqlite_schema WHERE name = 'audit_events_student'; "+
		"DROP INDEX audit_events_student; "+
		"CREATE INDEX audit_events_student ON audit_events (student_number) WHERE student_number <> '002'; "+
		"UPDATE sqlite_schema SET sql = (SELECT sql FROM was) WHERE name = 'audit_events_student'")
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	view, err := store.OpenReadOnly(t.Context(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	found := 0
	if err := view.EachAuditEvent(t.Context(), "002", time.Time{}, func(store.AuditEvent) error { found++; return nil }); err != nil || found != 2 {
		t.Errorf("found %d events, want 2: %v", found, err)
	}
}

func TestCheckpointFindsRemovedNewestEvents(t *testing.T) {
	f := newFixture(t)
	verify := func(expect *Checkpoint) (Report, error) {
		return Verify(t.Context(), &f.db.View, f.keys, expect)
	}
	fill(t, f.open(t), 2)
	report, err := verify(nil)
	if err != nil {
		t.Fatal(err)
	}
	noted, err := ParseCheckpoint(report.Last.String())
	if err != nil || noted.ID != 4 {
		t.Fatalf("checkpoint %v, %v", noted, err)
	}
	fill(t, f.open(t), 1)
	if _, err := verify(&noted); err != nil {
		t.Errorf("Verify with the event still there: %v", err)
	}
	f.edit(t, dropDelete, "DELETE FROM audit_events WHERE id > 2")
	wantBad := func(when string) {
		t.Helper()
		if _, err := verify(nil); err != nil {
			t.Errorf("%s, without a checkpoint: %v", when, err)
		}
		_, err := verify(&noted)
		if bad, ok := errors.AsType[*BadEventError](err); !ok || bad.ID != 4 {
			t.Errorf("%s: %v, want event 4", when, err)
		}
	}
	wantBad("removed")
	if err := f.open(t).Record(t.Context(), Event{Kind: "sign_in", Person: "x", Result: ResultOK}); err != nil {
		t.Fatal(err)
	}
	fill(t, f.open(t), 2)
	wantBad("removed and replaced")
	f.edit(t, "DELETE FROM audit_events")
	wantBad("all removed")

	for _, bad := range []string{"", "4", "4:", "4:abcd", "0:" + noted.Code, "x:" + noted.Code, noted.Code} {
		if _, err := ParseCheckpoint(bad); err == nil {
			t.Errorf("ParseCheckpoint accepted %q", bad)
		}
	}
}

// Every column has to be covered, including ones that later issues add.
func TestVerifyCoversEveryColumn(t *testing.T) {
	f := newFixture(t)
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var columns int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_table_info('audit_events')").Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 18 {
		t.Errorf("audit_events has %d columns, not 18: cover a new one in seal under a new format, and test an edit to it", columns)
	}
}

// Saved events are never rewritten, so these codes must never change.
func TestFormatV1IsFixed(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	e := store.AuditEvent{
		ID: 7, Format: 1, At: "2027-07-01T04:00:00.000Z", Run: "run", PlanID: 3, ChangeID: "change", Target: "google",
		StudentNumber: "001", Kind: "move", Fields: `["placement"]`, Before: `{"placement":"/Old"}`,
		After: `{"placement":"/New"}`, Reason: "reason", Person: "tech", Approver: "director", Result: "ok", KeyID: keyID(key),
	}
	if got := e.KeyID; got != "e5339d023b77b42b" {
		t.Errorf("key ID = %s", got)
	}
	if got := hex.EncodeToString(seal(key, []byte("previous"), e)); got != "54fab9274d829a24cea95cd72ea774042866325ff2ded46dd6aaf76238b47747" {
		t.Errorf("code = %s", got)
	}
}

func TestLostKey(t *testing.T) {
	f := newFixture(t)
	keyFile := filepath.Join(f.folder, "audit-key")
	fill(t, f.open(t), 2) // events 1 to 4
	if err := NewKey(t.Context(), f.db, f.keys, clock, "tech", "why"); !errors.Is(err, ErrKeyInUse) {
		t.Errorf("NewKey with a working key: %v", err)
	}
	original, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}

	// Lost. Nothing may create a key without being asked to.
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), f.db, f.keys, clock); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Open without the key: %v", err)
	}
	if _, err := Verify(t.Context(), &f.db.View, f.keys, nil); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("Verify without the key: %v", err)
	}
	if _, err := os.Stat(keyFile); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a new key was created")
	}

	// Another key, such as after "secrets set --service-account".
	if _, err := f.keys.EnsureAuditKey(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), f.db, f.keys, clock); !errors.Is(err, errOtherKey) {
		t.Errorf("Open with another key: %v", err)
	}
	if _, err := Verify(t.Context(), &f.db.View, f.keys, nil); !errors.Is(err, errOtherKey) {
		t.Errorf("Verify with another key: %v", err)
	}
	for _, blank := range [][2]string{{"", "why"}, {"tech", " "}} {
		if err := NewKey(t.Context(), f.db, f.keys, clock, blank[0], blank[1]); err == nil {
			t.Errorf("NewKey accepted %q", blank)
		}
	}
	if err := NewKey(t.Context(), f.db, f.keys, clock, "tech", "moved servers"); err != nil {
		t.Fatal(err)
	}
	fill(t, f.open(t), 1) // events 6 and 7
	report, err := Verify(t.Context(), &f.db.View, f.keys, nil)
	if err != nil || report.Events != 7 || report.Unchecked != 4 || report.NewKey.Reason != "moved servers" {
		t.Errorf("Verify = %+v, %v", report, err)
	}

	// A new-key event that was relabeled.
	f.edit(t, dropUpdate, "UPDATE audit_events SET key_id = 'x' WHERE id = 5")
	_, err = Verify(t.Context(), &f.db.View, f.keys, nil)
	if bad, ok := errors.AsType[*BadEventError](err); !ok || bad.ID != 5 {
		t.Errorf("Verify of a relabeled new-key event: %v", err)
	}
	f.edit(t, "UPDATE audit_events SET key_id = (SELECT key_id FROM audit_events WHERE id = 6) WHERE id = 5")

	// Damaged, as a key from another Windows machine is.
	if err := os.WriteFile(keyFile, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), f.db, f.keys, clock); !errors.Is(err, secrets.ErrUnusable) {
		t.Errorf("Open with a damaged key: %v", err)
	}
	if err := NewKey(t.Context(), f.db, f.keys, clock, "tech", "moved again"); err != nil {
		t.Fatal(err)
	}
	report, err = Verify(t.Context(), &f.db.View, f.keys, nil)
	if err != nil || report.Events != 8 || report.Unchecked != 7 {
		t.Errorf("Verify = %+v, %v", report, err)
	}
	aside, err := filepath.Glob(filepath.Join(f.folder, ".audit-key-*"))
	if err != nil || len(aside) != 1 {
		t.Errorf("the damaged key was not kept: %q, %v", aside, err)
	}

	// Without the new-key event, the switch is an edit.
	f.edit(t, "UPDATE audit_events SET kind = 'move' WHERE id = 8")
	_, err = Verify(t.Context(), &f.db.View, f.keys, nil)
	if bad, ok := errors.AsType[*BadEventError](err); !ok || bad.ID != 8 {
		t.Errorf("Verify of a key change without its event: %v", err)
	}

	// An older key that was used before is not taken for a new one.
	if err := os.WriteFile(keyFile, original, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Verify(t.Context(), &f.db.View, f.keys, nil)
	if _, edited := errors.AsType[*BadEventError](err); err == nil || edited || !strings.Contains(err.Error(), "event 5") {
		t.Errorf("Verify with an older key: %v", err)
	}
	if err := NewKey(t.Context(), f.db, f.keys, clock, "tech", "why"); err == nil || errors.Is(err, ErrKeyInUse) {
		t.Errorf("NewKey with a key from older events: %v", err)
	}
}

// A long-running service must not go on with a key that was replaced meanwhile.
func TestReplacedKeyStopsAnOpenLog(t *testing.T) {
	f, d := newFixture(t), &directory{}
	l := f.open(t)
	fill(t, l, 1)
	if err := os.Remove(filepath.Join(f.folder, "audit-key")); err != nil {
		t.Fatal(err)
	}
	if err := NewKey(t.Context(), f.db, f.keys, clock, "tech", "why"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Change(t.Context(), by, d, move("001")); !errors.Is(err, errOtherKey) || d.calls != 0 {
		t.Errorf("Change = %v after %d calls", err, d.calls)
	}
}

// Known passwords are in none of the database, its backup, or the exports.
func TestNoPasswords(t *testing.T) {
	f := newFixture(t)
	l := f.open(t)
	csvPath := filepath.Join(t.TempDir(), "google.csv")
	header := "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash\n"
	if err := os.WriteFile(csvPath, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := file.Open("google", csvPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()

	first, second, leaked := "Made-up-passphrase-41", "Made-up-passphrase-42", "Made-up-passphrase-43"
	created, err := l.Change(t.Context(), by, target, core.Change{
		ID: "1", Kind: core.ChangeCreate, StudentNumber: "001",
		After: map[string]string{
			core.KeyStudentNumber: "001", core.KeyUsername: "made.up", core.KeyEmail: "made.up@example.org",
			core.KeyEnabled: "true", core.KeyPlacement: "/Students",
		},
		Password: core.NewSecret(first), Reason: "new student",
	})
	if err != nil {
		t.Fatal(err)
	}
	account, err := target.Get(t.Context(), created.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Change(t.Context(), by, target, core.Change{
		ID: "2", Kind: core.ChangeSetPassword, StudentNumber: "001", TargetID: created.TargetID,
		Password: core.NewSecret(second), BaseVersion: account.Version, Reason: "returned",
	}); err != nil {
		t.Fatal(err)
	}

	// A connector whose error repeats the password.
	c := move("002")
	c.Kind, c.Password = core.ChangeSetPassword, core.NewSecret(leaked)
	rude := &directory{apply: func() error { return errors.New("bad password " + leaked) }}
	if _, err := l.Change(t.Context(), by, rude, c); err == nil {
		t.Error("the error was lost")
	}
	// A password in the wrong place.
	for name, spoil := range map[string]func(*core.Change, *By){
		"reason": func(c *core.Change, _ *By) { c.Reason = "set to " + leaked },
		"id":     func(c *core.Change, _ *By) { c.ID = leaked },
		"field":  func(c *core.Change, _ *By) { c.After = map[string]string{leaked: ""} },
		"value":  func(c *core.Change, _ *By) { c.After = map[string]string{core.KeyGroup: leaked} },
		"person": func(_ *core.Change, b *By) { b.Person = leaked },
	} {
		spoiled, who, d := c, by, &directory{}
		spoil(&spoiled, &who)
		if _, err := l.Change(t.Context(), who, d, spoiled); !errors.Is(err, errPassword) || strings.Contains(err.Error(), leaked) || d.calls != 0 {
			t.Errorf("%s: Change = %v after %d calls", name, err, d.calls)
		}
	}
	// A value that isn't kept is not a reason to refuse.
	c.After = map[string]string{"password": leaked}
	if _, err := l.Change(t.Context(), by, &directory{}, c); err != nil {
		t.Error(err)
	}

	var out bytes.Buffer
	for _, newWriter := range []func() (Writer, error){
		func() (Writer, error) { return NewCSVWriter(&out) },
		func() (Writer, error) { return NewTableWriter(&out) },
	} {
		w, err := newWriter()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range f.events(t) {
			if err := w.Write(e); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	backup := filepath.Join(t.TempDir(), "backup.db")
	if err := store.Backup(t.Context(), f.path, backup); err != nil {
		t.Fatal(err)
	}
	searched := map[string][]byte{"exports": out.Bytes()}
	for _, path := range []string{f.path, f.path + "-wal", backup} {
		if searched[path], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	all := bytes.Join([][]byte{searched[f.path], searched[f.path+"-wal"]}, nil)
	if !bytes.Contains(all, []byte("new student")) || !bytes.Contains(searched[backup], []byte("new student")) {
		t.Fatal("the search doesn't work: it can't find a reason that was saved")
	}
	for where, data := range searched {
		for _, password := range []string{first, second, leaked} {
			if bytes.Contains(data, []byte(password)) {
				t.Errorf("%s contains a password", where)
			}
		}
	}
}

// Some districts use the student number as the first password.
func TestStudentNumberAsPassword(t *testing.T) {
	f := newFixture(t)
	c := move("12345678")
	c.Password = core.NewSecret("12345678")
	if _, err := f.open(t).Change(t.Context(), by, &directory{}, c); err != nil {
		t.Error(err)
	}
}

func TestIncompleteChangesAreRefused(t *testing.T) {
	f := newFixture(t)
	l := f.open(t)
	for name, spoil := range map[string]func(*core.Change, *By){
		"kind":         func(c *core.Change, _ *By) { c.Kind = "delete" },
		"no student":   func(c *core.Change, _ *By) { c.StudentNumber = "" },
		"OU's student": func(c *core.Change, _ *By) { c.Kind = core.ChangeCreateOU },
		"no reason":    func(c *core.Change, _ *By) { c.Reason = "" },
		"no run":       func(_ *core.Change, b *By) { b.Run = "" },
		"no person":    func(_ *core.Change, b *By) { b.Person = "" },
	} {
		c, who, d := move("001"), by, &directory{}
		spoil(&c, &who)
		if _, err := l.Change(t.Context(), who, d, c); err == nil || d.calls != 0 {
			t.Errorf("%s: Change = %v after %d calls", name, err, d.calls)
		}
	}
}

func TestRecord(t *testing.T) {
	f := newFixture(t)
	l := f.open(t)
	f.edit(t, "INSERT INTO plans (id, created_at, state) VALUES (3, '', '')")
	if err := l.Record(t.Context(), Event{
		Kind: "sign_in", Run: "run", PlanID: 3, Target: "google", StudentNumber: "001",
		Reason: "why", Person: "tech", Approver: "director", Result: ResultOK,
	}); err != nil {
		t.Fatal(err)
	}
	got := f.events(t)[0]
	want := store.AuditEvent{
		ID: 1, Format: 1, At: "2027-07-01T04:00:00.000Z", Run: "run", PlanID: 3, Target: "google", StudentNumber: "001",
		Kind: "sign_in", Fields: "[]", Before: "{}", After: "{}", Reason: "why", Person: "tech", Approver: "director",
		Result: "ok", KeyID: got.KeyID, MAC: got.MAC,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	for _, e := range []Event{
		{Kind: "sign_in", Result: ResultOK},
		{Kind: "sign_in", Person: "tech"},
		{Kind: "sign_in", Person: "tech", Result: "Ada Lovelace"},
		{Kind: "", Person: "tech", Result: ResultOK},
		{Kind: "disable", Person: "tech", Result: ResultOK},
		{Kind: KindNewKey, Person: "tech", Result: ResultOK},
	} {
		if err := l.Record(t.Context(), e); err == nil {
			t.Errorf("Record accepted %+v", e)
		}
	}
	report, err := Verify(t.Context(), &f.db.View, f.keys, nil)
	if err != nil || report.Events != 1 {
		t.Errorf("Verify = %+v, %v", report, err)
	}
}

func TestRunIDsDiffer(t *testing.T) {
	a, b := NewRunID(start), NewRunID(start)
	if a == b || !strings.HasPrefix(a, "20270701T040000Z-") {
		t.Errorf("run IDs %s and %s", a, b)
	}
}

func TestWritersMakeTextSafe(t *testing.T) {
	e := store.AuditEvent{
		ID: 1, At: "2027-07-01T04:00:00.000Z", StudentNumber: "001", Kind: "add_group", Target: "google",
		Fields: `["group","username"]`, Before: "{}", After: `{"group":"@staff"}`,
		Reason: "=cmd()", Person: "-x", Approver: "+x", Result: "ok\x1b[2J\n",
	}
	var out bytes.Buffer
	for _, newWriter := range []func() (Writer, error){
		func() (Writer, error) { return NewCSVWriter(&out) },
		func() (Writer, error) { return NewTableWriter(&out) },
	} {
		w, err := newWriter()
		if err == nil {
			err = errors.Join(w.Write(e), w.Flush())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{
		",001,add_group,group;username,,,,,,'@staff,'=cmd(),'-x,'+x,", // CSV
		"group: @staff, username", "ok [2J",                           // table
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	e.Fields = "7"
	w, err := NewCSVWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(e); err == nil {
		t.Error("no error for an event that can't be read")
	}
}
