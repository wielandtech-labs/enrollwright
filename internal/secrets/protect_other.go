// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !windows

package secrets

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// Files are protected by their permissions alone.
func protect(_ string, plain []byte) ([]byte, error)  { return plain, nil }
func unprotect(_ string, data []byte) ([]byte, error) { return data, nil }

func makeFolder(path string) error { return os.Mkdir(path, 0o700) }

// checkFolder refuses a folder where anyone could swap a secret for their own.
// The sticky bit prevents that, and Kubernetes sets it on mounted secrets.
func checkFolder(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	if info.Mode().Perm()&0o002 != 0 && info.Mode()&fs.ModeSticky == 0 {
		return fmt.Errorf("%w: every user can change the folder %s. Run: chmod 700 %q", ErrExposed, path, path)
	}
	return nil
}

func checkFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("can't tell who owns %s", f.Name())
	}
	if exposed(info.Mode().Perm(), stat.Uid) {
		return fmt.Errorf("%w: %s has mode %04o. Run: chmod 600 %q, and replace the credential if someone else could have read it",
			ErrExposed, f.Name(), info.Mode().Perm(), f.Name())
	}
	return nil
}

// exposed reports whether anyone but the owner can use a file. A group may read
// a file that belongs to root, which is how Kubernetes gives a mounted secret
// to a program that doesn't run as root.
func exposed(mode fs.FileMode, owner uint32) bool {
	if owner == 0 {
		return mode&0o037 != 0
	}
	return mode&0o077 != 0
}

func grantRead(string, string) error { return errWindowsOnly }
