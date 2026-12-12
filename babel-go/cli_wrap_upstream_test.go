package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestDeriveWrapUpstreams(t *testing.T) {
	noEnv := func(string) string { return "" }
	neverBabel := func(string) bool { return false }

	t.Run("unconfigured profile uses official anthropic/gemini defaults and omits openai", func(t *testing.T) {
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, noEnv, neverBabel)
		if got["anthropic"] != "https://api.anthropic.com" {
			t.Fatalf("anthropic=%q; want https://api.anthropic.com", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("gemini=%q; want https://generativelanguage.googleapis.com", got["gemini"])
		}
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected openai not to be derived when OPENAI_BASE_URL is empty, got %q", got["openai"])
		}
	})

	t.Run("inherits non-babel relay env vars", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "https://relay.example.com/v1",
			"ANTHROPIC_BASE_URL":     "https://claude-relay.example.com",
			"GOOGLE_GEMINI_BASE_URL": "https://gemini-relay.example.com",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if got["openai"] != env["OPENAI_BASE_URL"] || got["anthropic"] != env["ANTHROPIC_BASE_URL"] || got["gemini"] != env["GOOGLE_GEMINI_BASE_URL"] {
			t.Fatalf("expected env relays inherited, got %+v", got)
		}
	})

	t.Run("ignores env pointing back to babel and falls back to defaults", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "http://127.0.0.1:8080/v1",
			"ANTHROPIC_BASE_URL":     "http://127.0.0.1:8080",
			"GOOGLE_GEMINI_BASE_URL": "http://127.0.0.1:8080",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, func(string) bool { return true })
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected loopback babel OPENAI_BASE_URL to be ignored, got %q", got["openai"])
		}
		if got["anthropic"] != "https://api.anthropic.com" || got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected official defaults when env points to babel, got %+v", got)
		}
	})

	t.Run("skips all when profile sets UpstreamURL", func(t *testing.T) {
		env := map[string]string{"OPENAI_BASE_URL": "https://relay.example.com/v1"}
		got := deriveWrapUpstreams(Profile{UpstreamURL: "https://gateway.example.com"}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if len(got) != 0 {
			t.Fatalf("expected empty map when UpstreamURL is set, got %+v", got)
		}
	})

	t.Run("skips explicitly overridden protocol", func(t *testing.T) {
		explicit := map[string]bool{"anthropic": true}
		got := deriveWrapUpstreams(Profile{}, explicit, noEnv, neverBabel)
		if _, ok := got["anthropic"]; ok {
			t.Fatalf("expected explicit anthropic not to be derived, got %q", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected gemini still derived, got %+v", got)
		}
	})
}

func TestWrapLoopbackEnvURLAndStaleFallback(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	// Allocate two closed ephemeral ports to guarantee no listener is running.
	allocUnusedAddr := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr
	}

	deadDefaultAddr := allocUnusedAddr()
	oldDefault := defaultWrapReuseAddr
	defaultWrapReuseAddr = deadDefaultAddr
	t.Cleanup(func() { defaultWrapReuseAddr = oldDefault })

	deadTargetAddr := allocUnusedAddr()

	// Dead default Babel loopback URL -> treated as stale Babel and dropped.
	env := map[string]string{
		"OPENAI_BASE_URL":        "http://" + deadDefaultAddr + "/v1",
		"ANTHROPIC_BASE_URL":     "http://" + deadDefaultAddr,
		"GOOGLE_GEMINI_BASE_URL": "http://" + deadTargetAddr,
	}
	got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, func(raw string) bool {
		return isBabelWrapLoopbackEnvURL(raw, deadTargetAddr)
	})
	if _, ok := got["openai"]; ok {
		t.Fatalf("expected dead default Babel OPENAI_BASE_URL to be ignored, got %q", got["openai"])
	}
	if got["anthropic"] != "https://api.anthropic.com" {
		t.Fatalf("expected official anthropic default when stale Babel env set, got %q", got["anthropic"])
	}
	if got["gemini"] != "https://generativelanguage.googleapis.com" {
		t.Fatalf("expected official gemini default when stale target -serve env set, got %q", got["gemini"])
	}

	// Valid local relays on other ports (e.g. Ollama :11434 or httptest.Server) are preserved.
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer relaySrv.Close()

	relayEnv := map[string]string{
		"OPENAI_BASE_URL":    "http://127.0.0.1:11434/v1",
		"ANTHROPIC_BASE_URL": relaySrv.URL,
	}
	gotRelay := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return relayEnv[k] }, func(raw string) bool {
		return isBabelWrapLoopbackEnvURL(raw, deadTargetAddr)
	})
	if gotRelay["openai"] != "http://127.0.0.1:11434/v1" {
		t.Fatalf("expected Ollama local URL preserved, got %q", gotRelay["openai"])
	}
	if gotRelay["anthropic"] != relaySrv.URL {
		t.Fatalf("expected live httptest.Server local relay preserved, got %q", gotRelay["anthropic"])
	}

	// A live non-Babel upstream that happens to listen on defaultWrapReuseAddr is preserved.
	defaultWrapReuseAddr = relaySrv.Listener.Addr().String()
	if isBabelWrapLoopbackEnvURL(relaySrv.URL, "") {
		t.Fatalf("expected live non-Babel server on default port not to be treated as dead Babel proxy")
	}

	// A live Babel proxy on an ephemeral port is detected via instance proof and ignored.
	liveBabelAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()
	if !isBabelWrapLoopbackEnvURL("http://"+liveBabelAddr, "") {
		t.Fatalf("expected running Babel proxy %s to be detected", liveBabelAddr)
	}
}

