package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitForPrewarmCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s (status=%+v)", timeout, desc, snapshotPrewarmWatcherStatus())
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestPrewarmWatcherEnvOptInDefaultFalse(t *testing.T) {
	t.Setenv("BABEL_WATCH_PREWARM", "")
	if isWatchPrewarmEnabledByEnv() {
		t.Fatalf("expected BABEL_WATCH_PREWARM unset/empty to default false")
	}
	for _, falsy := range []string{"0", "false", "FALSE", "no", "off", "random"} {
		t.Setenv("BABEL_WATCH_PREWARM", falsy)
		if isWatchPrewarmEnabledByEnv() {
			t.Fatalf("expected BABEL_WATCH_PREWARM=%q to be false", falsy)
		}
	}
	for _, truthy := range []string{"1", "true", "TRUE", "yes", "on", "  1  "} {
		t.Setenv("BABEL_WATCH_PREWARM", truthy)
		if !isWatchPrewarmEnabledByEnv() {
			t.Fatalf("expected BABEL_WATCH_PREWARM=%q to be true", truthy)
		}
	}
}

func TestPrewarmWatcherInitialAndDebouncedEditPopulatesDiskCache(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	wsDir := t.TempDir()
	agentsPath := filepath.Join(wsDir, "AGENTS.md")
	v1Text := "# Workspace Rules v1\n" + strings.Repeat("Always verify callers via `read_file` before editing code and NEVER run `git push --force`.\n", 6)
	if err := os.WriteFile(agentsPath, []byte(v1Text), 0644); err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		userMsg := ""
		if len(body.Messages) > 1 {
			userMsg = body.Messages[1].Content
		}
		switch {
		case strings.Contains(userMsg, "Workspace Rules v4"):
			writeModelContent(w, "Rules v4: inspect callers via `read_file`; NEVER `git push --force`; verify with `go test -race`")
		case strings.Contains(userMsg, "Workspace Rules v1"):
			writeModelContent(w, "Rules v1: inspect callers via `read_file`; NEVER `git push --force`")
		default:
			writeModelContent(w, "Rules generic: inspect callers via `read_file`; NEVER `git push --force`")
		}
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:          "main",
				APIKey:        "k-watcher-test",
				BaseURL:       srv.URL,
				Model:         "mock-compiler",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	stop := startWorkspacePrewarmWatcherWithDebounce(context.Background(), wsDir, "main", 30*time.Millisecond, 140*time.Millisecond)
	t.Cleanup(stop)

	// 1. Initial prewarm populates diskCache and flushes to disk.
	waitForPrewarmCondition(t, 5*time.Second, "initial prewarm run", func() bool {
		st := snapshotPrewarmWatcherStatus()
		return st.Enabled && st.RunsTotal >= 1 && st.LastRunAt != ""
	})

	st := snapshotPrewarmWatcherStatus()
	if st.LastError != "" {
		t.Fatalf("unexpected watcher error after initial pass: %q", st.LastError)
	}
	if len(st.WatchedFiles) != 1 || st.WatchedFiles[0] != "AGENTS.md" {
		t.Fatalf("expected WatchedFiles=[AGENTS.md], got %v", st.WatchedFiles)
	}
	if llmCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 LLM call for initial prewarm, got %d", llmCalls.Load())
	}

	cfg := loadConfig()
	prof, err := resolveCompileProfile(cfg, CompileReq{Profile: "main"})
	if err != nil {
		t.Fatal(err)
	}
	reqV1 := CompileReq{
		Profile:               prof.Name,
		Text:                  v1Text,
		Domains:               []string{"auto"},
		Strategy:              "deep",
		ParallelChunks:        true,
		AutoRepairLiterals:    true,
		SkipAuditIfNotShorter: true,
	}
	if hit, compiled := lookupPrewarmCacheEntry(reqV1, prof); !hit || !strings.Contains(compiled, "Rules v1") {
		t.Fatalf("expected v1 in memory diskCache, hit=%v compiled=%q", hit, compiled)
	}

	// Verify cache was flushed to disk by clearing memory cache and reloading from disk.
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false
	cacheMutex.Unlock()
	initDiskCache()
	if hit, compiled := lookupPrewarmCacheEntry(reqV1, prof); !hit || !strings.Contains(compiled, "Rules v1") {
		t.Fatalf("expected v1 persisted to disk cache file, hit=%v compiled=%q", hit, compiled)
	}

	// 2. Burst of 3 rapid edits to AGENTS.md must debounce into ONE single re-prewarm of v4.
	v2Text := "# Workspace Rules v2\n" + strings.Repeat("Always verify callers via `read_file` before editing code and NEVER run `git push --force`.\n", 7)
	v3Text := "# Workspace Rules v3\n" + strings.Repeat("Always verify callers via `read_file` before editing code and NEVER run `git push --force`.\n", 8)
	v4Text := "# Workspace Rules v4\n" + strings.Repeat("Always verify callers via `read_file` before editing code, verify with `go test -race`, and NEVER run `git push --force`.\n", 9)

	if err := os.WriteFile(agentsPath, []byte(v2Text), 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(45 * time.Millisecond)
	if err := os.WriteFile(agentsPath, []byte(v3Text), 0644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(45 * time.Millisecond)
	if err := os.WriteFile(agentsPath, []byte(v4Text), 0644); err != nil {
		t.Fatal(err)
	}

	waitForPrewarmCondition(t, 5*time.Second, "debounced edit prewarm run", func() bool {
		return snapshotPrewarmWatcherStatus().RunsTotal >= 2
	})

	// Wait a couple poll cycles to make sure no extra spurious re-prewarm fires.
	time.Sleep(150 * time.Millisecond)

	if gotCalls := llmCalls.Load(); gotCalls != 2 {
		t.Fatalf("expected burst of 3 edits to debounce into 1 re-prewarm (total 2 LLM calls), got %d", gotCalls)
	}
	reqV4 := reqV1
	reqV4.Text = v4Text
	if hit, compiled := lookupPrewarmCacheEntry(reqV4, prof); !hit || !strings.Contains(compiled, "Rules v4") {
		t.Fatalf("expected v4 in diskCache after debounced edit, hit=%v compiled=%q", hit, compiled)
	}

	// Calling stop() multiple times is safe and marks watcher disabled.
	stop()
	stop()
	if snapshotPrewarmWatcherStatus().Enabled {
		t.Fatalf("expected Enabled=false after stop()")
	}
}

func TestPrewarmWatcherRejectsSymlinksAndOversizedFiles(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "outside_secret.md")
	if err := os.WriteFile(outsideSecret, []byte("TOP_SECRET_OUTSIDE_WORKSPACE_CONTENT"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "copilot-instructions.md"), []byte("TOP_SECRET_SYMLINK_DIR_COPILOT"), 0644); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	// Symlink file pointing outside workspace.
	if err := os.Symlink(outsideSecret, filepath.Join(wsDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	// Symlink directory .github pointing outside workspace.
	if err := os.Symlink(outsideDir, filepath.Join(wsDir, ".github")); err != nil {
		t.Fatal(err)
	}
	// Oversized GEMINI.md (> 512 KiB).
	if err := os.WriteFile(filepath.Join(wsDir, "GEMINI.md"), bytes.Repeat([]byte("x"), prewarmMaxFileBytes+1024), 0644); err != nil {
		t.Fatal(err)
	}
	// One valid regular AGENTS.md.
	validAgents := "# Valid Workspace Rules\n" + strings.Repeat("Inspect existing callers and run `go test ./...` before committing.\n", 6)
	agentsPath := filepath.Join(wsDir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte(validAgents), 0644); err != nil {
		t.Fatal(err)
	}

	var llmCalls atomic.Int32
	var leakedSecret atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 1 && strings.Contains(body.Messages[1].Content, "TOP_SECRET") {
			leakedSecret.Store(true)
		}
		writeModelContent(w, "Valid Rules: inspect callers; run `go test ./...`")
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k-sym", BaseURL: srv.URL, Model: "mock-compiler", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	stop := startWorkspacePrewarmWatcherWithDebounce(context.Background(), wsDir, "main", 30*time.Millisecond, 80*time.Millisecond)
	t.Cleanup(stop)

	waitForPrewarmCondition(t, 5*time.Second, "valid AGENTS.md prewarm", func() bool {
		return snapshotPrewarmWatcherStatus().RunsTotal >= 1
	})

	st := snapshotPrewarmWatcherStatus()
	if len(st.WatchedFiles) != 1 || st.WatchedFiles[0] != "AGENTS.md" {
		t.Fatalf("expected only regular AGENTS.md watched (symlinks & oversized rejected), got %v", st.WatchedFiles)
	}
	if llmCalls.Load() != 1 || leakedSecret.Load() {
		t.Fatalf("expected 1 LLM call and zero symlink secret reads, calls=%d leaked=%v", llmCalls.Load(), leakedSecret.Load())
	}

	// Replace AGENTS.md with a symlink at runtime: watcher must drop it without reading target.
	if err := os.Remove(agentsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, agentsPath); err != nil {
		t.Fatal(err)
	}
	waitForPrewarmCondition(t, 3*time.Second, "symlinked AGENTS.md removed from watched list", func() bool {
		return len(snapshotPrewarmWatcherStatus().WatchedFiles) == 0
	})
	time.Sleep(150 * time.Millisecond)

	if llmCalls.Load() != 1 || leakedSecret.Load() {
		t.Fatalf("watcher followed runtime symlink replacement! calls=%d leaked=%v", llmCalls.Load(), leakedSecret.Load())
	}
}

func TestPrewarmWatcherMissingAPIKeyAndLocalOnlySkipSilently(t *testing.T) {
	cases := []struct {
		name    string
		profile Profile
	}{
		{
			name: "empty_api_key",
			profile: Profile{
				Name:          "main",
				APIKey:        "",
				Model:         "mock-compiler",
				TokenEncoding: "o200k_base",
			},
		},
		{
			name: "unset_env_secret_ref",
			profile: Profile{
				Name:          "main",
				APIKey:        "env:BABEL_PREWARM_WATCHER_UNSET_KEY_TEST",
				Model:         "mock-compiler",
				TokenEncoding: "o200k_base",
			},
		},
		{
			name: "local_only_preset",
			profile: Profile{
				Name:           "main",
				APIKey:         "k-configured",
				Model:          "mock-compiler",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProxyState(t)
			isolateCompilerState(t)
			t.Setenv("BABEL_PREWARM_WATCHER_UNSET_KEY_TEST", "")

			var llmCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				llmCalls.Add(1)
				writeModelContent(w, "should never be called")
			}))
			defer srv.Close()

			prof := tc.profile
			prof.BaseURL = srv.URL
			if err := writeConfigFile(Config{
				ActiveProfile: "main",
				Profiles:      map[string]Profile{"main": prof},
			}); err != nil {
				t.Fatal(err)
			}

			wsDir := t.TempDir()
			agentsPath := filepath.Join(wsDir, "AGENTS.md")
			if err := os.WriteFile(agentsPath, []byte("# Rules\n"+strings.Repeat("Keep changes small and verified.\n", 6)), 0644); err != nil {
				t.Fatal(err)
			}

			stop := startWorkspacePrewarmWatcherWithDebounce(context.Background(), wsDir, "main", 30*time.Millisecond, 60*time.Millisecond)
			t.Cleanup(stop)

			time.Sleep(120 * time.Millisecond)
			// Also trigger a file edit and confirm skip remains silent.
			if err := os.WriteFile(agentsPath, []byte("# Rules v2\n"+strings.Repeat("Keep changes small and verified across packages.\n", 7)), 0644); err != nil {
				t.Fatal(err)
			}
			time.Sleep(180 * time.Millisecond)

			st := snapshotPrewarmWatcherStatus()
			if llmCalls.Load() != 0 {
				t.Fatalf("expected 0 LLM calls for %s, got %d", tc.name, llmCalls.Load())
			}
			if st.RunsTotal != 0 {
				t.Fatalf("expected RunsTotal=0 when skipped silently, got %d", st.RunsTotal)
			}
			if st.LastError != "" {
				t.Fatalf("expected empty LastError on silent skip, got %q", st.LastError)
			}
			if len(st.WatchedFiles) != 1 || st.WatchedFiles[0] != "AGENTS.md" {
				t.Fatalf("expected AGENTS.md still discovered in WatchedFiles, got %v", st.WatchedFiles)
			}
			stop()
		})
	}
}

