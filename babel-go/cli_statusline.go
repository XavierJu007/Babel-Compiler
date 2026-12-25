package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	statuslineProbeTimeout        = 120 * time.Millisecond
	statuslineStdinDrainLimit     = 64 * 1024
	statuslineStdinPipeMaxWait    = 5 * time.Millisecond
	statuslineMaxOfflineLedgerLen = 8 * 1024 * 1024
)

type statuslineOutput struct {
	Online            bool    `json:"online"`
	Source            string  `json:"source"` // "live_proxy" | "live_healthz" | "offline_ledger" | "offline"
	Range             string  `json:"range"`
	Mode              string  `json:"mode,omitempty"`
	Circuit           string  `json:"circuit,omitempty"`
	Requests          int64   `json:"requests"`
	OrigTokens        int64   `json:"orig_tokens"`
	SavedTokens       int64   `json:"saved_tokens"`
	SavingsRatePct    float64 `json:"savings_rate_pct"`
	NetSavedUSD       float64 `json:"net_saved_usd"`
	PricingConfigured bool    `json:"pricing_configured"`
	DryRunSavedTokens int64   `json:"dry_run_saved_tokens,omitempty"`
	DryRunRatePct     float64 `json:"dry_run_rate_pct,omitempty"`
	Text              string  `json:"text"`
}

// runStatuslineCLI executes `babel statusline` against standard stdio.
// It is designed to finish in <15ms and ALWAYS exits 0 so it never stalls Claude Code's status bar.
func runStatuslineCLI(args []string) int {
	return runCLIStatusline(args, os.Stdin, os.Stdout, os.Stderr)
}

// runCLIStatusline executes `babel statusline` with injectable stdio for main.go and tests.
// ALWAYS exits 0 with concise status output so Claude Code / shell prompt integrations never break.
func runCLIStatusline(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"format": true,
		"serve":  true,
		"range":  true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel statusline", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	formatFlag := fs.String("format", "claude", "claude | shell | json")
	serveFlag := fs.String("serve", "", "local loopback proxy address")
	rangeFlag := fs.String("range", "24h", "1h | 24h | 7d")

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: babel statusline [--format claude|shell|json] [--serve host:port] [--range 1h|24h|7d]")
			return 0
		}
		// Never return non-zero to Claude Code's status bar on malformed args.
		emitStatuslineOutput(stdout, "claude", statuslineOutput{
			Online: false,
			Source: "offline",
			Range:  "24h",
			Text:   "Babel · offline",
		})
		return 0
	}

	format := strings.ToLower(strings.TrimSpace(*formatFlag))
	switch format {
	case "", "claude":
		format = "claude"
	case "shell", "json":
	default:
		format = "claude"
	}

	rng := strings.ToLower(strings.TrimSpace(*rangeFlag))
	switch rng {
	case "1h", "24h", "7d":
	default:
		rng = "24h"
	}

	// Claude Code pipes session metadata JSON onto stdin for statusLine commands.
	// Drain up to 64 KiB safely without ever blocking interactive terminals or stalled pipes.
	if format == "claude" {
		drainStatuslineStdin(stdin)
	}

	rawAddr := firstNonEmpty(strings.TrimSpace(*serveFlag), strings.TrimSpace(os.Getenv("BABEL_SERVE_ADDR")), defaultWrapReuseAddr)
	host, port, addrErr := loopbackListenAddress(rawAddr)
	if addrErr != nil {
		out := statuslineOutput{
			Online: false,
			Source: "offline",
			Range:  rng,
		}
		out.Text = formatStatuslineText(out)
		emitStatuslineOutput(stdout, format, out)
		return 0
	}
	listenAddr := net.JoinHostPort(host, port)

	out := collectStatuslineSnapshot(listenAddr, rng)
	out.Text = formatStatuslineText(out)
	emitStatuslineOutput(stdout, format, out)
	return 0
}

func emitStatuslineOutput(w io.Writer, format string, out statuslineOutput) {
	if format == "json" {
		_ = writeCLIJSON(w, out)
		return
	}
	fmt.Fprintln(w, out.Text)
}