func TestWrapLocalInterfaceIPProbeAndRemoteLANRejection(t *testing.T) {
	isolateProxyState(t)
	resetProxySpeedVars(t)

	var trapHits atomic.Int32
	trapProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer trapProxy.Close()
	t.Setenv("HTTP_PROXY", trapProxy.URL)
	t.Setenv("http_proxy", trapProxy.URL)

	var remoteLAN string
	for _, candidate := range []string{"10.254.254.254", "172.31.254.254", "192.168.254.254", "100.127.254.254"} {
		if ip := net.ParseIP(candidate); ip != nil && !isLocalInterfaceNetIP(ip) {
			remoteLAN = candidate
			break
		}
	}
	if remoteLAN == "" {
		t.Fatal("could not find unused private IP")
	}

	if _, _, ok := checkRunningBabelProxyWithToken(remoteLAN + ":18080"); ok {
		t.Fatalf("expected checkRunningBabelProxyWithToken(%s:18080) to reject remote LAN IP", remoteLAN)
	}
	if _, ok := fetchWrapProxyStatsVerified(remoteLAN+":18080", "dummy-token"); ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s:18080) to reject remote LAN IP", remoteLAN)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("remote LAN wrap probe hit HTTP_PROXY (%d hits)", trapHits.Load())
	}

	lanIPs := discoverLANIPv4s()
	if len(lanIPs) == 0 {
		t.Skip("no non-loopback local LAN interface IP available in this environment")
	}
	liveAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: net.JoinHostPort(lanIPs[0], "0"),
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer(%s:0): %v", lanIPs[0], err)
	}
	defer shutdown()

	gotAddr, gotToken, ok := checkRunningBabelProxyWithToken(liveAddr)
	if !ok || gotAddr != liveAddr || gotToken == "" {
		t.Fatalf("checkRunningBabelProxyWithToken(%s) = (%q, len=%d, %v); want match", liveAddr, gotAddr, len(gotToken), ok)
	}
	if _, ok := fetchWrapProxyStatsVerified(liveAddr, gotToken); !ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s) with valid token to succeed", liveAddr)
	}
	if _, ok := fetchWrapProxyStatsVerified(liveAddr, "tampered-token-000000000000000000"); ok {
		t.Fatalf("expected fetchWrapProxyStatsVerified(%s) with tampered token to fail", liveAddr)
	}
	if trapHits.Load() != 0 {
		t.Fatalf("local LAN wrap probe unexpectedly hit HTTP_PROXY (%d hits)", trapHits.Load())
	}
}

func envSliceToMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if eq := strings.IndexByte(entry, '='); eq > 0 {
			out[entry[:eq]] = entry[eq+1:]
		}
	}
	return out
}

func TestWrapBuildChildEnvNoProxy(t *testing.T) {
	proxyURL := "http://127.0.0.1:8080"

	t.Run("no HTTP_PROXY leaves NO_PROXY untouched", func(t *testing.T) {
		got := envSliceToMap(buildWrapChildEnv([]string{"PATH=/usr/bin"}, proxyURL))
		if _, exists := got["NO_PROXY"]; exists {
			t.Fatalf("unexpected NO_PROXY added without proxy env: %+v", got)
		}
		if _, exists := got["no_proxy"]; exists {
			t.Fatalf("unexpected no_proxy added without proxy env: %+v", got)
		}
		if got["OPENAI_BASE_URL"] != proxyURL+"/v1" || got["ANTHROPIC_BASE_URL"] != proxyURL {
			t.Fatalf("expected Babel base URLs set, got %+v", got)
		}
	})

	t.Run("HTTP_PROXY without NO_PROXY injects loopback bypass", func(t *testing.T) {
		got := envSliceToMap(buildWrapChildEnv([]string{"HTTP_PROXY=http://corp:3128"}, proxyURL))
		if got["NO_PROXY"] != "127.0.0.1,localhost" {
			t.Fatalf("NO_PROXY=%q; want 127.0.0.1,localhost", got["NO_PROXY"])
		}
		if runtime.GOOS != "windows" && got["no_proxy"] != "127.0.0.1,localhost" {
			t.Fatalf("no_proxy=%q; want 127.0.0.1,localhost", got["no_proxy"])
		}
	})

	t.Run("HTTPS_PROXY preserves existing NO_PROXY entries without duplicating loopback", func(t *testing.T) {
		got := envSliceToMap(buildWrapChildEnv([]string{
			"https_proxy=https://corp:8443",
			"NO_PROXY=10.0.0.0/8, localhost ,.corp.internal",
		}, proxyURL))
		want := "10.0.0.0/8,localhost,.corp.internal,127.0.0.1"
		if got["NO_PROXY"] != want {
			t.Fatalf("NO_PROXY=%q; want %q", got["NO_PROXY"], want)
		}
		if runtime.GOOS != "windows" && got["no_proxy"] != want {
			t.Fatalf("no_proxy=%q; want %q", got["no_proxy"], want)
		}
	})

	t.Run("wildcard NO_PROXY preserved as wildcard", func(t *testing.T) {
		got := envSliceToMap(buildWrapChildEnv([]string{
			"HTTP_PROXY=http://corp:3128",
			"NO_PROXY=*",
		}, proxyURL))
		if got["NO_PROXY"] != "*" {
			t.Fatalf("NO_PROXY=%q; want *", got["NO_PROXY"])
		}
	})

	t.Run("ALL_PROXY and all_proxy inject loopback NO_PROXY", func(t *testing.T) {
		for _, envKey := range []string{"ALL_PROXY", "all_proxy"} {
			got := envSliceToMap(buildWrapChildEnv([]string{envKey + "=socks5://corp:1080"}, proxyURL))
			if got["NO_PROXY"] != "127.0.0.1,localhost" {
				t.Fatalf("%s: NO_PROXY=%q; want 127.0.0.1,localhost", envKey, got["NO_PROXY"])
			}
			if runtime.GOOS != "windows" && got["no_proxy"] != "127.0.0.1,localhost" {
				t.Fatalf("%s: no_proxy=%q; want 127.0.0.1,localhost", envKey, got["no_proxy"])
			}
		}
	})

	t.Run("custom proxy hostnames ([::1], 127.0.0.2, LAN IP) appended without duplicating loopback", func(t *testing.T) {
		gotIPv6 := envSliceToMap(buildWrapChildEnv([]string{"ALL_PROXY=socks5://corp:1080"}, "http://[::1]:8080"))
		if gotIPv6["NO_PROXY"] != "127.0.0.1,localhost,::1" {
			t.Fatalf("IPv6 NO_PROXY=%q; want 127.0.0.1,localhost,::1", gotIPv6["NO_PROXY"])
		}

		gotBracketedExisting := envSliceToMap(buildWrapChildEnv([]string{
			"HTTP_PROXY=http://corp:3128",
			"NO_PROXY=[::1],10.0.0.0/8",
		}, "http://[::1]:8080"))
		if gotBracketedExisting["NO_PROXY"] != "[::1],10.0.0.0/8,127.0.0.1,localhost" {
			t.Fatalf("existing [::1] NO_PROXY=%q; want [::1],10.0.0.0/8,127.0.0.1,localhost", gotBracketedExisting["NO_PROXY"])
		}

		gotLoopback2 := envSliceToMap(buildWrapChildEnv([]string{"HTTP_PROXY=http://corp:3128"}, "http://127.0.0.2:8080"))
		if gotLoopback2["NO_PROXY"] != "127.0.0.1,localhost,127.0.0.2" {
			t.Fatalf("127.0.0.2 NO_PROXY=%q; want 127.0.0.1,localhost,127.0.0.2", gotLoopback2["NO_PROXY"])
		}

		gotLAN := envSliceToMap(buildWrapChildEnv([]string{
			"ALL_PROXY=socks5://corp:1080",
			"NO_PROXY=192.168.10.25",
		}, "http://192.168.10.25:18080"))
		if gotLAN["NO_PROXY"] != "192.168.10.25,127.0.0.1,localhost" {
			t.Fatalf("LAN NO_PROXY=%q; want 192.168.10.25,127.0.0.1,localhost", gotLAN["NO_PROXY"])
		}
	})
}

