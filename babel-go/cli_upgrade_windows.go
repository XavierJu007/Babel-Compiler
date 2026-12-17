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
	procUpgradeOpenProcess                = modKernel32.NewProc("OpenProcess")
	procUpgradeGetExitCodeProcess         = modKernel32.NewProc("GetExitCodeProcess")
	procUpgradeCloseHandle                = modKernel32.NewProc("CloseHandle")
	procUpgradeQueryFullProcessImageNameW = modKernel32.NewProc("QueryFullProcessImageNameW")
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

func isBabelProcess(pid int, expectedExec string) bool {
	if pid <= 0 {
		return false
	}
	h, _, _ := procUpgradeOpenProcess.Call(uintptr(winProcessQueryLimitedInfo), 0, uintptr(pid))
	if h == 0 {
		return false
	}
	defer procUpgradeCloseHandle.Call(h)

	var exitCode uint32
	r1, _, _ := procUpgradeGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&exitCode)))
	if r1 == 0 || exitCode != winStillActive {
		return false
	}

	buf := make([]uint16, 4096)
	size := uint32(len(buf))
	r2, _, _ := procUpgradeQueryFullProcessImageNameW.Call(
		h,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r2 == 0 || size == 0 {
		return false
	}
	if int(size) > len(buf) {
		size = uint32(len(buf))
	}
	exePath := syscall.UTF16ToString(buf[:size])
	return matchesBabelExecutable(exePath, expectedExec)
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