func drainStatuslineStdin(stdin io.Reader) {
	if stdin == nil || isTerminalReader(stdin) {
		return
	}
	f, isFile := stdin.(*os.File)
	if !isFile {
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, statuslineStdinDrainLimit))
		return
	}
	info, err := f.Stat()
	if err != nil {
		return
	}
	if info.Mode().IsRegular() {
		_, _ = io.Copy(io.Discard, io.LimitReader(f, statuslineStdinDrainLimit))
		return
	}
	if (info.Mode() & os.ModeNamedPipe) == 0 {
		return
	}
	// Bound pipe draining tightly so a pipe whose writer stays open can never stall statusline.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, io.LimitReader(f, statuslineStdinDrainLimit))
	}()
	timer := time.NewTimer(statuslineStdinPipeMaxWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func newStatuslineProbeHTTPClient(addr string, timeout time.Duration) (*http.Client, func()) {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if strings.EqualFold(host, "localhost") {
				host = "127.0.0.1"
			}
			ip, ok := parseOutboundIP(host)
			if !ok || !ip.IsLoopback() {
				return nil, fmt.Errorf("statusline probe allows loopback only")
			}
			dialer := &net.Dialer{Timeout: timeout}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		},
		DisableKeepAlives:     false,
		MaxIdleConns:          2,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       2 * time.Second,
		ExpectContinueTimeout: timeout,
	}
	client := &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: noRedirectCheck,
	}
	return client, transport.CloseIdleConnections
}

func collectStatuslineSnapshot(listenAddr, rng string) statuslineOutput {
	if liveOut, ok := probeLiveStatusline(listenAddr, rng); ok {
		return liveOut
	}
	return loadOfflineStatusline(rng)
}

