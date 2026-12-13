package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

type usageRoleKey struct{}
type requestUsageKey struct{}

const (
	usageRoleCompiler  = "compiler"
	usageRoleValidator = "validator"
)

// requestUsageTracker accumulates exact per-request compiler/validator LLM token usage
// and stage execution signals across all blocks/chunks belonging to one request.
type requestUsageTracker struct {
	compilerIn   atomic.Int64
	compilerOut  atomic.Int64
	validatorIn  atomic.Int64
	validatorOut atomic.Int64
	usedLocal    atomic.Bool
	usedCache    atomic.Bool
	valRejected  atomic.Bool
	localSaved   atomic.Int64
}

func requestTrackerFromContext(ctx context.Context) *requestUsageTracker {
	if ctx == nil {
		return nil
	}
	tr, _ := ctx.Value(requestUsageKey{}).(*requestUsageTracker)
	return tr
}

func recordRequestLocalFast(ctx context.Context, saved int) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.usedLocal.Store(true)
		if saved > 0 {
			tr.localSaved.Add(int64(saved))
		}
	}
}

func recordRequestCacheHit(ctx context.Context) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.usedCache.Store(true)
	}
}

func recordRequestValRejected(ctx context.Context) {
	if tr := requestTrackerFromContext(ctx); tr != nil {
		tr.valRejected.Store(true)
	}
}

func withUsageRole(ctx context.Context, role string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, usageRoleKey{}, role)
}

func withRequestUsageTracker(ctx context.Context, tracker *requestUsageTracker) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if tracker == nil {
		return ctx
	}
	return context.WithValue(ctx, requestUsageKey{}, tracker)
}

func recordModelCallUsageContext(ctx context.Context, promptTok, completionTok int) {
	role := usageRoleCompiler
	if ctx != nil {
		if r, ok := ctx.Value(usageRoleKey{}).(string); ok && r != "" {
			role = r
		}
	}
	// Keep legacy aggregate counters inclusive of all Babel-side model calls (compile + validate)
	// while tracking validator calls/tokens separately for exact cost-waterfall attribution.
	recordCompilerUsage(promptTok, completionTok)
	if role == usageRoleValidator {
		proxyMetrics.validatorCallsTotal.Add(1)
		if promptTok > 0 {
			proxyMetrics.validatorPromptTokensTotal.Add(uint64(promptTok))
		}
		if completionTok > 0 {
			proxyMetrics.validatorCompletionTokensTotal.Add(uint64(completionTok))
		}
		if ctx != nil {
			if tr, ok := ctx.Value(requestUsageKey{}).(*requestUsageTracker); ok && tr != nil {
				if promptTok > 0 {
					tr.validatorIn.Add(int64(promptTok))
				}
				if completionTok > 0 {
					tr.validatorOut.Add(int64(completionTok))
				}
			}
		}
		return
	}
	if ctx != nil {
		if tr, ok := ctx.Value(requestUsageKey{}).(*requestUsageTracker); ok && tr != nil {
			if promptTok > 0 {
				tr.compilerIn.Add(int64(promptTok))
			}
			if completionTok > 0 {
				tr.compilerOut.Add(int64(completionTok))
			}
		}
	}
}

// Unified in-process telemetry bus, cost ledger, and dry-run lab singletons.
var (
	costLedger      = telemetry.NewMemoryLedgerStore(telemetry.DefaultMaxLedgerEntries)
	dryRunLab       = telemetry.NewDryRunLab()
	telemetryBus    = initTelemetryBus()
	ledgerPersistMu sync.Mutex
)

type savingsBucketSink struct{}

func (savingsBucketSink) OnRequestCompleted(evt telemetry.RequestCompleted) {
	savingsHistory.recordCompletedRequest(evt)
}

func (savingsBucketSink) OnCompileCompleted(evt telemetry.CompileCompleted) {
	savingsHistory.recordCompletedCompile(evt)
}

func initTelemetryBus() *telemetry.EventBus {
	bus := telemetry.NewEventBus()
	bus.Subscribe(costLedger)
	bus.Subscribe(dryRunLab)
	bus.Subscribe(savingsBucketSink{})
	return bus
}

