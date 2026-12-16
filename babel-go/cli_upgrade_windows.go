//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	procUpgradeOpenProcess        = modKernel32.NewProc("OpenProcess")
	procUpgradeGetExitCodeProcess = modKernel32.NewProc("GetExitCodeProcess")
	procUpgradeCloseHandle        = modKernel32.NewProc("CloseHandle")
)

const (
	winProcessQueryLimitedInfo = 0x1000
	winStillActive             = 259
)

// replaceBinaryAtomic performs a transactional rename-aside swap on Windows so a
// running babel.exe can safely replace itself in place.
func replaceBinaryAtomic(targetPath string, newBinary []byte) error {
	return replaceBinaryTransactionalSwap(targetPath, newBinary)
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, _, err := procUpgradeOpenProcess.Call(uintptr(winProcessQueryLimitedInfo), 0, uintptr(pid))
	if h == 0 {
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer procUpgradeCloseHandle.Call(h)

	var exitCode uint32
	r1, _, _ := procUpgradeGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&exitCode)))
	if r1 == 0 {
		return false
	}
	return exitCode == winStillActive
}

func terminateProcessGraceful(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}
