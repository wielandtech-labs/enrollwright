// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package file

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// lockFile takes a lock that the operating system releases if the process dies.
func lockFile(path string) (io.Closer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, &os.PathError{Op: "lock", Path: path, Err: err}
	}
	return fileLock{f}, nil
}

type fileLock struct{ *os.File }

// Close unlocks first. Closing alone is not enough while this program starts another
// one, which has a copy of every open file for a moment.
func (l fileLock) Close() error {
	return errors.Join(syscall.Flock(int(l.Fd()), syscall.LOCK_UN), l.File.Close())
}
