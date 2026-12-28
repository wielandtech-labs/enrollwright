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
	// Unchecked counts the oldest events, which were made with an earlier key.
	// They could have been edited.
	Unchecked int64
	// NewKey is the event that replaced the earlier key, if Unchecked isn't zero.
	NewKey store.AuditEvent
}

// Verify checks every event. It returns a *BadEventError if the log was edited.
func Verify(ctx context.Context, view *store.View, keys *secrets.Store) (Report, error) {
	last, err := view.LastAuditEvent(ctx)
	if err != nil || last == nil {
		return Report{}, err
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
		switch {
		case e.KeyID != current && !checking:
			if e.ID == 1 || e.KeyID != previous.KeyID {
				otherKeySince = e.ID
			}
			report.Unchecked++
			previous = e
			return nil
		case e.KeyID == current && !checking && e.ID > 1:
			// Only a new-key event may follow events made with another key.
			if e.Kind != string(KindNewKey) {
				return &BadEventError{otherKeySince, "was changed"}
			}
			report.NewKey = e
		}
		checking = true
		if e.Format != formatV1 || e.KeyID != current || !hmac.Equal(e.MAC, seal(key, previous.MAC, e)) {
			return &BadEventError{e.ID, "was changed"}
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
	return report, nil
}

var errOtherKey = errors.New("its events were made with another audit key. Check --secrets first. " +
	`If the earlier key is lost, "enrollwright audit new-key" starts a new one`)
