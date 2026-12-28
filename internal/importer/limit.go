// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// KindAcceptImport is the audit event for an export that a person accepted
// although it has too few active students.
const KindAcceptImport audit.Kind = "accept_import"

// Limit is how far the number of active students may drop.
type Limit struct {
	MaxDropPercent float64 // config.Limits.MaxImportDropPercent
	// Accept lets one export past the limit. It is nil unless a person asked.
	Accept *Acceptance
}

// Acceptance is a person's decision to import one export that was rejected for
// having too few active students.
type Acceptance struct {
	ID     string // from the rejection
	Person string
	Reason string // goes in the audit log, so it must not have names in it
	Log    *audit.Log
}

// exportID names one export for Acceptance. It changes with the file, the
// settings for reading it, and the import it is compared with, so that a person
// accepts only what they were told about.
func exportID(imp, latest store.Import) (string, error) {
	data, err := json.Marshal([]any{imp.FileHash, imp.MappingHash, latest.ID})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6]), nil
}

// saveWithin saves the import if it is within the limit, or was accepted.
func saveWithin(ctx context.Context, db *store.Store, imp, latest store.Import, students []core.Student, limit Limit) (store.Import, error) {
	drop, err := checkDrop(ctx, db, latest, students, limit)
	if err != nil {
		return store.Import{}, err
	}
	id, err := exportID(imp, latest)
	if err != nil {
		return store.Import{}, err
	}
	accept := limit.Accept
	switch {
	case !drop.TooMany && accept != nil:
		return store.Import{}, reject(`this export is within the limit, so there is nothing to accept. Run "enrollwright import" instead`)
	case !drop.TooMany:
		return db.SaveImport(ctx, imp, students)
	case accept == nil:
		return store.Import{}, reject("%s. If that is right, accept this one export with: enrollwright import accept %s --reason TEXT "+
			"and the same --config and --db", drop, id)
	case accept.ID != id:
		return store.Import{}, reject("the export, the settings or the saved students changed since %q was rejected. "+
			"This export is %s, and %s. Check it again before accepting it", accept.ID, id, drop)
	case accept.Person == "" || accept.Reason == "" || accept.Log == nil:
		return store.Import{}, errors.New("accepting an export needs a person, a reason and the audit log")
	}

	event := audit.Event{
		Kind: KindAcceptImport, Person: accept.Person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("Export %s: %s. Accepted because: %s", id, drop, accept.Reason),
	}
	if err := accept.Log.Record(ctx, event); err != nil {
		return store.Import{}, err
	}
	saved, err := db.SaveImport(ctx, imp, students)
	event.Result = audit.ResultOK
	if err != nil {
		event.Result = audit.ResultFailed
	}
	// Stopping the program must not lose the result.
	if logErr := accept.Log.Record(context.WithoutCancel(ctx), event); logErr != nil {
		if err == nil {
			logErr = fmt.Errorf("the students are saved, but not the result in the audit log: %w", logErr)
		}
		err = errors.Join(err, logErr)
	}
	return saved, err
}

func checkDrop(ctx context.Context, db *store.Store, latest store.Import, students []core.Student, limit Limit) (guard.Drop, error) {
	saved, err := db.Students(ctx)
	if err != nil {
		return guard.Drop{}, err
	}
	var before []core.Student
	for _, s := range saved {
		if s.LastImportID == latest.ID { // a student who went missing earlier has already been counted
			before = append(before, s.Student)
		}
	}
	return guard.CheckImport(before, students, limit.MaxDropPercent)
}