func pricingSnapshotForProfile(p Profile) telemetry.PricingSnapshot {
	configured := p.ConsumerInputUSDPer1M > 0 || p.CompilerInputUSDPer1M > 0 || p.CompilerOutputUSDPer1M > 0
	return telemetry.PricingSnapshot{
		ConsumerInputUSDPer1M:  p.ConsumerInputUSDPer1M,
		CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
		CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
		CacheReadDiscount:      p.CacheReadDiscount,
		Configured:             configured,
	}
}

func isCompilerConfigured(p Profile) bool {
	if strings.TrimSpace(p.APIKey) == "" {
		return false
	}
	if isEnvSecretRef(p.APIKey) {
		_, err := resolveAPIKeyValue(p.APIKey)
		return err == nil
	}
	return true
}

func deriveCompilerStatus(p Profile) string {
	preset := normalizeStrategyPreset(p.StrategyPreset)
	if !isCompilerConfigured(p) {
		if snapshotProxyPolicy().LocalFastPath || preset == "local_only" {
			return "local_only"
		}
		return "unconfigured"
	}
	if preset == "local_only" {
		return "local_only"
	}
	if compilerCB.IsOpen() {
		return "circuit_open"
	}
	return "ready"
}

func buildUpstreamProfileView(p Profile, effUpstream string) UpstreamProfile {
	uc := protocol.UpstreamConfig{
		OpenAI:    strings.TrimSpace(p.UpstreamOpenAI),
		Anthropic: strings.TrimSpace(p.UpstreamAnthropic),
		Gemini:    strings.TrimSpace(p.UpstreamGemini),
		Fallback:  strings.TrimSpace(effUpstream),
	}
	configured := uc.ConfiguredProtocols()
	if configured == nil {
		configured = []string{}
	}
	return UpstreamProfile{
		OpenAIURL:             sanitizeURLCredentialsForDisplay(p.UpstreamOpenAI),
		AnthropicURL:          sanitizeURLCredentialsForDisplay(p.UpstreamAnthropic),
		GeminiURL:             sanitizeURLCredentialsForDisplay(p.UpstreamGemini),
		FallbackURL:           sanitizeURLCredentialsForDisplay(effUpstream),
		ConfiguredProtocols:   configured,
		ConsumerInputUSDPer1M: p.ConsumerInputUSDPer1M,
		CacheReadDiscount:     p.CacheReadDiscount,
	}
}

func buildCompilerProfileView(p Profile) CompilerProfile {
	return CompilerProfile{
		Name:                   p.Name,
		BaseURL:                sanitizeURLCredentialsForDisplay(p.BaseURL),
		Model:                  p.Model,
		Configured:             isCompilerConfigured(p),
		HasAPIKey:              p.APIKey != "",
		APIKeyMasked:           maskKey(p.APIKey),
		ValidationMode:         normalizeValidationMode(p.ValidationMode),
		ReaderProfile:          p.ReaderProfile,
		AuditProfile:           p.AuditProfile,
		FallbackProfile:        p.FallbackProfile,
		DisableThinking:        p.DisableThinking,
		ReasoningEffort:        p.ReasoningEffort,
		CompilerInputUSDPer1M:  p.CompilerInputUSDPer1M,
		CompilerOutputUSDPer1M: p.CompilerOutputUSDPer1M,
	}
}

func ledgerFilePath() string {
	const localFile = "babel.ledger.json"
	if _, err := os.Stat("babel.config.json"); err == nil {
		return localFile
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return localFile
	}
	return filepath.Join(home, ".babel_ledger.json")
}

func loadCostLedger() {
	ledgerPersistMu.Lock()
	defer ledgerPersistMu.Unlock()
	_ = costLedger.Load(ledgerFilePath())
}

func saveCostLedger() {
	ledgerPersistMu.Lock()
	defer ledgerPersistMu.Unlock()
	_ = costLedger.Save(ledgerFilePath())
}

func resetAllTelemetryState() {
	_ = costLedger.Reset()
	dryRunLab.Reset(time.Now())
	savingsHistory.reset()
}