func TestPrewarmWatcherStopCancelsInFlightAndNoGoroutineLeak(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	wsDir := t.TempDir()
	agentsPath := filepath.Join(wsDir, "AGENTS.md")
	if err := os.WriteFile(agentsPath, []byte("# In-Flight Cancel Test\n"+strings.Repeat("Verify graceful cancellation on server shutdown.\n", 6)), 0644); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	startedCh := make(chan struct{}, 1)
	canceledCh := make(chan struct{}, 1)
	releaseSrv := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Drain request body so net/http HTTP/1.1 server monitors TCP close and cancels r.Context().
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case startedCh <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case canceledCh <- struct{}{}:
			default:
			}
		case <-releaseSrv:
		}
	}))
	var closeRelease sync.Once
	release := func() { closeRelease.Do(func() { close(releaseSrv) }) }
	defer func() {
		release()
		srv.Close()
	}()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: "k-cancel", BaseURL: srv.URL, Model: "mock-compiler", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Exercise the exact exported lifecycle API signature.
	stop := startWorkspacePrewarmWatcher(context.Background(), wsDir, "main", 50*time.Millisecond)

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		stop()
		t.Fatalf("timed out waiting for initial in-flight prewarm compiler call")
	}

	// Capture active singleflight done channel so cleanup strictly happens-after
	// the canceled background flight goroutine releases compileFlight.mu.
	var flightDone chan struct{}
	compileFlight.mu.Lock()
	for _, call := range compileFlight.calls {
		flightDone = call.done
	}
	compileFlight.mu.Unlock()

	stopDone := make(chan struct{})
	go func() {
		stop()
		close(stopDone)
	}()

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("stop() blocked instead of cleanly cancelling in-flight prewarm")
	}

	select {
	case <-canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected in-flight compiler HTTP request context to be canceled on stop()")
	}
	if flightDone != nil {
		select {
		case <-flightDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected canceled singleflight goroutine to exit cleanly")
		}
	}

	st := snapshotPrewarmWatcherStatus()
	if st.Enabled {
		t.Fatalf("expected Enabled=false after stop()")
	}
	if st.LastError != "" {
		t.Fatalf("expected clean shutdown not to record cancellation error, got %q", st.LastError)
	}

	// Verify context cancellation also stops the watcher loop cleanly with zero leaked goroutines.
	emptyWS := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	stop2 := startWorkspacePrewarmWatcher(ctx, emptyWS, "main", 50*time.Millisecond)
	cancel()
	waitForPrewarmCondition(t, 2*time.Second, "context-canceled watcher disabled", func() bool {
		return !snapshotPrewarmWatcherStatus().Enabled
	})
	stop2()

	release()
	srv.Close()
	waitForPrewarmCondition(t, 2*time.Second, "goroutines returned to baseline", func() bool {
		runtime.GC()
		return runtime.NumGoroutine() <= baseGoroutines
	})
}

