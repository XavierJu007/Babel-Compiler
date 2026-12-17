package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeTestInstanceRecord(t *testing.T, homeDir, filename string, rec instanceProofRecord) string {
	t.Helper()
	dir := filepath.Join(homeDir, ".babel_runtime")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, filename)
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRegisterInstanceProofRecordsMetadata(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	origVer, origCommit := version, commit
	t.Cleanup(func() {
		version = origVer
		commit = origCommit
	})
	version = "v2.2.1"
	commit = "abcdef1234"

	addr := "127.0.0.1:49123"
	unregister := registerInstanceProof(addr)
	defer unregister()

	proofPath, err := babelInstanceProofPath(addr)
	if err != nil {
		t.Fatalf("babelInstanceProofPath: %v", err)
	}
	data, err := os.ReadFile(proofPath)
	if err != nil {
		t.Fatalf("read instance proof: %v", err)
	}
	var rec instanceProofRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("unmarshal instance proof: %v", err)
	}
	if rec.Addr != addr || rec.PID != os.Getpid() || len(rec.Token) < 32 {
		t.Fatalf("missing core fields: %+v", rec)
	}
	if rec.Version != "v2.2.1" || rec.Commit != "abcdef1234" || rec.Mode == "" || rec.StartedAt == "" || rec.Executable == "" {
		t.Fatalf("expected extended daemon metadata fields populated, got: %+v", rec)
	}
	if _, err := time.Parse(time.RFC3339, rec.StartedAt); err != nil {
		t.Fatalf("started_at not RFC3339: %q (%v)", rec.StartedAt, err)
	}
	if tok, ok := readInstanceProofToken(addr); !ok || tok != rec.Token {
		t.Fatalf("readInstanceProofToken compatibility broken: ok=%v", ok)
	}

	unregister()
	if _, err := os.Stat(proofPath); !os.IsNotExist(err) {
		t.Fatalf("expected unregister to remove proof file, err=%v", err)
	}
}

func TestDiscoverLiveDaemonsPrunesStaleAndDetectsDrift(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	origAlive := daemonProcessAliveFunc
	t.Cleanup(func() { daemonProcessAliveFunc = origAlive })

	stalePath := writeTestInstanceRecord(t, homeDir, "instance-stale.json", instanceProofRecord{
		Addr:      "127.0.0.1:18081",
		PID:       999001,
		Token:     strings.Repeat("1", 64),
		Version:   "v2.0.0",
		StartedAt: time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339),
	})
	writeTestInstanceRecord(t, homeDir, "instance-live-drift.json", instanceProofRecord{
		Addr:      "127.0.0.1:18082",
		PID:       999002,
		Token:     strings.Repeat("2", 64),
		Version:   "v2.1.0",
		Commit:    "1111aaa",
		Mode:      "dry_run",
		StartedAt: time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
	})
	// Wildcard duplicate for the same PID & token should deduplicate in favor of 127.0.0.1.
	tok3 := strings.Repeat("3", 64)
	started3 := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339)
	writeTestInstanceRecord(t, homeDir, "instance-lan-any.json", instanceProofRecord{
		Addr:      "0.0.0.0:18083",
		PID:       999003,
		Token:     tok3,
		Version:   "v2.3.0",
		Mode:      "active",
		StartedAt: started3,
	})
	writeTestInstanceRecord(t, homeDir, "instance-lan-loopback.json", instanceProofRecord{
		Addr:      "127.0.0.1:18083",
		PID:       999003,
		Token:     tok3,
		Version:   "v2.3.0",
		Mode:      "active",
		StartedAt: started3,
	})

	daemonProcessAliveFunc = func(pid int) bool {
		return pid == 999002 || pid == 999003
	}

	live := discoverLiveDaemons("v2.3.0")
	if _, err := os.Stat(stalePath); !os.IsNotExist(err) {
		t.Fatalf("expected stale dead-PID record to be pruned, stat err=%v", err)
	}
	if len(live) != 2 {
		t.Fatalf("expected 2 deduplicated live daemons, got %d: %+v", len(live), live)
	}
	if live[0].PID != 999002 || !live[0].VersionDrift || live[0].Mode != "dry_run" {
		t.Fatalf("expected first daemon PID 999002 with drift=true, got %+v", live[0])
	}
	if live[1].PID != 999003 || live[1].VersionDrift || live[1].Addr != "127.0.0.1:18083" {
		t.Fatalf("expected second daemon PID 999003 at 127.0.0.1:18083 with drift=false, got %+v", live[1])
	}

	// Dev CLI build must not mark drift.
	liveDev := discoverLiveDaemons("dev")
	for _, d := range liveDev {
		if d.VersionDrift {
			t.Fatalf("expected VersionDrift=false when currentVer=dev, got %+v", d)
		}
	}
}

