//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// replaceBinaryAtomic writes newBinary to a temporary file in targetPath's directory,
// fsyncs it with 0755 permissions, and atomically renames it over targetPath.
func replaceBinaryAtomic(targetPath string, newBinary []byte) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".babel-upgrade-*")
	if err != nil {
		return fmt.Errorf("create staging file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(newBinary); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write staging binary: %w", err)
	}
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod staging binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync staging binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close staging binary: %w", err)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return fmt.Errorf("atomic rename over %s: %w", targetPath, err)
	}
	keepTmp = true

	if runtime.GOOS == "darwin" {
		_ = exec.Command("xattr", "-cr", targetPath).Run()
	}
	return nil
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isBabelProcess(pid int, expectedExec string) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "linux" {
		if target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
			return matchesBabelExecutable(target, expectedExec)
		} else if _, selfErr := os.Readlink("/proc/self/exe"); selfErr == nil {
			return false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output(); err == nil {
		if comm := strings.TrimSpace(string(out)); comm != "" {
			if matchesBabelExecutable(comm, expectedExec) {
				return true
			}
			if runtime.GOOS != "linux" || len(comm) < 15 {
				return false
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "args=").Output(); err == nil {
		if fields := strings.Fields(strings.TrimSpace(string(out))); len(fields) > 0 {
			return matchesBabelExecutable(fields[0], expectedExec)
		}
	}
	return false
}

func terminateProcessGraceful(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}