func TestPrewarmWatcherSingleConcurrentPassAndSecretRedaction(t *testing.T) {
	isolateProxyState(t)
	isolateCompilerState(t)

	wsDir := t.TempDir()
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		body := "# " + name + "\n" + strings.Repeat("Keep changes deterministic and preserve all required flags.\n", 6)
		if err := os.WriteFile(filepath.Join(wsDir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}

	const secretLeak = "sk-ant-api03-secretvalue1234567890ABCDEF"
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		http.Error(w, "upstream rejected token "+secretLeak, http.StatusBadGateway)
	}))
	defer srv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {Name: "main", APIKey: secretLeak, BaseURL: srv.URL, Model: "mock-compiler", TokenEncoding: "o200k_base"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	stop := startWorkspacePrewarmWatcherWithDebounce(context.Background(), wsDir, "main", 30*time.Millisecond, 60*time.Millisecond)
	t.Cleanup(stop)

	waitForPrewarmCondition(t, 5*time.Second, "failing pass recorded redacted error", func() bool {
		st := snapshotPrewarmWatcherStatus()
		return st.RunsTotal >= 1 && st.LastError != ""
	})

	st := snapshotPrewarmWatcherStatus()
	if maxInFlight.Load() > 1 {
		t.Fatalf("expected at most 1 concurrent prewarm compiler call, saw %d", maxInFlight.Load())
	}
	if strings.Contains(st.LastError, secretLeak) {
		t.Fatalf("LastError leaked raw API secret! got=%q", st.LastError)
	}
	stop()
}

