package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	prewarmWatcherDefaultPollInterval = 3 * time.Second
	prewarmWatcherDefaultDebounce     = 1500 * time.Millisecond
)

// PrewarmWatcherStatus reports the runtime status of the opt-in workspace
// auto-prewarm watcher for observability (/healthz and diagnostics).
type PrewarmWatcherStatus struct {
	Enabled      bool     `json:"enabled"`
	RootDir      string   `json:"root_dir,omitempty"`
	WatchedFiles []string `json:"watched_files,omitempty"`
	RunsTotal    int64    `json:"runs_total"`
	LastRunAt    string   `json:"last_run_at,omitempty"`
	LastError    string   `json:"last_error,omitempty"`
}

type prewarmFileFingerprint struct {
	modTimeUnixNano int64
	size            int64
}

var (
	prewarmWatcherLifecycleMu sync.Mutex
	prewarmWatcherMu          sync.RWMutex
	prewarmWatcherState       PrewarmWatcherStatus
	prewarmWatcherGen         uint64
	prewarmWatcherStopFn      func()
)

// isWatchPrewarmEnabledByEnv reports whether BABEL_WATCH_PREWARM explicitly
// opts in to the workspace auto-prewarm watcher. Defaults strictly to false.
func isWatchPrewarmEnabledByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BABEL_WATCH_PREWARM"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// snapshotPrewarmWatcherStatus returns a race-free copy of the current watcher status.
func snapshotPrewarmWatcherStatus() PrewarmWatcherStatus {
	prewarmWatcherMu.RLock()
	st := prewarmWatcherState
	if len(st.WatchedFiles) > 0 {
		cp := make([]string, len(st.WatchedFiles))
		copy(cp, st.WatchedFiles)
		st.WatchedFiles = cp
	} else {
		st.WatchedFiles = nil
	}
	prewarmWatcherMu.RUnlock()
	return st
}

// startWorkspacePrewarmWatcher launches the opt-in low-overhead polling watcher
// for standard workspace prompt files under rootDir. Callers MUST explicitly opt
// in (--watch-prewarm or BABEL_WATCH_PREWARM=1); this function is never started
// by default. The returned stop function is idempotent and waits until the
// background goroutine has fully exited.
func startWorkspacePrewarmWatcher(ctx context.Context, rootDir, profileName string, pollInterval time.Duration) (stop func()) {
	return startWorkspacePrewarmWatcherWithDebounce(ctx, rootDir, profileName, pollInterval, prewarmWatcherDefaultDebounce)
}

func startWorkspacePrewarmWatcherWithDebounce(ctx context.Context, rootDir, profileName string, pollInterval, debounce time.Duration) (stop func()) {
	prewarmWatcherLifecycleMu.Lock()
	defer prewarmWatcherLifecycleMu.Unlock()

	// Stop any previously active watcher instance before starting a new one so
	// restarts never leak goroutines or race on shared status.
	prewarmWatcherMu.Lock()
	prevStop := prewarmWatcherStopFn
	prewarmWatcherStopFn = nil
	prewarmWatcherMu.Unlock()
	if prevStop != nil {
		prevStop()
	}

	if ctx == nil {
		ctx = context.Background()
	}
	root := strings.TrimSpace(rootDir)
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			prewarmWatcherMu.Lock()
			prewarmWatcherGen++
			prewarmWatcherState = PrewarmWatcherStatus{
				Enabled:   false,
				LastError: redactSecrets(redactURLQuerySecret(err.Error())),
			}
			prewarmWatcherMu.Unlock()
			return func() {}
		}
		root = wd
	}
	root = filepath.Clean(root)
	if pollInterval <= 0 {
		pollInterval = prewarmWatcherDefaultPollInterval
	}
	if debounce <= 0 {
		debounce = prewarmWatcherDefaultDebounce
	}

	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	initialFiles, initialFP := scanWorkspacePrewarmFiles(root)
	profile := strings.TrimSpace(profileName)

	var stopOnce sync.Once
	var myGen uint64
	stopFn := func() {
		stopOnce.Do(func() {
			cancel()
			<-done
			prewarmWatcherMu.Lock()
			if prewarmWatcherGen == myGen {
				prewarmWatcherState.Enabled = false
				prewarmWatcherStopFn = nil
			}
			prewarmWatcherMu.Unlock()
		})
	}

	prewarmWatcherMu.Lock()
	prewarmWatcherGen++
	myGen = prewarmWatcherGen
	prewarmWatcherState = PrewarmWatcherStatus{
		Enabled:      true,
		RootDir:      root,
		WatchedFiles: clonePrewarmStringSlice(initialFiles),
	}
	prewarmWatcherStopFn = stopFn
	prewarmWatcherMu.Unlock()

	go runWorkspacePrewarmLoop(watchCtx, root, profile, pollInterval, debounce, myGen, initialFiles, initialFP, done)
	return stopFn
}