func TestWrapSignalChildHelper(t *testing.T) {
	if os.Getenv("BABEL_WRAP_SIGNAL_HELPER") != "1" {
		return
	}
	readyFile := os.Getenv("BABEL_WRAP_READY_FILE")
	logFile := os.Getenv("BABEL_WRAP_LOG_FILE")
	exitOnSIGINT := os.Getenv("BABEL_WRAP_EXIT_ON_SIGINT") == "1"

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	if err := os.WriteFile(readyFile, []byte("ready"), 0600); err != nil {
		os.Exit(2)
	}
	var got []string
	deadline := time.After(5 * time.Second)
	for len(got) < 2 {
		select {
		case sig := <-sigCh:
			switch sig {
			case os.Interrupt:
				got = append(got, "sigint")
			case syscall.SIGTERM:
				got = append(got, "sigterm")
			}
			_ = os.WriteFile(logFile, []byte(strings.Join(got, ",")), 0600)
			if sig == syscall.SIGTERM || (exitOnSIGINT && sig == os.Interrupt) {
				os.Exit(0)
			}
		case <-deadline:
			os.Exit(3)
		}
	}
}

func TestWrapSignalForwardingAndProxyCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal delivery test")
	}
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Setenv("HOME", t.TempDir())

	addr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	cleaned := false
	cleanup := func() {
		if !cleaned {
			cleaned = true
			shutdown()
		}
	}
	defer cleanup()

	proofPath, err := babelInstanceProofPath(addr)
	if err != nil {
		t.Fatalf("babelInstanceProofPath: %v", err)
	}
	if _, err := os.Stat(proofPath); err != nil {
		t.Fatalf("expected instance proof file %s during active proxy: %v", proofPath, err)
	}

	tmpDir := t.TempDir()
	readyFile := filepath.Join(tmpDir, "ready")
	logFile := filepath.Join(tmpDir, "signals.log")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestWrapSignalChildHelper$")
	child.Env = buildWrapChildEnv(append(os.Environ(),
		"BABEL_WRAP_SIGNAL_HELPER=1",
		"BABEL_WRAP_READY_FILE="+readyFile,
		"BABEL_WRAP_LOG_FILE="+logFile,
	), "http://"+addr)

	errCh := make(chan error, 1)
	go func() {
		errCh <- runWrappedChild(child)
	}()

	waitDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		t.Fatalf("child helper did not become ready in time: %v", err)
	}

	selfProc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("os.FindProcess: %v", err)
	}

	// Non-TTY SIGINT: Babel forwards SIGINT cleanly to the child while keeping the proxy alive.
	if err := selfProc.Signal(os.Interrupt); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}
	sigintDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(sigintDeadline) {
		if b, _ := os.ReadFile(logFile); strings.Contains(string(b), "sigint") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if b, _ := os.ReadFile(logFile); !strings.Contains(string(b), "sigint") {
		t.Fatalf("expected non-TTY child to receive forwarded SIGINT, log=%q", string(b))
	}
	if _, err := os.Stat(proofPath); err != nil {
		t.Fatalf("expected instance proof %s to remain alive after SIGINT: %v", proofPath, err)
	}

	// SIGTERM forwards to child, child exits 0, and deferred shutdown removes instance proof.
	if err := selfProc.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("runWrappedChild returned error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for wrapped child to exit after SIGTERM")
	}

	cleanup()
	if _, err := os.Stat(proofPath); !os.IsNotExist(err) {
		t.Fatalf("expected instance proof %s removed on shutdown, stat err=%v", proofPath, err)
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read signal log: %v", err)
	}
	if string(logBytes) != "sigint,sigterm" {
		t.Fatalf("expected sigint,sigterm forwarded to non-TTY child, got %q", string(logBytes))
	}
}