func TestPrewarmWatcherRedTeamP1StartupRacePassthroughAndEphemeral(t *testing.T) {
	setupWorkspaceAndServer := func(t *testing.T) (wsDir string, llmCalls *atomic.Int32) {
		t.Helper()
		isolateProxyState(t)
		isolateCompilerState(t)
		resetProxySpeedVars(t)

		wsDir = t.TempDir()
		agentsPath := filepath.Join(wsDir, "AGENTS.md")
		body := "# Workspace Prompt\n" + strings.Repeat("Inspect existing callers and run `go test -race ./...` before committing.\n", 6)
		if err := os.WriteFile(agentsPath, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}

		calls := &atomic.Int32{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			writeModelContent(w, "Should never be invoked under ephemeral/local_only/passthrough")
		}))
		t.Cleanup(srv.Close)

		if err := writeConfigFile(Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main": {
					Name:           "main",
					APIKey:         "k-configured-balanced",
					BaseURL:        srv.URL,
					Model:          "mock-compiler",
					TokenEncoding:  "o200k_base",
					StrategyPreset: StrategyPresetBalanced,
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		origWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(wsDir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(origWD) })
		return wsDir, calls
	}

	t.Run("ephemeral_never_starts_prewarm_watcher", func(t *testing.T) {
		_, llmCalls := setupWorkspaceAndServer(t)
		t.Setenv("BABEL_WATCH_PREWARM", "1")

		_, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
			PreferredAddr: "127.0.0.1:0",
			Quiet:         true,
			Ephemeral:     true,
			WatchPrewarm:  true,
		})
		if err != nil {
			t.Fatalf("startEmbeddedProxyServer(ephemeral): %v", err)
		}
		defer shutdown()

		time.Sleep(150 * time.Millisecond)
		if st := snapshotPrewarmWatcherStatus(); st.Enabled {
			t.Fatalf("ephemeral server must NEVER start prewarm watcher, got %+v", st)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("ephemeral server fired %d surprise LLM prewarm calls", llmCalls.Load())
		}
	})

	t.Run("startup_local_only_preset_no_race_zero_llm_calls", func(t *testing.T) {
		_, llmCalls := setupWorkspaceAndServer(t)

		// Repeat multiple times to catch any startup goroutine race under -race.
		for iter := 0; iter < 5; iter++ {
			addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
				PreferredAddr:  "127.0.0.1:0",
				Quiet:          true,
				StrategyPreset: StrategyPresetLocalOnly,
				WatchPrewarm:   true,
			})
			if err != nil {
				t.Fatalf("iter %d startEmbeddedProxyServer(local_only): %v", iter, err)
			}
			time.Sleep(80 * time.Millisecond)

			resp, err := http.Get("http://" + addr + "/healthz")
			if err != nil {
				shutdown()
				t.Fatalf("GET /healthz: %v", err)
			}
			var hz map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&hz)
			resp.Body.Close()
			if hz["effective_preset"] != StrategyPresetLocalOnly {
				shutdown()
				t.Fatalf("iter %d expected effective_preset=local_only, got %v", iter, hz["effective_preset"])
			}
			shutdown()
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("startup --preset local_only --watch-prewarm raced and fired %d LLM calls", llmCalls.Load())
		}
	})

	t.Run("startup_passthrough_mode_skips_prewarm_silently", func(t *testing.T) {
		_, llmCalls := setupWorkspaceAndServer(t)

		addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
			PreferredAddr: "127.0.0.1:0",
			Quiet:         true,
			Passthrough:   true,
			WatchPrewarm:  true,
		})
		if err != nil {
			t.Fatalf("startEmbeddedProxyServer(passthrough): %v", err)
		}
		defer shutdown()

		time.Sleep(150 * time.Millisecond)
		resp, err := http.Get("http://" + addr + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz: %v", err)
		}
		var hz map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&hz)
		resp.Body.Close()
		if hz["proxy_mode"] != "passthrough" {
			t.Fatalf("expected proxy_mode=passthrough, got %v", hz["proxy_mode"])
		}
		if st := snapshotPrewarmWatcherStatus(); st.LastError != "" || st.RunsTotal != 0 {
			t.Fatalf("expected silent skip under passthrough mode, got %+v", st)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("passthrough mode fired %d surprise LLM prewarm calls", llmCalls.Load())
		}
	})
}
