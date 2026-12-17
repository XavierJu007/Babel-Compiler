//go:build windows

package main

import (
	"os"
	"os/exec"
)

func isOwnedByCurrentUser(info os.FileInfo) bool {
	return info != nil
}

func shouldForwardChildInterrupt(child *exec.Cmd) bool {
	return child != nil && child.Process != nil
}

func setNewProcessGroup(_ *exec.Cmd) {}

func wrapExitCode(exitErr *exec.ExitError) int {
	if exitErr == nil {
		return 1
	}
	return exitErr.ExitCode()
}
