// SPDX-License-Identifier: AGPL-3.0-or-later

package planstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/plan"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func snapshotRows(snapshots map[config.Target]plan.Snapshot) ([]store.PlanSnapshotRow, error) {
	var rows []store.PlanSnapshotRow
	for _, target := range slices.Sorted(maps.Keys(snapshots)) {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if err := errors.Join(json.NewEncoder(w).Encode(snapshots[target]), w.Close()); err != nil {
			return nil, err
		}
		rows = append(rows, store.PlanSnapshotRow{Target: string(target), Accounts: b.Bytes()})
	}
	return rows, nil
}

// Snapshots returns what each target held when the plan was made. It returns nil if
// that was not saved, as for a plan that isn't for a rollover. The error matches
// ErrEdited if it is not as it was saved.
func (r *Reader) Snapshots(ctx context.Context, planID int64) (map[config.Target]plan.Snapshot, error) {
	fail := func(err error) (map[config.Target]plan.Snapshot, error) {
		return nil, fmt.Errorf("the accounts saved with plan %d: %w", planID, err)
	}
	rows, err := r.view.PlanSnapshots(ctx, planID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if r.keyErr != nil {
		return nil, r.keyErr
	}
	snapshots := map[config.Target]plan.Snapshot{}
	for _, row := range rows {
		if !hmac.Equal(row.MAC, r.seal.snapshot(planID, row)) {
			return fail(ErrEdited)
		}
		unzip, err := gzip.NewReader(bytes.NewReader(row.Accounts))
		if err != nil {
			return fail(err)
		}
		var s plan.Snapshot
		if err := json.NewDecoder(unzip).Decode(&s); err != nil {
			return fail(err)
		}
		snapshots[config.Target(row.Target)] = s
	}
	return snapshots, nil
}
