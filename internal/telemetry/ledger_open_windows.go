//go:build windows

package telemetry

import (
	"fmt"
	"os"
)

func openRegularLedgerFileReadOnly(path string) (*os.File, os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("ledger file must be a regular non-symlink file: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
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
	linfo2, err := os.Lstat(path)
	if err != nil || linfo2.Mode()&os.ModeSymlink != 0 || !linfo2.Mode().IsRegular() || !os.SameFile(finfo, linfo2) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("ledger file must be a regular non-symlink file: %s", path)
	}
	return f, finfo, nil
}