func TestDaemonListAndStopCommands(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	origVer := version
	origAlive := daemonProcessAliveFunc
	origTerm := daemonTerminateFunc
	t.Cleanup(func() {
		version = origVer
		daemonProcessAliveFunc = origAlive
		daemonTerminateFunc = origTerm
	})
	version = "v2.3.0"

	// 1. Empty list prints helpful hint.
	var outBuf, errBuf bytes.Buffer
	if code := runDaemonCommand([]string{"list"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("empty daemon list code=%d", code)
	}
	if !strings.Contains(outBuf.String(), "babel serve") {
		t.Fatalf("expected babel serve hint when no daemons running, got:\n%s", outBuf.String())
	}

	// 2. Populate two simulated live daemons.
	aliveSet := map[int]bool{77701: true, 77702: true}
	daemonProcessAliveFunc = func(pid int) bool { return aliveSet[pid] }
	daemonTerminateFunc = func(pid int) error {
		aliveSet[pid] = false
		return nil
	}

	rec1 := writeTestInstanceRecord(t, homeDir, "instance-77701.json", instanceProofRecord{
		Addr:      "127.0.0.1:18091",
		PID:       77701,
		Token:     strings.Repeat("a", 64),
		Version:   "v2.2.0",
		Mode:      "active",
		StartedAt: time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
	})
	rec2 := writeTestInstanceRecord(t, homeDir, "instance-77702.json", instanceProofRecord{
		Addr:      "127.0.0.1:18092",
		PID:       77702,
		Token:     strings.Repeat("b", 64),
		Version:   "v2.3.0",
		Mode:      "passthrough",
		StartedAt: time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339),
	})

	// List JSON output.
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"--json"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("daemon --json failed: code=%d err=%s", code, errBuf.String())
	}
	var listDoc struct {
		Count   int                  `json:"count"`
		Daemons []daemonInstanceInfo `json:"daemons"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &listDoc); err != nil {
		t.Fatalf("decode daemon list JSON: %v (raw=%s)", err, outBuf.String())
	}
	if listDoc.Count != 2 || len(listDoc.Daemons) != 2 || !listDoc.Daemons[0].VersionDrift {
		t.Fatalf("unexpected daemon list JSON: %+v", listDoc)
	}

	// List human output includes drift badge.
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"list"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("daemon list human failed: code=%d", code)
	}
	if !strings.Contains(outBuf.String(), "[drift]") || !strings.Contains(outBuf.String(), "127.0.0.1:18091") {
		t.Fatalf("expected drift badge and addr in human table, got:\n%s", outBuf.String())
	}

	// Stop by PID cleanly stops and deletes record file.
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"stop", "77701", "--json"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("daemon stop 77701 failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if aliveSet[77701] || !aliveSet[77702] {
		t.Fatalf("expected only PID 77701 stopped, aliveSet=%v", aliveSet)
	}
	if _, err := os.Stat(rec1); !os.IsNotExist(err) {
		t.Fatalf("expected rec1 removed after stop, stat err=%v", err)
	}
	if _, err := os.Stat(rec2); err != nil {
		t.Fatalf("expected rec2 still present, stat err=%v", err)
	}

	// Stop remaining sole daemon with no target (non-TTY) stops it cleanly.
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"stop", "--json"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("daemon stop single failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if aliveSet[77702] {
		t.Fatalf("expected PID 77702 stopped")
	}
	if _, err := os.Stat(rec2); !os.IsNotExist(err) {
		t.Fatalf("expected rec2 removed after stop, stat err=%v", err)
	}

	// Interactive TTY picker selects daemon by index or "all".
	origInteractive := daemonIsInteractiveFunc
	t.Cleanup(func() { daemonIsInteractiveFunc = origInteractive })
	daemonIsInteractiveFunc = func(_ io.Reader) bool { return true }

	aliveSet[77703] = true
	aliveSet[77704] = true
	writeTestInstanceRecord(t, homeDir, "instance-77703.json", instanceProofRecord{
		Addr:      "127.0.0.1:18093",
		PID:       77703,
		Token:     strings.Repeat("c", 64),
		Version:   "v2.3.0",
		StartedAt: time.Now().UTC().Add(-3 * time.Minute).Format(time.RFC3339),
	})
	writeTestInstanceRecord(t, homeDir, "instance-77704.json", instanceProofRecord{
		Addr:      "127.0.0.1:18094",
		PID:       77704,
		Token:     strings.Repeat("d", 64),
		Version:   "v2.3.0",
		StartedAt: time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339),
	})

	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"stop"}, strings.NewReader("1\n"), &outBuf, &errBuf); code != 0 {
		t.Fatalf("interactive daemon stop choice 1 failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if aliveSet[77703] || !aliveSet[77704] {
		t.Fatalf("expected choice 1 to stop PID 77703 only, aliveSet=%v", aliveSet)
	}
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"stop"}, strings.NewReader("all\n"), &outBuf, &errBuf); code != 0 {
		t.Fatalf("interactive daemon stop all failed: code=%d out=%s err=%s", code, outBuf.String(), errBuf.String())
	}
	if aliveSet[77704] {
		t.Fatalf("expected choice all to stop remaining PID 77704")
	}
}

func TestStatusCommandOfflineAndLiveProxyJSON(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	homeDir := os.Getenv("HOME")
	t.Setenv("DO_NOT_TRACK", "1")
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	// Save a test config with an API key to ensure status never leaks it.
	cfgPath := filepath.Join(homeDir, ".babel_config.json")
	cfgData := `{
		"active_profile": "main",
		"profiles": {
			"main": {
				"name": "main",
				"strategy_preset": "balanced",
				"api_key": "sk-super-secret-do-not-leak",
				"model": "deepseek-chat",
				"base_url": "https://api.deepseek.com/chat/completions",
				"upstream_anthropic": "https://api.anthropic.com",
				"upstream_openai": "https://api.openai.com/v1"
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0600); err != nil {
		t.Fatal(err)
	}
	origWD, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(homeDir); err != nil {
		t.Fatal(err)
	}

	// 1. Offline status JSON.
	var outBuf, errBuf bytes.Buffer
	if code := runStatusCommand([]string{"-serve", "127.0.0.1:49991", "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("offline status --json failed: code=%d err=%s", code, errBuf.String())
	}
	if strings.Contains(outBuf.String(), "sk-super-secret") {
		t.Fatalf("status leaked API key!")
	}
	var offlineDoc struct {
		Running bool                 `json:"running"`
		Daemons []daemonInstanceInfo `json:"daemons"`
		Config  struct {
			ActiveProfile      string            `json:"active_profile"`
			Preset             string            `json:"preset"`
			CompilerConfigured bool              `json:"compiler_configured"`
			Upstreams          map[string]string `json:"upstreams"`
		} `json:"config"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &offlineDoc); err != nil {
		t.Fatalf("decode offline status JSON: %v (raw=%s)", err, outBuf.String())
	}
	if offlineDoc.Running || offlineDoc.Config.ActiveProfile != "main" || offlineDoc.Config.Preset != "balanced" || !offlineDoc.Config.CompilerConfigured {
		t.Fatalf("unexpected offline status: %+v", offlineDoc)
	}
	if offlineDoc.Config.Upstreams["anthropic"] != "https://api.anthropic.com" {
		t.Fatalf("unexpected upstreams in status: %+v", offlineDoc.Config.Upstreams)
	}

	// 2. Live embedded proxy status JSON + human output.
	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	outBuf.Reset()
	errBuf.Reset()
	if code := runStatusCommand([]string{"-serve", addr, "--json"}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("live status --json failed: code=%d err=%s", code, errBuf.String())
	}
	var liveDoc struct {
		Running bool                 `json:"running"`
		Daemons []daemonInstanceInfo `json:"daemons"`
		Health  *daemonHealthSummary `json:"health"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &liveDoc); err != nil {
		t.Fatalf("decode live status JSON: %v (raw=%s)", err, outBuf.String())
	}
	if !liveDoc.Running || liveDoc.Health == nil || liveDoc.Health.Status != "ok" {
		t.Fatalf("expected live running health=ok, got %+v", liveDoc)
	}
	if len(liveDoc.Daemons) != 1 || liveDoc.Daemons[0].Addr != addr || !liveDoc.Daemons[0].HealthVerified {
		t.Fatalf("expected live HMAC-verified daemon discovered at %s, got %+v", addr, liveDoc.Daemons)
	}

	// Human output smoke check.
	outBuf.Reset()
	errBuf.Reset()
	if code := runStatusCommand([]string{"-serve", addr}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("live status human failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), addr) || !strings.Contains(outBuf.String(), "Proxy running") {
		t.Fatalf("unexpected live human status:\n%s", outBuf.String())
	}
}

func TestDaemonListAndStatusSuggestStopAllForMultipleDriftedDaemons(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("DO_NOT_TRACK", "1")
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	origVer := version
	origAlive := daemonProcessAliveFunc
	t.Cleanup(func() {
		version = origVer
		daemonProcessAliveFunc = origAlive
	})
	version = "v2.3.1"
	aliveSet := map[int]bool{82001: true, 82002: true}
	daemonProcessAliveFunc = func(pid int) bool { return aliveSet[pid] }

	writeTestInstanceRecord(t, homeDir, "instance-82001.json", instanceProofRecord{
		Addr:      "127.0.0.1:18201",
		PID:       82001,
		Token:     strings.Repeat("a", 64),
		Version:   "v2.3.0",
		Mode:      "active",
		StartedAt: time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339),
	})
	rec2 := writeTestInstanceRecord(t, homeDir, "instance-82002.json", instanceProofRecord{
		Addr:      "127.0.0.1:18202",
		PID:       82002,
		Token:     strings.Repeat("b", 64),
		Version:   "v2.3.0",
		Mode:      "active",
		StartedAt: time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339),
	})

	// 1. With 2 daemons running, both `daemon list` and `status` suggest `babel daemon stop all && babel serve`.
	var outBuf, errBuf bytes.Buffer
	if code := runDaemonCommand([]string{"list"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("daemon list failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "babel daemon stop all && babel serve") {
		t.Fatalf("expected daemon list to suggest stop all for 2 daemons, got:\n%s", outBuf.String())
	}

	outBuf.Reset()
	errBuf.Reset()
	if code := runStatusCommand(nil, &outBuf, &errBuf); code != 0 {
		t.Fatalf("status failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "babel daemon stop all && babel serve") {
		t.Fatalf("expected status to suggest stop all for 2 daemons, got:\n%s", outBuf.String())
	}

	// 2. With 1 daemon remaining, both suggest `babel daemon stop && babel serve`.
	aliveSet[82002] = false
	_ = os.Remove(rec2)
	outBuf.Reset()
	errBuf.Reset()
	if code := runDaemonCommand([]string{"list"}, strings.NewReader(""), &outBuf, &errBuf); code != 0 {
		t.Fatalf("single daemon list failed: %d %s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "babel daemon stop && babel serve") {
		t.Fatalf("expected single-daemon list to suggest stop, got:\n%s", outBuf.String())
	}
}

func TestStatusWarnsOnUnregisteredProxyVersionDrift(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("DO_NOT_TRACK", "1")
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	origVer := version
	t.Cleanup(func() { version = origVer })
	version = "v2.3.0"

	srvVer := "v1.8.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Babel-Service", "babel-compiler")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":"ok","version":%q,"proxy_mode":"active","circuit":{"state":"CLOSED"}}`, srvVer)
	}))
	defer srv.Close()
	mockAddr := strings.TrimPrefix(srv.URL, "http://")

	// 1. Unregistered older proxy (len(daemons) == 0, health != nil) must emit drift warning.
	var outBuf, errBuf bytes.Buffer
	if code := runStatusCommand([]string{"-serve", mockAddr}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("status failed: code=%d err=%s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "v1.8.0") || !strings.Contains(outBuf.String(), "differs from CLI v2.3.0") {
		t.Fatalf("expected version-drift warning for unregistered v1.8.0 proxy, got:\n%s", outBuf.String())
	}

	// 2. Matching version must NOT emit drift warning.
	srvVer = "v2.3.0"
	outBuf.Reset()
	errBuf.Reset()
	if code := runStatusCommand([]string{"-serve", mockAddr}, &outBuf, &errBuf); code != 0 {
		t.Fatalf("status matching version failed: code=%d err=%s", code, errBuf.String())
	}
	if strings.Contains(outBuf.String(), "differs from CLI") {
		t.Fatalf("unexpected drift warning when unregistered proxy version matches CLI:\n%s", outBuf.String())
	}
}

func TestDaemonRefusesRecycledNonBabelPID(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	// Spawn a genuine unrelated OS child process to simulate OS PID recycling after a Babel crash.
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("ping", "-n", "30", "127.0.0.1")
	} else {
		cmd = exec.Command("sleep", "30")
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start unrelated child process: %v", err)
	}
	childPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if !isProcessAlive(childPID) {
		t.Fatalf("expected unrelated child process PID %d to be alive", childPID)
	}

	tok := strings.Repeat("e", 64)
	recLoopback := writeTestInstanceRecord(t, homeDir, "instance-recycled-loopback.json", instanceProofRecord{
		Addr:       "127.0.0.1:49881",
		PID:        childPID,
		Token:      tok,
		Version:    "v2.2.0",
		Executable: "/usr/local/bin/babel",
		StartedAt:  time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
	})
	recAny := writeTestInstanceRecord(t, homeDir, "instance-recycled-any.json", instanceProofRecord{
		Addr:       "0.0.0.0:49881",
		PID:        childPID,
		Token:      tok,
		Version:    "v2.2.0",
		Executable: "/usr/local/bin/babel",
		StartedAt:  time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339),
	})

	// 1. discoverLiveDaemons must NOT list the recycled PID and must prune all stale records for it.
	live := discoverLiveDaemons("v2.3.0")
	if len(live) != 0 {
		t.Fatalf("expected recycled non-Babel PID %d to be excluded, got %+v", childPID, live)
	}
	if _, err := os.Stat(recLoopback); !os.IsNotExist(err) {
		t.Fatalf("expected stale loopback record pruned, stat err=%v", err)
	}
	if _, err := os.Stat(recAny); !os.IsNotExist(err) {
		t.Fatalf("expected stale wildcard record pruned, stat err=%v", err)
	}
	if !isProcessAlive(childPID) {
		t.Fatalf("discoverLiveDaemons unexpectedly affected unrelated child PID %d", childPID)
	}

	// 2. `babel daemon stop <pid>` must refuse / report not found, prune stale record, and NEVER kill the unrelated process.
	recStop := writeTestInstanceRecord(t, homeDir, "instance-recycled-stop.json", instanceProofRecord{
		Addr:       "127.0.0.1:49882",
		PID:        childPID,
		Token:      strings.Repeat("f", 64),
		Version:    "v2.2.0",
		Executable: "/usr/local/bin/babel",
		StartedAt:  time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339),
	})
	var outBuf, errBuf bytes.Buffer
	_ = runDaemonCommand([]string{"stop", strconv.Itoa(childPID), "--json"}, strings.NewReader(""), &outBuf, &errBuf)
	if !isProcessAlive(childPID) {
		t.Fatalf("babel daemon stop killed unrelated PID %d!", childPID)
	}
	if _, err := os.Stat(recStop); !os.IsNotExist(err) {
		t.Fatalf("expected stale record pruned during daemon stop, stat err=%v", err)
	}

	// 3. Direct stopSingleDaemon defense-in-depth must refuse unverified non-Babel PID and prune record.
	recDirect := writeTestInstanceRecord(t, homeDir, "instance-recycled-direct.json", instanceProofRecord{
		Addr:       "127.0.0.1:49883",
		PID:        childPID,
		Token:      strings.Repeat("9", 64),
		Version:    "v2.2.0",
		Executable: "/usr/local/bin/babel",
	})
	err := stopSingleDaemon(daemonInstanceInfo{
		PID:            childPID,
		Addr:           "127.0.0.1:49883",
		Executable:     "/usr/local/bin/babel",
		Alive:          true,
		HealthVerified: false,
		RecordPath:     recDirect,
	})
	if err == nil {
		t.Fatalf("expected stopSingleDaemon to reject unverified non-Babel PID %d", childPID)
	}
	if !isProcessAlive(childPID) {
		t.Fatalf("stopSingleDaemon killed unrelated PID %d!", childPID)
	}
	if _, statErr := os.Stat(recDirect); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale record pruned by stopSingleDaemon, stat err=%v", statErr)
	}

	// 4. Unit checks for matchesBabelExecutable edge cases (upgraded deleted Linux exe, Windows .old swap, non-babel lookalikes).
	cases := []struct {
		actual   string
		expected string
		want     bool
	}{
		{"/usr/local/bin/babel", "/usr/local/bin/babel", true},
		{"/usr/local/bin/babel (deleted)", "/usr/local/bin/babel", true},
		{`C:\Users\dev\AppData\Local\Babel\babel.exe.old-deadbeef`, `C:\Users\dev\AppData\Local\Babel\babel.exe`, true},
		{"babel", "/opt/homebrew/bin/babel", true},
		{"/bin/sleep", "/usr/local/bin/babel", false},
		{"sleep", "/usr/local/bin/babel", false},
		{"/usr/local/bin/babel-node", "/usr/local/bin/babel", false},
		{"/tmp/custom-helper", "/tmp/custom-helper", true},
		{"", "/usr/local/bin/babel", false},
	}
	for _, tc := range cases {
		if got := matchesBabelExecutable(tc.actual, tc.expected); got != tc.want {
			t.Fatalf("matchesBabelExecutable(%q, %q) = %v, want %v", tc.actual, tc.expected, got, tc.want)
		}
	}
}

