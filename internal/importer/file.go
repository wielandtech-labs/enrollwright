// SPDX-License-Identifier: AGPL-3.0-or-later

package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// maxFileSize is far above any real export. 10,000 students take about 1 MB.
const maxFileSize = 256 << 20

// exportFile is one file of an export.
type exportFile struct {
	path string
	info os.FileInfo
	data []byte // nil until it is read
}

// finder looks for the export. It is called again until nothing changes.
type finder func() ([]exportFile, error)

// justFile always finds the same file.
func justFile(path string) finder {
	return func() ([]exportFile, error) {
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("check the export: %w", err)
		}
		return []exportFile{{path: path, info: info}}, nil
	}
}

// find returns the one file that the settings name. Choosing between several
// would be a guess.
func find(src config.Source) (string, error) {
	entries, err := os.ReadDir(src.Path)
	if err != nil {
		return "", fmt.Errorf("look for the export: %w", err)
	}
	var names []string
	for _, entry := range entries {
		// Windows ignores letter case in file names, so do that everywhere.
		match, err := path.Match(strings.ToLower(src.File), strings.ToLower(entry.Name()))
		if err != nil {
			return "", fmt.Errorf("look for the export: %w", err)
		}
		if match && entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	switch len(names) {
	case 0:
		return "", noExport("no file named %s in %s", src.File, src.Path)
	case 1:
		return filepath.Join(src.Path, names[0]), nil
	default:
		return "", reject("%d files are named %s in %s; leave only the one to import: %s",
			len(names), src.File, src.Path, strings.Join(names, ", "))
	}
}

// same reports whether a file looks untouched between two checks.
func same(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func sameFiles(a, b []exportFile) bool {
	return slices.EqualFunc(a, b, func(a, b exportFile) bool { return a.path == b.path && same(a.info, b.info) })
}

// maxWaits is how many settle periods to wait for an export that keeps changing.
const maxWaits = 10

// waitUntilSettled returns the export once it has not changed for the whole
// period. That includes a file being added or removed. The modified time alone
// proves nothing, because a copy can carry an old one.
func waitUntilSettled(ctx context.Context, look finder, period time.Duration) ([]exportFile, error) {
	last, err := look()
	if err != nil {
		return nil, err
	}
	started := time.Now()
	unchangedSince := started
	for time.Since(unchangedSince) < period {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(time.Second, period)):
		}
		now, err := look()
		if err != nil {
			return nil, err
		}
		if !sameFiles(last, now) {
			last, unchangedSince = now, time.Now()
			if time.Since(started) >= maxWaits*period {
				return nil, reject("the export was still changing after %s; try again later", maxWaits*period)
			}
		}
	}
	return last, nil
}

// read returns the whole file, if it is still as it was when it settled.
func read(name string, settled os.FileInfo) (_ []byte, err error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("read the export: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if settled.Size() > maxFileSize {
		return nil, reject("%s is larger than %d MB", filepath.Base(name), maxFileSize>>20)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the export: %w", err)
	}
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the export: %w", err)
	}
	current, err := os.Stat(name)
	if err != nil {
		return nil, fmt.Errorf("read the export: %w", err)
	}
	if !same(settled, opened) || !same(settled, current) || int64(len(data)) != settled.Size() {
		return nil, reject("%s changed while it was being read; try again later", filepath.Base(name))
	}
	return data, nil
}

// prepareArchive creates the archive folder. It runs before anything is saved,
// so that a wrong path is noticed first.
func prepareArchive(src config.Source) error {
	if src.AfterImport != config.AfterImportArchive {
		return nil
	}
	if err := os.MkdirAll(src.ArchivePath, 0o700); err != nil {
		return fmt.Errorf("create the archive folder: %w", err)
	}
	archive, err := os.Stat(src.ArchivePath)
	if err != nil {
		return fmt.Errorf("check the archive folder: %w", err)
	}
	incoming, err := os.Stat(src.Path)
	if err != nil {
		return fmt.Errorf("check the export folder: %w", err)
	}
	// The settings can name one folder in two ways, such as through a link.
	if os.SameFile(archive, incoming) {
		return errors.New("source.archive_path is the same folder as source.path, so archived files would be imported again")
	}
	return nil
}

// clearAway deletes or archives an export that has been imported. If a newer
// one has taken its place, that one stays.
func clearAway(src config.Source, files []exportFile, now time.Time) error {
	for _, f := range files {
		current, err := os.Stat(f.path)
		if err != nil {
			return err
		}
		if !same(f.info, current) {
			return fmt.Errorf("%s has changed since it was read, so it was left in place", filepath.Base(f.path))
		}
	}
	switch src.AfterImport {
	case config.AfterImportDelete:
	case config.AfterImportArchive:
		// Writing a copy works across disks, never replaces a file, and keeps
		// other users from reading it.
		for _, f := range files {
			data := f.data
			if data == nil {
				var err error
				if data, err = read(f.path, f.info); err != nil {
					return err
				}
			}
			if err := archive(src.ArchivePath, filepath.Base(f.path), data, now); err != nil {
				return err
			}
		}
	default:
		return errors.New("source.after_import is not set")
	}
	// The files that were read go last. If another can't be removed, the next
	// run still finds a whole export, skips it and tries again.
	for _, wasRead := range []bool{false, true} {
		for _, f := range files {
			if (f.data != nil) != wasRead {
				continue
			}
			if err := os.Remove(f.path); err != nil {
				return err
			}
		}
	}
	return nil
}

func archive(folder, name string, data []byte, now time.Time) (err error) {
	stamp := now.UTC().Format("20060102T150405.000Z")
	target := filepath.Join(folder, stamp+"-"+name)
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(target)) // not a whole copy
	}
	return nil
}

// Waiting describes the export that is in the folder now, or returns an empty text
// if there is none. The text changes whenever a file does. It is also there for an
// export that Run would reject, because someone has to hear about that.
func Waiting(src config.Source) (string, error) {
	var files []exportFile
	var err error
	if src.Type == config.SourceOneRoster {
		files, err = findOneRoster(src.Path)
	} else {
		var name string
		if name, err = find(src); err == nil {
			files, err = justFile(name)()
		}
	}
	if rejection, ok := errors.AsType[*Rejection](err); ok {
		if rejection.NoExport {
			return "", nil
		}
		return rejection.Error(), nil
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "%q %d %d\n", f.path, f.info.Size(), f.info.ModTime().UnixNano())
	}
	return b.String(), nil
}
