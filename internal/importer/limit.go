// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/audit"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/guard"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// KindAcceptImport is the audit event for an export that a person accepted
// although too many active students are gone from it.
const KindAcceptImport audit.Kind = "accept_import"

// Limit is how many active students may be gone from an export.
type Limit struct {
	// MaxDropPercent is config.Limits.MaxImportDropPercent. It is for the drop in
	// the total and for the students who left, whether or not others joined.
	MaxDropPercent float64
	// GraduatesUntil is config.Rollover.Closes. Graduates don't count toward the
	// limit from May 1 to this day.
	GraduatesUntil config.MonthDay
	// Accept lets one export past the limit. It is nil unless a person asked.
	Accept *Acceptance
}

// Acceptance is a person's decision to import one export that was rejected for
// being over a limit.
type Acceptance struct {
	ID     string // from the rejection
	Person string
	Reason string // goes in the audit log, so it must not have names in it
	// OpenLog is called only once the ID is known to be right, because opening an
	// empty log creates its key.
	OpenLog func() (*audit.Log, error)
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

// saveWithin saves the import if it is within the limits, or was accepted.
func saveWithin(ctx context.Context, db *store.Store, imp, latest store.Import, students []core.Student, today time.Time, limit Limit) (store.Import, error) {
	drop, err := checkDrop(ctx, db, latest, students, today, limit)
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
		return store.Import{}, reject(`this export is within the limits, so there is nothing to accept. Run "enrollwright import" instead`)
	case !drop.TooMany:
		return db.SaveImport(ctx, imp, students)
	case accept == nil:
		return store.Import{}, reject("%s. If that is right, accept this one export with: enrollwright import accept %s --reason TEXT "+
			"and the same --config, --db and --secrets as always", drop, id)
	case accept.ID != id:
		return store.Import{}, reject("the export, the settings or the saved students changed since %q was rejected, or it is another day and the export has dates. "+
			"This export is %s, and %s. Check it again before accepting it", accept.ID, id, drop)
	case accept.Person == "" || accept.Reason == "" || accept.OpenLog == nil:
		return store.Import{}, errors.New("accepting an export needs a person, a reason and the audit log")
	}

	log, err := accept.OpenLog()
	if err != nil {
		return store.Import{}, err
	}
	event := audit.Event{
		Kind: KindAcceptImport, Person: accept.Person, Result: audit.ResultStarted,
		Reason: fmt.Sprintf("Export %s: %s. Accepted because: %s", id, drop, accept.Reason),
	}
	if err := log.Record(ctx, event); err != nil {
		return store.Import{}, err
	}
	saved, err := db.SaveImport(ctx, imp, students)
	event.Result = audit.ResultOK
	if err != nil {
		event.Result = audit.ResultFailed
	}
	// Stopping the program must not lose the result.
	if logErr := log.Record(context.WithoutCancel(ctx), event); logErr != nil {
		if err == nil {
			logErr = fmt.Errorf("the students are saved, but not the result in the audit log: %w", logErr)
		}
		err = errors.Join(err, logErr)
	}
	return saved, err
}

func checkDrop(ctx context.Context, db *store.Store, latest store.Import, students []core.Student, today time.Time, limit Limit) (guard.Drop, error) {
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
	day := config.MonthDay{Month: today.Month(), Day: today.Day()}
	graduation := !day.Before(config.MonthDay{Month: time.May, Day: 1}) && !limit.GraduatesUntil.Before(day)
	return guard.CheckImport(before, students, limit.MaxDropPercent, graduation)
}
