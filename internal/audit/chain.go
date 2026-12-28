// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// formatV1 says which columns an event's code covers, and how. Saved events are
// never rewritten, so anything that changes seal needs a new number, and
// checking must keep supporting the old ones.
const formatV1 = 1

// seal returns the code that ties an event to the one before it, which has the
// code previous. It covers every column but MAC.
func seal(key, previous []byte, e store.AuditEvent) []byte {
	mac := hmac.New(sha256.New, key)
	writePart(mac, []byte("enrollwright audit event"))
	writePart(mac, previous)
	for _, part := range []string{
		strconv.FormatInt(e.Format, 10), strconv.FormatInt(e.ID, 10), e.At, e.Run,
		strconv.FormatInt(e.PlanID, 10), e.ChangeID, e.Target, e.StudentNumber, e.Kind,
		e.Fields, e.Before, e.After, e.Reason, e.Person, e.Approver, e.Result, e.KeyID,
	} {
		writePart(mac, []byte(part))
	}
	return mac.Sum(nil)
}

// writePart puts the length first, so that text can't move from one column to
// the next without changing the code.
func writePart(h hash.Hash, part []byte) {
	_ = binary.Write(h, binary.BigEndian, uint64(len(part))) // a hash never fails
	_, _ = h.Write(part)
}

// keyID names a key without giving it away.
func keyID(key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("enrollwright audit key id"))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

// BadEventError names the first event that shows the log was edited.
type BadEventError struct {
	ID      int64
	Problem string
}

func (e *BadEventError) Error() string {
	return fmt.Sprintf("the audit log was edited: event %d %s", e.ID, e.Problem)
}

// Report is what Verify found in a log with no sign of edits.
type Report struct {
	Events int64
	Last   Checkpoint // the newest event
	// Unchecked counts the oldest events, which were made with an earlier key.
	// They could have been edited.
	Unchecked int64
	// NewKey is the event that replaced the earlier key, if Unchecked isn't zero.
	NewKey store.AuditEvent
}

// Checkpoint names one event and its code. Kept outside the server, it shows
// later whether that event is still in the log.
type Checkpoint struct {
	ID   int64
	Code string
}

const codeSize = 16 // bytes of the event's code; enough that none can be guessed

func checkpoint(e store.AuditEvent) Checkpoint {
	return Checkpoint{e.ID, hex.EncodeToString(e.MAC[:min(codeSize, len(e.MAC))])}
}

func (c Checkpoint) String() string { return fmt.Sprintf("%d:%s", c.ID, c.Code) }

// ParseCheckpoint reads what String wrote.
func ParseCheckpoint(s string) (Checkpoint, error) {
	number, code, _ := strings.Cut(strings.ToLower(s), ":")
	id, err := strconv.ParseInt(number, 10, 64)
	raw, hexErr := hex.DecodeString(code)
	if err != nil || id < 1 || hexErr != nil || len(raw) != codeSize {
		return Checkpoint{}, errors.New("not an event number and its code, as audit verify prints them")
	}
	return Checkpoint{id, code}, nil
}

// Verify checks every event. It returns a *BadEventError if the log was edited.
// If expect isn't nil, that event must still be there with the same code.
func Verify(ctx context.Context, view *store.View, keys *secrets.Store, expect *Checkpoint) (Report, error) {
	last, err := view.LastAuditEvent(ctx)
	if err != nil {
		return Report{}, err
	}
	if last == nil {
		if expect != nil {
			return Report{}, &BadEventError{expect.ID, "was removed"}
		}
		return Report{}, nil
	}
	key, err := keys.AuditKey()
	if err != nil {
		return Report{}, fmt.Errorf("can't check the audit log: %w", err)
	}
	current := keyID(key)

	var report Report
	var previous store.AuditEvent
	var otherKeySince int64 // where the newest run of events with another key starts
	checking := false       // true from the first event made with the current key
	err = view.EachAuditEvent(ctx, "", time.Time{}, func(e store.AuditEvent) error {
		if want := previous.ID + 1; e.ID > want {
			return &BadEventError{want, "is missing"}
		} else if e.ID < want {
			return &BadEventError{e.ID, "was added"}
		}
		report.Events++
		report.Last = checkpoint(e)
		switch {
		case e.KeyID != current && !checking:
			if e.ID == 1 || e.KeyID != previous.KeyID {
				otherKeySince = e.ID
			}
			if expect != nil && expect.ID == e.ID && *expect != checkpoint(e) {
				return &BadEventError{e.ID, "is not the one expected, so events were removed"}
			}
			report.Unchecked++
			previous = e
			return nil
		case e.KeyID == current && !checking && e.ID > 1:
			// Only a new-key event may follow events made with another key. If
			// this event is intact, the ones before it had their key ID changed.
			if e.Kind != string(KindNewKey) && hmac.Equal(e.MAC, seal(key, previous.MAC, e)) {
				return &BadEventError{otherKeySince, "was changed"}
			}
			report.NewKey = e
		}
		checking = true
		if e.KeyID != current && e.Kind == string(KindNewKey) {
			return fmt.Errorf("can't check the audit log: event %d says that a newer audit key was started. "+
				"Check that --secrets names the folder with the newest key. If it does, the log was edited", e.ID)
		}
		if e.Format != formatV1 || e.KeyID != current || !hmac.Equal(e.MAC, seal(key, previous.MAC, e)) {
			return &BadEventError{e.ID, "was changed"}
		}
		if expect != nil && expect.ID == e.ID && *expect != checkpoint(e) {
			return &BadEventError{e.ID, "is not the one expected, so events were removed"}
		}
		previous = e
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	if !checking && report.Events > 0 {
		return Report{}, fmt.Errorf("can't check the audit log: %w", errOtherKey)
	}
	if expect != nil && expect.ID > report.Events {
		return Report{}, &BadEventError{expect.ID, "was removed"}
	}
	return report, nil
}

var errOtherKey = errors.New("its events were made with another audit key. Check --secrets first. " +
	"If the earlier key is not lost, the log was edited: compare it with a backup. " +
	`If it is lost, "enrollwright audit new-key" starts a new one`)