func runWorkspacePrewarmLoop(
	ctx context.Context,
	rootDir, profileName string,
	pollInterval, debounce time.Duration,
	gen uint64,
	initialFiles []string,
	initialFP map[string]prewarmFileFingerprint,
	done chan struct{},
) {
	defer func() {
		prewarmWatcherMu.Lock()
		if prewarmWatcherGen == gen {
			prewarmWatcherState.Enabled = false
			prewarmWatcherStopFn = nil
		}
		prewarmWatcherMu.Unlock()
		close(done)
	}()

	// Run initial prewarm immediately for already-present valid workspace prompt files.
	if len(initialFiles) > 0 && ctx.Err() == nil {
		runWorkspacePrewarmPass(ctx, rootDir, profileName, initialFiles, gen)
	}
	if ctx.Err() != nil {
		return
	}

	lastKnown := initialFP
	if lastKnown == nil {
		lastKnown = make(map[string]prewarmFileFingerprint)
	}
	pending := make(map[string]bool)

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceCh <-chan time.Time
	armDebounce := func() {
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(debounce)
			debounceCh = debounceTimer.C
			return
		}
		if !debounceTimer.Stop() {
			select {
			case <-debounceTimer.C:
			default:
			}
		}
		debounceTimer.Reset(debounce)
		debounceCh = debounceTimer.C
	}
	stopDebounce := func() {
		if debounceTimer != nil {
			if !debounceTimer.Stop() {
				select {
				case <-debounceTimer.C:
				default:
				}
			}
		}
		debounceCh = nil
	}
	defer stopDebounce()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			curFiles, curFP := scanWorkspacePrewarmFiles(rootDir)
			updatePrewarmWatcherFiles(gen, curFiles)

			changed := false
			for rel, fp := range curFP {
				prev, existed := lastKnown[rel]
				if !existed || prev != fp {
					pending[rel] = true
					changed = true
				}
			}
			for rel := range pending {
				if _, ok := curFP[rel]; !ok {
					delete(pending, rel)
				}
			}
			lastKnown = curFP

			if changed && len(pending) > 0 {
				armDebounce()
			} else if len(pending) == 0 && debounceCh != nil {
				stopDebounce()
			}
		case <-debounceCh:
			debounceCh = nil
			if len(pending) == 0 {
				continue
			}
			batch := make([]string, 0, len(pending))
			for rel := range pending {
				batch = append(batch, rel)
			}
			clear(pending)
			// Strictly serialized in this single watcher goroutine -> at most 1 concurrent pass.
			runWorkspacePrewarmPass(ctx, rootDir, profileName, batch, gen)
		}
	}
}

// scanWorkspacePrewarmFiles discovers standard workspace prompt files under rootDir,
// strictly reusing cli_prewarm.go's per-segment os.Lstat non-symlink check,
// workspace root containment, secret-file refusal, and 512 KiB size cap.
func scanWorkspacePrewarmFiles(rootDir string) ([]string, map[string]prewarmFileFingerprint) {
	files := make([]string, 0, len(prewarmDefaultWorkspaceFiles))
	fps := make(map[string]prewarmFileFingerprint, len(prewarmDefaultWorkspaceFiles))
	for _, rel := range prewarmDefaultWorkspaceFiles {
		_, info, err := verifyRegularFileNoSymlink(rootDir, rel, true)
		if err != nil {
			continue
		}
		files = append(files, rel)
		fps[rel] = prewarmFileFingerprint{
			modTimeUnixNano: info.ModTime().UnixNano(),
			size:            info.Size(),
		}
	}
	return files, fps
}

