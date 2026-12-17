//go:build !windows

package telemetry

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func openRegularLedgerFileReadOnly(path string) (*os.File, os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("ledger file must be a regular non-symlink file: %s", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, fmt.Errorf("ledger file must be a regular non-symlink file: %w", err)
		}
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("ledger file must be a regular non-symlink file: %s", path)
	}
	return f, finfo, nil
}
