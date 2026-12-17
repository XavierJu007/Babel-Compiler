//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

func isOwnedByCurrentUser(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Getuid())
}

func setNewProcessGroup(cmd *exec.Cmd) {
	if cmd != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
}

func wrapExitCode(exitErr *exec.ExitError) int {
	if exitErr == nil {
		return 1
	}
	if exitErr.ProcessState != nil {
		if ws, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
	}
	return exitErr.ExitCode()
}

func stdinTerminalForegroundPGID(r any) (int, bool) {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return 0, false
	}
	sc, err := f.SyscallConn()
	if err != nil {
		return 0, false
	}
	var (
		fgPGID int32
		errno  syscall.Errno
	)
	if ctrlErr := sc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&fgPGID)))
	}); ctrlErr != nil || errno != 0 || fgPGID <= 0 {
		return 0, false
	}
	return int(fgPGID), true
}

// shouldForwardChildInterrupt reports whether babel wrap should forward os.Interrupt
// to child. Terminal Ctrl+C already signals the foreground process group; only skip
// forwarding when child.Stdin is a terminal sharing both babel's and child's pgid.
func shouldForwardChildInterrupt(child *exec.Cmd) bool {
	if child == nil || child.Process == nil {
		return false
	}
	ttyPGID, ok := stdinTerminalForegroundPGID(child.Stdin)
	if !ok {
		return true
	}
	selfPGID, err := syscall.Getpgid(0)
	if err != nil || selfPGID <= 0 {
		return true
	}
	childPGID, err := syscall.Getpgid(child.Process.Pid)
	if err != nil || childPGID <= 0 {
		if errors.Is(err, syscall.ESRCH) {
			return false
		}
		return true
	}
	return !sharesTerminalForegroundPGID(ttyPGID, selfPGID, childPGID)
}
