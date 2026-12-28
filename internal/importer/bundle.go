// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxUnpacked limits what a whole zip may hold once unpacked, so that a small
// file can't fill the memory.
const maxUnpacked = 512 << 20

// oneRosterFiles are the files in a OneRoster 1.1 or 1.2 export, in lower case
// and without .csv.
// 1.1: https://www.imsglobal.org/node/151096#_Toc480293248
// 1.2: https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv#manifest-csv
var oneRosterFiles = []string{
	"manifest", "academicsessions", "categories", "classes", "classresources", "courses", "courseresources",
	"demographics", "enrollments", "lineitemlearningobjectiveids", "lineitems", "lineitemscorescales", "orgs",
	"resources", "resultlearningobjectiveids", "results", "resultscorescales", "roles", "scorescales",
	"userprofiles", "userresources", "users",
}

// findOneRoster returns the one zip in the folder, or the OneRoster files that
// are loose in it. Other files are left alone.
func findOneRoster(folder string) ([]exportFile, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, fmt.Errorf("look for the export: %w", err)
	}
	var zips, loose []exportFile
	for _, entry := range entries {
		// Windows ignores letter case in file names, so do that everywhere.
		name := strings.ToLower(entry.Name())
		base, isCSV := strings.CutSuffix(name, ".csv")
		isCSV = isCSV && slices.Contains(oneRosterFiles, base)
		if !entry.Type().IsRegular() || (!isCSV && !strings.HasSuffix(name, ".zip")) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("check the export: %w", err)
		}
		f := exportFile{path: filepath.Join(folder, entry.Name()), info: info}
		if isCSV {
			loose = append(loose, f)
		} else {
			zips = append(zips, f)
		}
	}
	switch {
	case len(zips) > 1:
		return nil, reject("%d zip files are in %s; leave only the one to import", len(zips), folder)
	case len(zips) == 1 && len(loose) > 0:
		return nil, reject("both a zip file and loose OneRoster files are in %s; leave only the export to import", folder)
	case len(zips) == 1:
		return zips, nil
	case len(loose) == 0:
		return nil, noExport("no zip file or OneRoster files in %s", folder)
	}
	return loose, nil
}

// opener returns the contents of a file in the export, such as users.csv.
type opener func(name string) ([]byte, error)

func missingFile(name string) error { return reject("%s is missing from the export", name) }

// openLoose keeps what it reads in files, to be archived later.
func openLoose(files []exportFile) opener {
	return func(name string) ([]byte, error) {
		var found *exportFile
		for i := range files {
			if strings.EqualFold(filepath.Base(files[i].path), name) {
				if found != nil {
					return nil, reject("%s is in the export more than once", name)
				}
				found = &files[i]
			}
		}
		if found == nil {
			return nil, missingFile(name)
		}
		var err error
		found.data, err = read(found.path, found.info)
		return found.data, err
	}
}

// openZip checks every entry before any is unpacked. It never writes them to
// disk. Its errors give an entry's position, because its name could be anything.
func openZip(data []byte, limit int64) (opener, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	// ErrInsecurePath is optional in Go, so the names are checked below.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, reject("the zip file is damaged or cut off")
	}
	entries := map[string]*zip.File{}
	left := uint64(limit)
	tooLarge := reject("the zip file unpacks to more than %d MB", limit>>20)
	for i, f := range archive.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		switch {
		case strings.HasPrefix(name, "/") || strings.Contains(name, ":"):
			return nil, reject("entry %d in the zip file has an absolute path", i+1)
		case slices.Contains(strings.Split(name, "/"), ".."):
			return nil, reject("entry %d in the zip file has a path to a parent folder", i+1)
		case strings.Contains(name, "/"):
			return nil, reject("entry %d in the zip file is in a folder; OneRoster files must be at the top level", i+1)
		case !f.Mode().IsRegular():
			return nil, reject("entry %d in the zip file is not a plain file", i+1)
		case f.Flags&1 != 0:
			return nil, reject("the zip file is protected by a password, which is not supported")
		case f.UncompressedSize64 > left:
			return nil, tooLarge
		}
		left -= f.UncompressedSize64
		name = strings.ToLower(name)
		if entries[name] != nil {
			return nil, reject("entry %d in the zip file has the same name as an earlier one", i+1)
		}
		entries[name] = f
	}
	return func(name string) ([]byte, error) {
		f := entries[name]
		if f == nil {
			return nil, missingFile(name)
		}
		text, err := unpack(f)
		if err != nil {
			return nil, inFile(name, reject("it can't be unpacked; the zip file may be damaged"))
		}
		return text, nil
	}, nil
}

// unpack stops at the size that the zip gives, which openZip has checked. Zip
// readers fail if there is more.
func unpack(f *zip.File) (_ []byte, err error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, r.Close()) }()
	size := int64(f.UncompressedSize64) // openZip has limited it
	text, err := io.ReadAll(io.LimitReader(r, size+1))
	if err == nil && int64(len(text)) != size {
		err = errors.New("the size is wrong")
	}
	return text, err
}
