//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func openStateLockFile(lockPath string, create bool) (*os.File, error) {
	linfo, lerr := os.Lstat(lockPath)
	if lerr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s", errInvalidStateLockFile, lockPath)
		}
	} else if !os.IsNotExist(lerr) {
		return nil, lerr
	}
	flags := os.O_RDWR | syscall.O_NOFOLLOW
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(lockPath, flags, 0600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %v", errInvalidStateLockFile, err)
		}
		return nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !finfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s", errInvalidStateLockFile, lockPath)
	}
	return f, nil
}

func tryLockFileNonBlocking(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}