func probeLiveStatusline(rawAddr, rng string) (statuslineOutput, bool) {
	dialAddr, boundAddr, err := localProbeAddress(rawAddr)
	if err != nil || !isLocalProbeAddr(dialAddr) {
		return statuslineOutput{}, false
	}
	// Fast-path check: local instance-proof file lookup avoids unnecessary dials when stopped.
	token, ok := readInstanceProofToken(dialAddr)
	if !ok && boundAddr != dialAddr {
		token, ok = readInstanceProofToken(boundAddr)
	}
	if !ok {
		return statuslineOutput{}, false
	}
	challenge, err := randomHexBytes(16)
	if err != nil {
		return statuslineOutput{}, false
	}

	client, closeIdle := newStatuslineProbeHTTPClient(dialAddr, statuslineProbeTimeout)
	defer closeIdle()

	// 1. Verify loopback instance HMAC proof via /healthz.
	hzReq, err := http.NewRequest(http.MethodGet, "http://"+dialAddr+"/healthz", nil)
	if err != nil {
		return statuslineOutput{}, false
	}
	hzReq.Header.Set("X-Babel-Instance-Challenge", challenge)
	hzResp, err := client.Do(hzReq)
	if err != nil {
		return statuslineOutput{}, false
	}
	hzBody, hzReadErr := io.ReadAll(io.LimitReader(hzResp.Body, 128*1024))
	_ = hzResp.Body.Close()
	if hzReadErr != nil || hzResp.StatusCode != http.StatusOK {
		return statuslineOutput{}, false
	}
	if hzResp.Header.Get("X-Babel-Service") != "babel-compiler" {
		return statuslineOutput{}, false
	}
	if !verifyInstanceHMAC(token, challenge, hzResp.Header.Get("X-Babel-Instance-Proof")) {
		return statuslineOutput{}, false
	}

	var hzDoc struct {
		Status     string `json:"status"`
		Version    string `json:"version"`
		ProxyMode  string `json:"proxy_mode"`
		ProxySpeed struct {
			DryRun    bool   `json:"dry_run"`
			ProxyMode string `json:"proxy_mode"`
		} `json:"proxy_speed"`
		Circuit struct {
			State string `json:"state"`
		} `json:"circuit"`
		LedgerROI *struct {
			Requests                  int64   `json:"requests"`
			ProxyFullOrigTokens       int64   `json:"proxy_full_orig_tokens"`
			AdoptedSavedTokens        int64   `json:"adopted_saved_tokens"`
			FullTrafficSavingsRatePct float64 `json:"full_traffic_savings_rate_pct"`
			NetSavedUSD               float64 `json:"net_saved_usd"`
			PricingConfigured         bool    `json:"pricing_configured"`
		} `json:"ledger_roi"`
	}
	if json.Unmarshal(hzBody, &hzDoc) != nil || hzDoc.Status != "ok" || strings.TrimSpace(hzDoc.Version) == "" {
		return statuslineOutput{}, false
	}

	mode := firstNonEmpty(strings.TrimSpace(hzDoc.ProxyMode), strings.TrimSpace(hzDoc.ProxySpeed.ProxyMode))
	if mode == "" && hzDoc.ProxySpeed.DryRun {
		mode = "dry_run"
	}
	circuit := strings.ToLower(strings.TrimSpace(hzDoc.Circuit.State))

	// 2. Query /api/ledger?range=<rng>&limit=1 on the same pooled loopback connection.
	ledURL := fmt.Sprintf("http://%s/api/ledger?range=%s&limit=1", dialAddr, rng)
	ledReq, err := http.NewRequest(http.MethodGet, ledURL, nil)
	if err == nil {
		if authTok := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN")); authTok != "" {
			ledReq.Header.Set("X-Babel-Auth-Token", authTok)
			ledReq.Header.Set("Authorization", "Bearer "+authTok)
		}
		if ledResp, lErr := client.Do(ledReq); lErr == nil {
			ledBody, readErr := io.ReadAll(io.LimitReader(ledResp.Body, 256*1024))
			_ = ledResp.Body.Close()
			if readErr == nil && ledResp.StatusCode == http.StatusOK {
				var doc struct {
					Range           string                           `json:"range"`
					Summary         telemetry.NetSavingsMetrics      `json:"summary"`
					ProxyActual     telemetry.ProxyActualMetrics     `json:"proxy_actual"`
					DryRunPotential telemetry.DryRunPotentialMetrics `json:"dry_run_potential"`
				}
				if json.Unmarshal(ledBody, &doc) == nil {
					ratePct := doc.ProxyActual.FullTrafficSavingsRatePct
					if ratePct == 0 && doc.ProxyActual.TotalOrigTokens > 0 && doc.ProxyActual.SavedTokens > 0 {
						ratePct = float64(doc.ProxyActual.SavedTokens) * 100.0 / float64(doc.ProxyActual.TotalOrigTokens)
					}
					return statuslineOutput{
						Online:            true,
						Source:            "live_proxy",
						Range:             firstNonEmpty(doc.Range, rng),
						Mode:              mode,
						Circuit:           circuit,
						Requests:          doc.ProxyActual.Requests,
						OrigTokens:        doc.ProxyActual.TotalOrigTokens,
						SavedTokens:       doc.ProxyActual.SavedTokens,
						SavingsRatePct:    telemetry.RoundPct(ratePct),
						NetSavedUSD:       doc.Summary.NetSavedUSD,
						PricingConfigured: doc.Summary.PricingConfigured,
						DryRunSavedTokens: doc.DryRunPotential.PotentialSavedTokens,
						DryRunRatePct:     telemetry.RoundPct(doc.DryRunPotential.PotentialSavingsRatePct),
					}, true
				}
			}
		}
	}

	// Graceful fallback if /api/ledger required BABEL_AUTH_TOKEN not set in statusline shell:
	// use verified /healthz ledger_roi summary when available.
	out := statuslineOutput{
		Online:  true,
		Source:  "live_healthz",
		Range:   rng,
		Mode:    mode,
		Circuit: circuit,
	}
	if hzDoc.LedgerROI != nil {
		out.Requests = hzDoc.LedgerROI.Requests
		out.OrigTokens = hzDoc.LedgerROI.ProxyFullOrigTokens
		out.SavedTokens = hzDoc.LedgerROI.AdoptedSavedTokens
		out.SavingsRatePct = telemetry.RoundPct(hzDoc.LedgerROI.FullTrafficSavingsRatePct)
		out.NetSavedUSD = hzDoc.LedgerROI.NetSavedUSD
		out.PricingConfigured = hzDoc.LedgerROI.PricingConfigured
	}
	return out, true
}