func TestWrapNonTTYAndSeparatePGIDSIGINTForwarding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signal delivery test")
	}

	if shouldForwardChildInterrupt(nil) {
		t.Fatalf("expected shouldForwardChildInterrupt(nil) to be false")
	}
	if !sharesTerminalForegroundPGID(100, 100, 100) {
		t.Fatalf("expected matching TTY/self/child pgid to share foreground group")
	}
	if sharesTerminalForegroundPGID(100, 100, 200) {
		t.Fatalf("expected separate child pgid not to share foreground group")
	}
	if sharesTerminalForegroundPGID(200, 100, 100) {
		t.Fatalf("expected backgrounded parent pgid not to share foreground group")
	}
	if sharesTerminalForegroundPGID(0, 100, 100) {
		t.Fatalf("expected non-TTY pgid=0 not to share foreground group")
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selfProc, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("os.FindProcess: %v", err)
	}

	for _, tc := range []struct {
		name     string
		setpgid  bool
		devNull  bool
	}{
		{name: "devnull_char_device_non_tty", devNull: true},
		{name: "separate_pgid_child", setpgid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			readyFile := filepath.Join(tmpDir, "ready")
			logFile := filepath.Join(tmpDir, "signals.log")

			child := exec.Command(exe, "-test.run=^TestWrapSignalChildHelper$")
			child.Env = append(os.Environ(),
				"BABEL_WRAP_SIGNAL_HELPER=1",
				"BABEL_WRAP_EXIT_ON_SIGINT=1",
				"BABEL_WRAP_READY_FILE="+readyFile,
				"BABEL_WRAP_LOG_FILE="+logFile,
			)
			if tc.devNull {
				devNull, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				defer devNull.Close()
				child.Stdin = devNull
			}
			if tc.setpgid {
				setNewProcessGroup(child)
			}

			errCh := make(chan error, 1)
			go func() {
				errCh <- runWrappedChild(child)
			}()

			waitDeadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(waitDeadline) {
				if _, err := os.Stat(readyFile); err == nil {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if _, err := os.Stat(readyFile); err != nil {
				t.Fatalf("child helper did not become ready in time: %v", err)
			}

			if err := selfProc.Signal(os.Interrupt); err != nil {
				t.Fatalf("send SIGINT: %v", err)
			}

			select {
			case runErr := <-errCh:
				if runErr != nil {
					t.Fatalf("runWrappedChild returned error: %v", runErr)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for wrapped child to exit on forwarded SIGINT")
			}

			logBytes, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatalf("read signal log: %v", err)
			}
			if string(logBytes) != "sigint" {
				t.Fatalf("expected sigint forwarded, got %q", string(logBytes))
			}
		})
	}
}
