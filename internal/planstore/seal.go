// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"strconv"

	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// sealer makes the codes that show whether a plan was edited.
type sealer struct {
	key   []byte
	keyID string
}

// newSealer derives a key of its own from the audit key. Without the audit key
// no change can be made, so a separate key would only be one more to lose.
func newSealer(auditKey []byte) (*sealer, error) {
	key, err := hkdf.Key(sha256.New, auditKey, nil, "enrollwright saved plans", sha256.Size)
	if err != nil {
		return nil, err
	}
	id := hmac.New(sha256.New, key)
	writePart(id, "enrollwright plan key id")
	return &sealer{key, hex.EncodeToString(id.Sum(nil)[:8])}, nil
}

// changes returns the code for all changes of a plan. It covers the plan's ID, so
// that they can't be put in another plan.
func (s *sealer) changes(id int64, rows []store.PlanChangeRow) []byte {
	mac := hmac.New(sha256.New, s.key)
	writePart(mac, "enrollwright plan changes")
	writeNumber(mac, id)
	for _, c := range rows {
		writeNumber(mac, c.Position)
		for _, part := range []string{c.ChangeID, c.Target, c.Kind, c.StudentNumber, c.TargetID, c.Before, c.After, c.BaseVersion, c.Reason} {
			writePart(mac, part)
		}
	}
	return mac.Sum(nil)
}

// plan returns the code for every column of a plan but MAC.
func (s *sealer) plan(p store.PlanRow) []byte {
	mac := hmac.New(sha256.New, s.key)
	writePart(mac, "enrollwright plan")
	writeNumber(mac, p.ID)
	writeNumber(mac, p.ImportID)
	writeNumber(mac, p.ChangeCount)
	for _, part := range []string{
		p.CreatedAt, p.CreatedBy, p.State, p.SettingsHash, p.TargetNames, p.Limits, p.Review, p.GroupNames,
		p.ApprovedBy, p.ApprovedAt, p.ApprovalReason, p.StartedAt, p.ClosedBy, p.ClosedReason, p.KeyID, string(p.ChangesMAC),
	} {
		writePart(mac, part)
	}
	if p.Servers != noServers { // as for the school year below
		writePart(mac, "servers")
		writePart(mac, p.Servers)
	}
	if p.SchoolYear != 0 { // not covered as zero, so that plans from before it existed still pass
		writePart(mac, "school year")
		writeNumber(mac, p.SchoolYear)
	}
	if p.RolloverYear != 0 || p.ResetGrades != "" { // the same
		writePart(mac, "rollover")
		writeNumber(mac, p.RolloverYear)
		writePart(mac, p.ResetGrades)
	}
	return mac.Sum(nil)
}

// noServers is what a plan has if none of its targets needs a certain server.
const noServers = "{}"

// progress returns the code for every column of a row of progress but MAC.
func (s *sealer) progress(p store.ProgressRow) []byte {
	mac := hmac.New(sha256.New, s.key)
	writePart(mac, "enrollwright plan progress")
	writeNumber(mac, p.PlanID)
	writeNumber(mac, p.Position)
	for _, part := range []string{p.ChangeID, p.TargetID, p.Version, p.MadeAt} {
		writePart(mac, part)
	}
	return mac.Sum(nil)
}

// snapshot returns the code for a target's accounts that are saved with a plan.
func (s *sealer) snapshot(planID int64, r store.PlanSnapshotRow) []byte {
	mac := hmac.New(sha256.New, s.key)
	writePart(mac, "enrollwright plan snapshot")
	writeNumber(mac, planID)
	writePart(mac, r.Target)
	writePart(mac, string(r.Accounts))
	return mac.Sum(nil)
}

func writeNumber(h hash.Hash, n int64) { writePart(h, strconv.FormatInt(n, 10)) }

// writePart puts the length first, so that text can't move from one column to
// the next without changing the code.
func writePart(h hash.Hash, part string) {
	_ = binary.Write(h, binary.BigEndian, uint64(len(part))) // a hash never fails
	_, _ = h.Write([]byte(part))
}