func hasUsablePrewarmCompilerKey(p Profile) bool {
	if !isCompilerConfigured(p) || !explicitAPIKey(p.APIKey) {
		return false
	}
	resolved, err := resolveAPIKeyValue(p.APIKey)
	return err == nil && strings.TrimSpace(resolved) != "" && !strings.Contains(resolved, "***")
}

func runWorkspacePrewarmPass(ctx context.Context, rootDir, profileName string, relPaths []string, gen uint64) {
	if ctx.Err() != nil || len(relPaths) == 0 {
		return
	}

	cfg := loadConfig()
	prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(profileName)})
	if profErr != nil {
		if ctx.Err() == nil {
			recordPrewarmWatcherRun(gen, false, redactSecrets(redactURLQuerySecret(profErr.Error())))
		}
		return
	}
	// Skip silently (zero error, zero secret logging, zero LLM calls) when no
	// usable compiler API key is configured or when local_only preset or
	// passthrough mode is active.
	if !hasUsablePrewarmCompilerKey(prof) {
		clearPrewarmWatcherError(gen)
		return
	}
	pol := snapshotProxyPolicy()
	if pol.ProxyMode == telemetry.ProxyModePassthrough || resolveActiveRuntimePreset(pol, prof) == StrategyPresetLocalOnly {
		clearPrewarmWatcherError(gen)
		return
	}

	ensureDomainsLoaded()

	sortedPaths := clonePrewarmStringSlice(relPaths)
	sort.Strings(sortedPaths)

	compileCtx := withModelCallPurpose(
		withModelCallOrigin(ctx, modelCallOriginLiveProxy, "", "watch-prewarm"),
		telemetry.PurposeProxyAsyncWarmup,
	)

	cacheDirty := false
	processed := 0
	var firstErr string

	for _, rel := range sortedPaths {
		if ctx.Err() != nil {
			return
		}
		resolvedPath, _, secErr := verifyRegularFileNoSymlink(rootDir, rel, true)
		if secErr != nil {
			continue
		}
		data, readErr := readBoundedRegularFile(resolvedPath, prewarmMaxFileBytes)
		if readErr != nil || !utf8.Valid(data) {
			continue
		}
		text := string(data)
		if strings.TrimSpace(text) == "" {
			continue
		}

		compileReq := CompileReq{
			Profile:               prof.Name,
			Text:                  text,
			Domains:               []string{"auto"},
			Strategy:              "deep",
			ParallelChunks:        true,
			AutoRepairLiterals:    true,
			SkipAuditIfNotShorter: true,
			Verify:                false,
		}

		out, err := doCompileContext(compileCtx, compileReq)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if firstErr == "" {
				firstErr = redactSecrets(redactURLQuerySecret(err.Error()))
			}
			continue
		}
		processed++
		if !out.CacheHit && strings.TrimSpace(out.Compiled) != "" {
			cacheDirty = true
		}
	}

	if cacheDirty {
		saveDiskCacheOnly()
	}
	if processed > 0 || firstErr != "" {
		recordPrewarmWatcherRun(gen, true, firstErr)
	}
}

func updatePrewarmWatcherFiles(gen uint64, files []string) {
	prewarmWatcherMu.Lock()
	if prewarmWatcherGen == gen {
		prewarmWatcherState.WatchedFiles = clonePrewarmStringSlice(files)
	}
	prewarmWatcherMu.Unlock()
}

func clearPrewarmWatcherError(gen uint64) {
	prewarmWatcherMu.Lock()
	if prewarmWatcherGen == gen {
		prewarmWatcherState.LastError = ""
	}
	prewarmWatcherMu.Unlock()
}

func recordPrewarmWatcherRun(gen uint64, countRun bool, errMsg string) {
	prewarmWatcherMu.Lock()
	if prewarmWatcherGen == gen {
		if countRun {
			prewarmWatcherState.RunsTotal++
			prewarmWatcherState.LastRunAt = time.Now().UTC().Format(time.RFC3339)
		}
		prewarmWatcherState.LastError = errMsg
	}
	prewarmWatcherMu.Unlock()
}

func clonePrewarmStringSlice(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	cp := make([]string, len(src))
	copy(cp, src)
	return cp
}
