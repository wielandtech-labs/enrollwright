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
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// Report says what an import did.
type Report struct {
	File string // the file's name, without its folder; or LooseFiles
	// Skipped is true if the file and its mapping are the same as in the latest
	// import. Import then describes that one.
	Skipped bool
	Import  store.Import
	// LeftOut is how many rows the preset left out, such as historical students.
	// It is zero if the import was skipped.
	LeftOut int
	// Warnings are about students who were imported, but may need a look. There
	// are none if the import was skipped.
	Warnings []Problem
	// ClearErr says why the export could not be deleted or archived. The import
	// itself is saved, and the next run skips the file and tries again.
	ClearErr error
}

// LooseFiles is the report's file name for a OneRoster export that is not a zip.
const LooseFiles = "OneRoster files"

// Run waits for the export to settle, reads it, saves it, and then deletes or
// archives it. If the export is refused, the error is a *Rejection. The zone
// says which day it is in the district.
func Run(ctx context.Context, db *store.Store, src config.Source, zone *time.Location, limit Limit) (Report, error) {
	var look finder
	switch src.Type {
	case config.SourceMapped:
		name, err := find(src)
		if err != nil {
			return Report{}, err
		}
		look = justFile(name)
	case config.SourceOneRoster:
		look = func() ([]exportFile, error) { return findOneRoster(src.Path) }
		if _, err := look(); err != nil {
			return Report{}, err
		}
	default:
		return Report{}, errors.New("source.type is not set")
	}
	if err := prepareArchive(src); err != nil {
		return Report{}, err
	}
	files, err := waitUntilSettled(ctx, look, src.SettleFor)
	if err != nil {
		return Report{}, err
	}

	var in contents
	if src.Type == config.SourceOneRoster {
		in, err = readOneRoster(files, src.OneRoster, time.Now().In(zone))
	} else {
		in, err = readMapped(files, src.Mapping)
	}
	if err != nil {
		return Report{}, err
	}
	report := Report{File: in.name}
	if err := save(ctx, db, in, time.Now().In(zone), limit, &report); err != nil {
		return Report{}, err
	}
	report.ClearErr = clearAway(src, files, time.Now())
	return report, nil
}

// contents is an export that has been read.
type contents struct {
	name        string
	fileHash    string
	mappingHash string // of everything else that decides what the files mean
	parse       func() (parsed, error)
}

// parsed is what an export says.
type parsed struct {
	students []core.Student
	warnings []Problem
	leftOut  int
}

func readMapped(files []exportFile, m *config.Mapping) (contents, error) {
	f := &files[0]
	var err error
	if f.data, err = read(f.path, f.info); err != nil {
		return contents{}, err
	}
	mappingHash, err := hashSettings(m)
	return contents{filepath.Base(f.path), hash(f.data), mappingHash, func() (parsed, error) {
		students, leftOut, err := Parse(f.data, m)
		return parsed{students: students, leftOut: leftOut}, err
	}}, err
}

func save(ctx context.Context, db *store.Store, in contents, today time.Time, limit Limit, report *Report) error {
	imp := store.Import{
		Source: in.name, FileHash: in.fileHash, MappingHash: in.mappingHash, ImportedAt: time.Now(),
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
	out, err := in.parse()
	if err != nil {
		return err
	}
	report.Warnings, report.LeftOut = out.warnings, out.leftOut
	report.Import, err = saveWithin(ctx, db, imp, latest, out.students, today, limit)
	return err
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hashSettings identifies the settings that decide what a file means. JSON sorts
// the keys of a map, so equal settings always give the same hash.
func hashSettings(settings any) (string, error) {
	data, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("read the column mapping: %w", err)
	}
	return hash(data), nil
}
