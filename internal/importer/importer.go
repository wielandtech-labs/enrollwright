// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// ErrNotSupported means this version can't read the settings' source type.
var ErrNotSupported = errors.New("source type oneroster-csv is not supported yet; use mapped-csv")

// Report says what an import did.
type Report struct {
	File string // the file's name, without its folder
	// Skipped is true if the file and its mapping are the same as in the latest
	// import. Import then describes that one.
	Skipped bool
	Import  store.Import
	// ClearErr says why the file could not be deleted or archived. The import
	// itself is saved, and the next run skips the file and tries again.
	ClearErr error
}

// Run waits for the export to settle, reads it, saves it, and then deletes or
// archives it. If the export is refused, the error is a *Rejection.
func Run(ctx context.Context, db *store.Store, src config.Source) (Report, error) {
	if src.Type != config.SourceMapped {
		return Report{}, ErrNotSupported
	}
	name, err := find(src)
	if err != nil {
		return Report{}, err
	}
	if err := prepareArchive(src); err != nil {
		return Report{}, err
	}
	settled, err := waitUntilSettled(ctx, name, src.SettleFor)
	if err != nil {
		return Report{}, err
	}
	data, err := read(name, settled)
	if err != nil {
		return Report{}, err
	}
	report := Report{File: filepath.Base(name)}
	if err := save(ctx, db, src, data, &report); err != nil {
		return Report{}, err
	}
	report.ClearErr = clearAway(src, name, settled, data, time.Now())
	return report, nil
}

func save(ctx context.Context, db *store.Store, src config.Source, data []byte, report *Report) error {
	mappingHash, err := hashMapping(src.Mapping)
	if err != nil {
		return err
	}
	imp := store.Import{
		Source: report.File, FileHash: hash(data), MappingHash: mappingHash, ImportedAt: time.Now(),
	}
	// Compare with the latest import only. If a district goes back to an older
	// file, the students have to go back too.
	latest, found, err := db.LatestImport(ctx)
	if err != nil {
		return err
	}
	if found && latest.FileHash == imp.FileHash && latest.MappingHash == imp.MappingHash {
		report.Skipped, report.Import = true, latest
		return nil
	}
	students, err := Parse(data, src.Mapping)
	if err != nil {
		return err
	}
	report.Import, err = db.SaveImport(ctx, imp, students)
	return err
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hashMapping identifies the settings that decide what a file means. JSON sorts
// the keys of a map, so equal mappings always give the same hash.
func hashMapping(m *config.Mapping) (string, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("read the column mapping: %w", err)
	}
	return hash(data), nil
}