func TestWrapReusedProxyHintSanitizesDerivedUpstreamURL(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)
	homeDir := os.Getenv("HOME")
	t.Setenv("BABEL_CONFIG", filepath.Join(homeDir, ".babel_config.json"))
	setCLILocale("en")
	t.Cleanup(func() { setCLILocale("") })

	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		AutoOpen:      false,
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()

	t.Setenv("OPENAI_BASE_URL", "https://wrapuser:wrapsecretpass@openai-relay.example.com/v1?api_key=wrapquerysecret&tenant=acme")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")

	var childArgs []string
	if runtime.GOOS == "windows" {
		childArgs = []string{"-serve", addr, "--", "cmd", "/c", "exit", "0"}
	} else {
		childArgs = []string{"-serve", addr, "--", "sh", "-c", "true"}
	}
	var outBuf, errBuf bytes.Buffer
	code := runCLIWrap(childArgs, strings.NewReader(""), &outBuf, &errBuf)
	if code != 0 {
		t.Fatalf("runCLIWrap failed: code=%d stdout=%s stderr=%s", code, outBuf.String(), errBuf.String())
	}
	stderrText := errBuf.String()
	for _, secret := range []string{"wrapsecretpass", "wrapquerysecret"} {
		if strings.Contains(stderrText, secret) {
			t.Fatalf("wrap reused-proxy hint leaked secret %q:\n%s", secret, stderrText)
		}
	}
	if !strings.Contains(stderrText, "https://openai-relay.example.com/v1?tenant=acme") {
		t.Fatalf("expected sanitized derived OpenAI upstream URL in hint, got:\n%s", stderrText)
	}
}
