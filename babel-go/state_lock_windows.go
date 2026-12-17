//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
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
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(lockPath, flags, 0600)
	if err != nil {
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
	linfo2, err := os.Lstat(lockPath)
	if err != nil || linfo2.Mode()&os.ModeSymlink != 0 || !linfo2.Mode().IsRegular() || !os.SameFile(finfo, linfo2) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s", errInvalidStateLockFile, lockPath)
	}
	return f, nil
}

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

const (
	winLockfileFailImmediately = 0x00000001
	winLockfileExclusiveLock   = 0x00000002
	// Lock a high byte offset outside the JSON metadata header so other processes
	// can still read owner PID/Addr metadata on Windows despite mandatory range locks.
	winStateLockByteOffset = 1 << 20
)

func tryLockFileNonBlocking(f *os.File) error {
	var ol syscall.Overlapped
	ol.Offset = winStateLockByteOffset
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		uintptr(winLockfileExclusiveLock|winLockfileFailImmediately),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

func unlockFile(f *os.File) error {
	var ol syscall.Overlapped
	ol.Offset = winStateLockByteOffset
	r1, _, err := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		return err
	}
	return nil
}
