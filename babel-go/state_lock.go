package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var errInvalidStateLockFile = errors.New("state lock path is not a regular file")

type stateLockMetadata struct {
	PID        int    `json:"pid"`
	InstanceID string `json:"instance_id"`
	Addr       string `json:"addr"`
	AcquiredAt string `json:"acquired_at"`
}

type stateDirLock struct {
	canonPath string
	path      string
	file      *os.File
}

var (
	inProcessStateLocksMu sync.Mutex
	inProcessStateLocks   = make(map[string]stateLockMetadata)
)

func stateLockFilePath() string {
	return filepath.Join(filepath.Dir(ledgerFilePath()), ".babel_state.lock")
}

func canonicalStateLockPath(lockPath string) string {
	if abs, err := filepath.Abs(lockPath); err == nil && abs != "" {
		return abs
	}
	return lockPath
}

func readStateLockMetadata(lockPath string) stateLockMetadata {
	data, err := readBoundedRegularFile(lockPath, 8*1024)
	if err != nil {
		return stateLockMetadata{}
	}
	var meta stateLockMetadata
	if json.Unmarshal(data, &meta) != nil {
		return stateLockMetadata{}
	}
	return meta
}

func acquireStateDirLock(lockPath, instanceID, addr string) (*stateDirLock, stateLockMetadata, bool) {
	canon := canonicalStateLockPath(lockPath)
	meta := stateLockMetadata{
		PID:        os.Getpid(),
		InstanceID: instanceID,
		Addr:       addr,
		AcquiredAt: time.Now().UTC().Format(time.RFC3339),
	}

	inProcessStateLocksMu.Lock()
	defer inProcessStateLocksMu.Unlock()

	if existing, exists := inProcessStateLocks[canon]; exists {
		return nil, existing, false
	}

	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, stateLockMetadata{}, false
	}
	f, err := openStateLockFile(lockPath, true)
	if err != nil {
		return nil, stateLockMetadata{}, false
	}
	if err := tryLockFileNonBlocking(f); err != nil {
		_ = f.Close()
		owner := readStateLockMetadata(lockPath)
		return nil, owner, false
	}
	_ = f.Chmod(0600)
	if payload, err := json.Marshal(meta); err == nil {
		if _, sErr := f.Seek(0, 0); sErr == nil {
			_ = f.Truncate(0)
			_, _ = f.Write(payload)
		}
	}
	inProcessStateLocks[canon] = meta
	return &stateDirLock{canonPath: canon, path: lockPath, file: f}, meta, true
}

func (l *stateDirLock) Release() {
	if l == nil {
		return
	}
	inProcessStateLocksMu.Lock()
	delete(inProcessStateLocks, l.canonPath)
	if l.file != nil {
		_ = unlockFile(l.file)
		_ = l.file.Close()
		l.file = nil
	}
	inProcessStateLocksMu.Unlock()
}

func probeStateLockOwner(lockPath string) stateLockMetadata {
	canon := canonicalStateLockPath(lockPath)
	inProcessStateLocksMu.Lock()
	if owner, exists := inProcessStateLocks[canon]; exists {
		inProcessStateLocksMu.Unlock()
		return owner
	}
	inProcessStateLocksMu.Unlock()
	// Try probing non-blocking; only trust metadata if lock is actually held by an active owner.
	f, err := openStateLockFile(lockPath, false)
	if err != nil {
		if errors.Is(err, errInvalidStateLockFile) || os.IsNotExist(err) {
			return stateLockMetadata{}
		}
		return readStateLockMetadata(lockPath)
	}
	if tryLockFileNonBlocking(f) == nil {
		_ = unlockFile(f)
		_ = f.Close()
		return stateLockMetadata{}
	}
	_ = f.Close()
	owner := readStateLockMetadata(lockPath)
	if strings.TrimSpace(owner.InstanceID) == "" && owner.PID == 0 {
		return stateLockMetadata{}
	}
	return owner
}