func loadOfflineStatusline(rng string) statuslineOutput {
	out := statuslineOutput{
		Online: false,
		Source: "offline",
		Range:  rng,
	}
	path := ledgerFilePath()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > statuslineMaxOfflineLedgerLen {
		return out
	}
	store := telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	if err := store.Load(path); err != nil {
		return out
	}
	rep, err := store.QueryReport(rng, time.Now())
	if err != nil {
		return out
	}
	if rep.ProxyActual.Requests == 0 && rep.ProxyActual.SavedTokens == 0 {
		return out
	}
	ratePct := rep.ProxyActual.FullTrafficSavingsRatePct
	if ratePct == 0 && rep.ProxyActual.TotalOrigTokens > 0 && rep.ProxyActual.SavedTokens > 0 {
		ratePct = float64(rep.ProxyActual.SavedTokens) * 100.0 / float64(rep.ProxyActual.TotalOrigTokens)
	}
	out.Source = "offline_ledger"
	out.Requests = rep.ProxyActual.Requests
	out.OrigTokens = rep.ProxyActual.TotalOrigTokens
	out.SavedTokens = rep.ProxyActual.SavedTokens
	out.SavingsRatePct = telemetry.RoundPct(ratePct)
	out.NetSavedUSD = rep.NetSavings.NetSavedUSD
	out.PricingConfigured = rep.NetSavings.PricingConfigured
	return out
}

func formatStatuslineText(out statuslineOutput) string {
	if !out.Online {
		if out.SavedTokens > 0 {
			parts := []string{
				"Babel",
				"offline",
				fmt.Sprintf("-%.1f%%", out.SavingsRatePct),
				formatCompactTokens(out.SavedTokens),
			}
			if usd := formatCompactUSD(out.NetSavedUSD, out.PricingConfigured); usd != "" {
				parts = append(parts, usd)
			}
			return strings.Join(parts, " · ")
		}
		return "Babel · offline"
	}

	if out.Circuit == "open" {
		return "Babel · circuit-open"
	}
	if out.Mode == "passthrough" && out.SavedTokens == 0 {
		return "Babel · passthrough"
	}
	if out.Mode == "dry_run" && out.SavedTokens == 0 && out.DryRunSavedTokens > 0 {
		return fmt.Sprintf("Babel · dry-run · -%.1f%% · %s", out.DryRunRatePct, formatCompactTokens(out.DryRunSavedTokens))
	}
	if out.SavedTokens > 0 {
		parts := []string{
			"Babel",
			fmt.Sprintf("-%.1f%%", out.SavingsRatePct),
			formatCompactTokens(out.SavedTokens),
		}
		if usd := formatCompactUSD(out.NetSavedUSD, out.PricingConfigured); usd != "" {
			parts = append(parts, usd)
		}
		return strings.Join(parts, " · ")
	}
	if out.Requests > 0 {
		return "Babel · 0.0% · 0 tok"
	}
	return "Babel · ready"
}

func formatCompactTokens(tokens int64) string {
	if tokens < 0 {
		tokens = 0
	}
	switch {
	case tokens >= 1_000_000:
		return fmt.Sprintf("%.1fM tok", float64(tokens)/1_000_000.0)
	case tokens >= 1_000:
		return fmt.Sprintf("%.1fk tok", float64(tokens)/1_000.0)
	default:
		return fmt.Sprintf("%d tok", tokens)
	}
}

func formatCompactUSD(usd float64, configured bool) string {
	if !configured || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return ""
	}
	abs := math.Abs(usd)
	if abs < 0.0005 {
		return ""
	}
	sign := ""
	if usd < 0 {
		sign = "-"
	}
	if abs < 0.01 {
		return fmt.Sprintf("%s$%.3f", sign, abs)
	}
	return fmt.Sprintf("%s$%.2f", sign, abs)
}
