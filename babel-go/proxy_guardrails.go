package main

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	guardrailsConfigFileName      = "guardrails.json"
	guardrailsSchemaVersion       = "guardrails-v1"
	maxGuardrailsFileBytes        = 256 * 1024
	maxGuardrailsAPIRequestBytes  = 256 * 1024
	guardrailsStatRecheckTTL      = 250 * time.Millisecond
	guardrailMaxRecentAlerts      = 100
	guardrailBudgetAlertCooldown  = 60 * time.Second
	guardrailMaxLoopTrackerKeys   = 512
	guardrailMaxLoopTimestamps    = 32
	guardrailMaxScanBytes         = 64 * 1024
	guardrailMaxErrorExcerptBytes = 1024

	defaultLoopThreshold     = 4
	minLoopThreshold         = 2
	maxLoopThreshold         = 20
	defaultLoopWindowSeconds = 300
	minLoopWindowSeconds     = 30
	maxLoopWindowSeconds     = 3600

	maxHourlyBudgetUSD = 1_000_000
	maxDailyBudgetUSD  = 10_000_000

	defaultTierMaxPromptTokens = 1200
	minTierMaxPromptTokens     = 100
	maxTierMaxPromptTokens     = 16000
	maxTierFastModelRunes      = 128
	maxTierUpstreamURLBytes    = 2048

	guardAlertKindLoop         = "loop_detected"
	guardAlertKindHourlyBudget = "hourly_budget"
	guardAlertKindDailyBudget  = "daily_budget"

	guardSeverityWarn    = "warn"
	guardSeverityBlocked = "blocked"
)

// GuardrailConfig controls agent runaway-loop detection and USD spend guardrails.
type GuardrailConfig struct {
	LoopDetectionEnabled bool    `json:"loop_detection_enabled"`        // default true (warn-only!)
	LoopThreshold        int     `json:"loop_threshold,omitempty"`      // default 4 (range 2..20)
	LoopWindowSeconds    int     `json:"loop_window_seconds,omitempty"` // default 300 (range 30..3600)
	LoopHardStop         bool    `json:"loop_hard_stop,omitempty"`      // default false (opt-in HTTP 429)
	HourlyBudgetUSD      float64 `json:"hourly_budget_usd,omitempty"`   // 0 = unlimited
	DailyBudgetUSD       float64 `json:"daily_budget_usd,omitempty"`    // 0 = unlimited
	BudgetHardStop       bool    `json:"budget_hard_stop,omitempty"`    // default false (opt-in HTTP 429)
}

// TierRoutingConfig controls strictly opt-in complexity-aware fast-tier model routing.
type TierRoutingConfig struct {
	Enabled         bool   `json:"enabled"`                     // STRICTLY default false (opt-in!)
	FastModel       string `json:"fast_model,omitempty"`        // e.g. "claude-haiku-4-5" | "gpt-4o-mini" | "deepseek-chat"
	FastUpstreamURL string `json:"fast_upstream_url,omitempty"` // optional dedicated upstream URL (validated with validateOutboundURL!)
	MaxPromptTokens int    `json:"max_prompt_tokens,omitempty"` // default 1200 (range 100..16000)
	SkipIfToolsUsed bool   `json:"skip_if_tools_used"`          // default true (always serialized so explicit false round-trips cleanly)
}

// GuardrailAlert represents a single privacy-safe guardrail alert event (no raw prompts/secrets).
type GuardrailAlert struct {
	ID        string  `json:"id"`
	Timestamp string  `json:"timestamp"`
	Kind      string  `json:"kind"`     // "loop_detected" | "hourly_budget" | "daily_budget"
	Severity  string  `json:"severity"` // "warn" | "blocked"
	Protocol  string  `json:"protocol,omitempty"`
	Model     string  `json:"model,omitempty"`
	Detail    string  `json:"detail"`
	RepeatCnt int     `json:"repeat_count,omitempty"`
	SpendUSD  float64 `json:"spend_usd,omitempty"`
	LimitUSD  float64 `json:"limit_usd,omitempty"`
}

// GuardrailStatusResponse is the 1:1 JSON contract for GET/POST /api/guardrails and `babel guard status --json`.
type GuardrailStatusResponse struct {
	Guardrails     GuardrailConfig   `json:"guardrails"`
	TierRouting    TierRoutingConfig `json:"tier_routing"`
	HourlySpendUSD float64           `json:"hourly_spend_usd"`
	DailySpendUSD  float64           `json:"daily_spend_usd"`
	AlertsTotal    int64             `json:"alerts_total"`
	RecentAlerts   []GuardrailAlert  `json:"recent_alerts"`
}

// GuardrailDecision is returned by evaluateLoopGuard, evaluateBudgetGuard, and evaluateRequestGuardrails.
type GuardrailDecision struct {
	Triggered    bool
	AlertKind    string // "loop_detected" | "hourly_budget" | "daily_budget"
	AlertHeader  string // printable ASCII value for X-Babel-Guard-Alert
	LogAlert     string // compact summary for ProxyLog.GuardAlert
	HardBlock    bool   // true ONLY when opt-in LoopHardStop / BudgetHardStop is enabled
	BlockMessage string // clean error text for HTTP 429 JSON response
	RepeatCount  int
	SpendUSD     float64
	LimitUSD     float64
}

// GuardrailHealthSummary exposes compact guardrail telemetry for /healthz and tray/TUI indicators.
type GuardrailHealthSummary struct {
	GuardrailAlertsTotal int64           `json:"guardrail_alerts_total"`
	LatestGuardrailAlert *GuardrailAlert `json:"latest_guardrail_alert,omitempty"`
	HourlySpendUSD       float64         `json:"hourly_spend_usd"`
	DailySpendUSD        float64         `json:"daily_spend_usd"`
	TierRoutingEnabled   bool            `json:"tier_routing_enabled"`
}

// ==================== Patch & Persistence Wire Structs ====================

type guardrailConfigPatch struct {
	LoopDetectionEnabled *bool    `json:"loop_detection_enabled,omitempty"`
	LoopThreshold        *int     `json:"loop_threshold,omitempty"`
	LoopWindowSeconds    *int     `json:"loop_window_seconds,omitempty"`
	LoopHardStop         *bool    `json:"loop_hard_stop,omitempty"`
	HourlyBudgetUSD      *float64 `json:"hourly_budget_usd,omitempty"`
	DailyBudgetUSD       *float64 `json:"daily_budget_usd,omitempty"`
	BudgetHardStop       *bool    `json:"budget_hard_stop,omitempty"`
}

type tierRoutingConfigPatch struct {
	Enabled         *bool   `json:"enabled,omitempty"`
	FastModel       *string `json:"fast_model,omitempty"`
	FastUpstreamURL *string `json:"fast_upstream_url,omitempty"`
	MaxPromptTokens *int    `json:"max_prompt_tokens,omitempty"`
	SkipIfToolsUsed *bool   `json:"skip_if_tools_used,omitempty"`
}

type guardrailsAPIUpdateRequest struct {
	Action      string                  `json:"action,omitempty"` // "" | "reset_alerts" | "reset_all"
	Guardrails  *guardrailConfigPatch   `json:"guardrails,omitempty"`
	TierRouting *tierRoutingConfigPatch `json:"tier_routing,omitempty"`
}

// persistedGuardrailsDoc stores every boolean explicitly (without omitempty) so
// false values on default-true fields survive disk round-trips faithfully.
type persistedGuardrailsDoc struct {
	SchemaVersion string                  `json:"schema_version"`
	UpdatedAt     string                  `json:"updated_at"`
	Guardrails    persistedGuardrailCfg   `json:"guardrails"`
	TierRouting   persistedTierRoutingCfg `json:"tier_routing"`
}

type persistedGuardrailCfg struct {
	LoopDetectionEnabled bool    `json:"loop_detection_enabled"`
	LoopThreshold        int     `json:"loop_threshold"`
	LoopWindowSeconds    int     `json:"loop_window_seconds"`
	LoopHardStop         bool    `json:"loop_hard_stop"`
	HourlyBudgetUSD      float64 `json:"hourly_budget_usd"`
	DailyBudgetUSD       float64 `json:"daily_budget_usd"`
	BudgetHardStop       bool    `json:"budget_hard_stop"`
}

type persistedTierRoutingCfg struct {
	Enabled         bool   `json:"enabled"`
	FastModel       string `json:"fast_model"`
	FastUpstreamURL string `json:"fast_upstream_url"`
	MaxPromptTokens int    `json:"max_prompt_tokens"`
	SkipIfToolsUsed bool   `json:"skip_if_tools_used"`
}

// ==================== Defaults & Validation ====================

func defaultGuardrailConfig() GuardrailConfig {
	return GuardrailConfig{
		LoopDetectionEnabled: true,
		LoopThreshold:        defaultLoopThreshold,
		LoopWindowSeconds:    defaultLoopWindowSeconds,
		LoopHardStop:         false,
		HourlyBudgetUSD:      0,
		DailyBudgetUSD:       0,
		BudgetHardStop:       false,
	}
}

func defaultTierRoutingConfig() TierRoutingConfig {
	return TierRoutingConfig{
		Enabled:         false,
		FastModel:       "",
		FastUpstreamURL: "",
		MaxPromptTokens: defaultTierMaxPromptTokens,
		SkipIfToolsUsed: true,
	}
}

type guardrailValidationError struct {
	msg string
}

func (e guardrailValidationError) Error() string { return e.msg }

func newGuardrailValidationError(format string, args ...any) error {
	return guardrailValidationError{msg: fmt.Sprintf(format, args...)}
}

func validateAndNormalizeGuardrailConfig(in GuardrailConfig) (GuardrailConfig, error) {
	out := in
	if out.LoopThreshold == 0 {
		out.LoopThreshold = defaultLoopThreshold
	}
	if out.LoopThreshold < minLoopThreshold || out.LoopThreshold > maxLoopThreshold {
		return GuardrailConfig{}, newGuardrailValidationError("loop_threshold 须介于 %d 与 %d 之间", minLoopThreshold, maxLoopThreshold)
	}
	if out.LoopWindowSeconds == 0 {
		out.LoopWindowSeconds = defaultLoopWindowSeconds
	}
	if out.LoopWindowSeconds < minLoopWindowSeconds || out.LoopWindowSeconds > maxLoopWindowSeconds {
		return GuardrailConfig{}, newGuardrailValidationError("loop_window_seconds 须介于 %d 与 %d 之间", minLoopWindowSeconds, maxLoopWindowSeconds)
	}
	if math.IsNaN(out.HourlyBudgetUSD) || math.IsInf(out.HourlyBudgetUSD, 0) || out.HourlyBudgetUSD < 0 || out.HourlyBudgetUSD > maxHourlyBudgetUSD {
		return GuardrailConfig{}, newGuardrailValidationError("hourly_budget_usd 须为 0 至 %d 之间的有限非负数", maxHourlyBudgetUSD)
	}
	if math.IsNaN(out.DailyBudgetUSD) || math.IsInf(out.DailyBudgetUSD, 0) || out.DailyBudgetUSD < 0 || out.DailyBudgetUSD > maxDailyBudgetUSD {
		return GuardrailConfig{}, newGuardrailValidationError("daily_budget_usd 须为 0 至 %d 之间的有限非负数", maxDailyBudgetUSD)
	}
	out.HourlyBudgetUSD = telemetry.RoundUSD(out.HourlyBudgetUSD)
	out.DailyBudgetUSD = telemetry.RoundUSD(out.DailyBudgetUSD)
	return out, nil
}

func validateAndNormalizeTierRoutingConfig(in TierRoutingConfig) (TierRoutingConfig, error) {
	out := in
	out.FastModel = strings.TrimSpace(out.FastModel)
	out.FastUpstreamURL = strings.TrimSpace(out.FastUpstreamURL)

	if out.FastModel != "" {
		if containsControlChars(out.FastModel) {
			return TierRoutingConfig{}, newGuardrailValidationError("fast_model 包含非法控制字符")
		}
		if len([]rune(out.FastModel)) > maxTierFastModelRunes {
			return TierRoutingConfig{}, newGuardrailValidationError("fast_model 长度不能超过 %d 字符", maxTierFastModelRunes)
		}
	}
	if out.FastUpstreamURL != "" {
		if containsControlChars(out.FastUpstreamURL) || len(out.FastUpstreamURL) > maxTierUpstreamURLBytes {
			return TierRoutingConfig{}, newGuardrailValidationError("fast_upstream_url 包含非法字符或超过长度上限")
		}
		if err := validateOutboundURL(out.FastUpstreamURL); err != nil {
			return TierRoutingConfig{}, newGuardrailValidationError("fast_upstream_url 无效: %v", err)
		}
	}
	if out.MaxPromptTokens == 0 {
		out.MaxPromptTokens = defaultTierMaxPromptTokens
	}
	if out.MaxPromptTokens < minTierMaxPromptTokens || out.MaxPromptTokens > maxTierMaxPromptTokens {
		return TierRoutingConfig{}, newGuardrailValidationError("max_prompt_tokens 须介于 %d 与 %d 之间", minTierMaxPromptTokens, maxTierMaxPromptTokens)
	}
	return out, nil
}

func applyGuardrailConfigPatch(base GuardrailConfig, p *guardrailConfigPatch) (GuardrailConfig, error) {
	next := base
	if p != nil {
		if p.LoopDetectionEnabled != nil {
			next.LoopDetectionEnabled = *p.LoopDetectionEnabled
		}
		if p.LoopThreshold != nil {
			next.LoopThreshold = *p.LoopThreshold
		}
		if p.LoopWindowSeconds != nil {
			next.LoopWindowSeconds = *p.LoopWindowSeconds
		}
		if p.LoopHardStop != nil {
			next.LoopHardStop = *p.LoopHardStop
		}
		if p.HourlyBudgetUSD != nil {
			next.HourlyBudgetUSD = *p.HourlyBudgetUSD
		}
		if p.DailyBudgetUSD != nil {
			next.DailyBudgetUSD = *p.DailyBudgetUSD
		}
		if p.BudgetHardStop != nil {
			next.BudgetHardStop = *p.BudgetHardStop
		}
	}
	return validateAndNormalizeGuardrailConfig(next)
}

func applyTierRoutingConfigPatch(base TierRoutingConfig, p *tierRoutingConfigPatch) (TierRoutingConfig, error) {
	next := base
	if p != nil {
		if p.Enabled != nil {
			next.Enabled = *p.Enabled
		}
		if p.FastModel != nil {
			next.FastModel = *p.FastModel
		}
		if p.FastUpstreamURL != nil {
			next.FastUpstreamURL = *p.FastUpstreamURL
		}
		if p.MaxPromptTokens != nil {
			next.MaxPromptTokens = *p.MaxPromptTokens
		}
		if p.SkipIfToolsUsed != nil {
			next.SkipIfToolsUsed = *p.SkipIfToolsUsed
		}
	}
	return validateAndNormalizeTierRoutingConfig(next)
}

func sanitizeGuardrailConfigBestEffort(in GuardrailConfig) GuardrailConfig {
	out := in
	if out.LoopThreshold < minLoopThreshold || out.LoopThreshold > maxLoopThreshold {
		out.LoopThreshold = defaultLoopThreshold
	}
	if out.LoopWindowSeconds < minLoopWindowSeconds || out.LoopWindowSeconds > maxLoopWindowSeconds {
		out.LoopWindowSeconds = defaultLoopWindowSeconds
	}
	if math.IsNaN(out.HourlyBudgetUSD) || math.IsInf(out.HourlyBudgetUSD, 0) || out.HourlyBudgetUSD < 0 || out.HourlyBudgetUSD > maxHourlyBudgetUSD {
		out.HourlyBudgetUSD = 0
	}
	if math.IsNaN(out.DailyBudgetUSD) || math.IsInf(out.DailyBudgetUSD, 0) || out.DailyBudgetUSD < 0 || out.DailyBudgetUSD > maxDailyBudgetUSD {
		out.DailyBudgetUSD = 0
	}
	out.HourlyBudgetUSD = telemetry.RoundUSD(out.HourlyBudgetUSD)
	out.DailyBudgetUSD = telemetry.RoundUSD(out.DailyBudgetUSD)
	return out
}

func sanitizeTierRoutingConfigBestEffort(in TierRoutingConfig) TierRoutingConfig {
	out := in
	out.FastModel = strings.TrimSpace(out.FastModel)
	if containsControlChars(out.FastModel) || len([]rune(out.FastModel)) > maxTierFastModelRunes {
		out.FastModel = ""
	}
	out.FastUpstreamURL = strings.TrimSpace(out.FastUpstreamURL)
	if out.FastUpstreamURL != "" {
		if containsControlChars(out.FastUpstreamURL) || len(out.FastUpstreamURL) > maxTierUpstreamURLBytes || validateOutboundURL(out.FastUpstreamURL) != nil {
			out.FastUpstreamURL = ""
		}
	}
	if out.MaxPromptTokens < minTierMaxPromptTokens || out.MaxPromptTokens > maxTierMaxPromptTokens {
		out.MaxPromptTokens = defaultTierMaxPromptTokens
	}
	return out
}

// ==================== Atomic File Persistence (~/.babel_runtime/guardrails.json) ====================

func guardrailsConfigFilePath() string {
	dir, err := babelRuntimeDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, guardrailsConfigFileName)
}

func checkRuntimeDirNotSymlink(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink runtime dir: %s", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("runtime path is not a directory: %s", dir)
	}
	return nil
}

func loadGuardrailsConfigFile(path string) (GuardrailConfig, TierRoutingConfig, bool, error) {
	defG := defaultGuardrailConfig()
	defT := defaultTierRoutingConfig()
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return defG, defT, false, nil
	}
	if err := checkRuntimeDirNotSymlink(filepath.Dir(trimmed)); err != nil {
		return defG, defT, false, err
	}
	data, err := readBoundedRegularFile(trimmed, maxGuardrailsFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return defG, defT, false, nil
		}
		return defG, defT, false, err
	}
	clean, _ := stripUTF8BOMBytes(data)
	trimmedData := bytes.TrimSpace(clean)
	if len(trimmedData) == 0 {
		return defG, defT, true, nil
	}

	// Unmarshal via patch struct overlaid onto defaults so partial or older files
	// preserve defaults while explicit false values round-trip cleanly.
	var raw struct {
		Guardrails  *guardrailConfigPatch   `json:"guardrails"`
		TierRouting *tierRoutingConfigPatch `json:"tier_routing"`
	}
	if err := json.Unmarshal(trimmedData, &raw); err != nil {
		return defG, defT, true, fmt.Errorf("解析 guardrails 配置失败: %w", err)
	}
	g := defG
	if raw.Guardrails != nil {
		if raw.Guardrails.LoopDetectionEnabled != nil {
			g.LoopDetectionEnabled = *raw.Guardrails.LoopDetectionEnabled
		}
		if raw.Guardrails.LoopThreshold != nil {
			g.LoopThreshold = *raw.Guardrails.LoopThreshold
		}
		if raw.Guardrails.LoopWindowSeconds != nil {
			g.LoopWindowSeconds = *raw.Guardrails.LoopWindowSeconds
		}
		if raw.Guardrails.LoopHardStop != nil {
			g.LoopHardStop = *raw.Guardrails.LoopHardStop
		}
		if raw.Guardrails.HourlyBudgetUSD != nil {
			g.HourlyBudgetUSD = *raw.Guardrails.HourlyBudgetUSD
		}
		if raw.Guardrails.DailyBudgetUSD != nil {
			g.DailyBudgetUSD = *raw.Guardrails.DailyBudgetUSD
		}
		if raw.Guardrails.BudgetHardStop != nil {
			g.BudgetHardStop = *raw.Guardrails.BudgetHardStop
		}
	}
	t := defT
	if raw.TierRouting != nil {
		if raw.TierRouting.Enabled != nil {
			t.Enabled = *raw.TierRouting.Enabled
		}
		if raw.TierRouting.FastModel != nil {
			t.FastModel = *raw.TierRouting.FastModel
		}
		if raw.TierRouting.FastUpstreamURL != nil {
			t.FastUpstreamURL = *raw.TierRouting.FastUpstreamURL
		}
		if raw.TierRouting.MaxPromptTokens != nil {
			t.MaxPromptTokens = *raw.TierRouting.MaxPromptTokens
		}
		if raw.TierRouting.SkipIfToolsUsed != nil {
			t.SkipIfToolsUsed = *raw.TierRouting.SkipIfToolsUsed
		}
	}
	return sanitizeGuardrailConfigBestEffort(g), sanitizeTierRoutingConfigBestEffort(t), true, nil
}

func saveGuardrailsConfigFileAtomic(path string, g GuardrailConfig, t TierRoutingConfig, now time.Time) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fmt.Errorf("empty guardrails config path")
	}
	dir := filepath.Dir(trimmed)
	if err := checkRuntimeDirNotSymlink(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(trimmed); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink: %s", trimmed)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite non-regular file: %s", trimmed)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	doc := persistedGuardrailsDoc{
		SchemaVersion: guardrailsSchemaVersion,
		UpdatedAt:     now.UTC().Format(time.RFC3339),
		Guardrails: persistedGuardrailCfg{
			LoopDetectionEnabled: g.LoopDetectionEnabled,
			LoopThreshold:        g.LoopThreshold,
			LoopWindowSeconds:    g.LoopWindowSeconds,
			LoopHardStop:         g.LoopHardStop,
			HourlyBudgetUSD:      g.HourlyBudgetUSD,
			DailyBudgetUSD:       g.DailyBudgetUSD,
			BudgetHardStop:       g.BudgetHardStop,
		},
		TierRouting: persistedTierRoutingCfg{
			Enabled:         t.Enabled,
			FastModel:       t.FastModel,
			FastUpstreamURL: t.FastUpstreamURL,
			MaxPromptTokens: t.MaxPromptTokens,
			SkipIfToolsUsed: t.SkipIfToolsUsed,
		},
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}

	f, err := os.CreateTemp(dir, ".babel-guardrails-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, trimmed)
}

// ==================== Bounded LRU Loop Tracker ====================

type loopTrackerEntry struct {
	key        [32]byte
	timestamps []time.Time
}

type guardrailLoopTracker struct {
	capacity int
	entries  map[[32]byte]*list.Element
	order    *list.List // front = most recently seen
}

func newGuardrailLoopTracker(capacity int) *guardrailLoopTracker {
	if capacity <= 0 {
		capacity = guardrailMaxLoopTrackerKeys
	}
	return &guardrailLoopTracker{
		capacity: capacity,
	}
}

func (t *guardrailLoopTracker) reset() {
	t.entries = nil
	t.order = nil
}

func (t *guardrailLoopTracker) record(key [32]byte, now time.Time, window time.Duration) int {
	if t.entries == nil {
		t.entries = make(map[[32]byte]*list.Element, min(t.capacity, 64))
		t.order = list.New()
	}
	cutoff := now.Add(-window)

	// Opportunistically prune expired entries from the oldest end of the LRU.
	for back := t.order.Back(); back != nil; {
		prev := back.Prev()
		e := back.Value.(*loopTrackerEntry)
		if len(e.timestamps) == 0 || e.timestamps[len(e.timestamps)-1].Before(cutoff) {
			t.order.Remove(back)
			delete(t.entries, e.key)
			back = prev
			continue
		}
		break
	}

	if elem, ok := t.entries[key]; ok {
		e := elem.Value.(*loopTrackerEntry)
		e.timestamps = pruneTimestampsBefore(e.timestamps, cutoff)
		e.timestamps = append(e.timestamps, now)
		if len(e.timestamps) > guardrailMaxLoopTimestamps {
			e.timestamps = append([]time.Time(nil), e.timestamps[len(e.timestamps)-guardrailMaxLoopTimestamps:]...)
		}
		t.order.MoveToFront(elem)
		return len(e.timestamps)
	}

	for len(t.entries) >= t.capacity && t.order.Len() > 0 {
		oldest := t.order.Back()
		e := oldest.Value.(*loopTrackerEntry)
		t.order.Remove(oldest)
		delete(t.entries, e.key)
	}

	entry := &loopTrackerEntry{
		key:        key,
		timestamps: []time.Time{now},
	}
	elem := t.order.PushFront(entry)
	t.entries[key] = elem
	return 1
}

func (t *guardrailLoopTracker) len() int {
	return len(t.entries)
}

func pruneTimestampsBefore(ts []time.Time, cutoff time.Time) []time.Time {
	keep := 0
	for keep < len(ts) && ts[keep].Before(cutoff) {
		keep++
	}
	if keep == 0 {
		return ts
	}
	remaining := len(ts) - keep
	if remaining == 0 {
		return ts[:0]
	}
	copy(ts, ts[keep:])
	return ts[:remaining]
}

// ==================== Process-Wide Guardrail Manager ====================

type guardrailManager struct {
	mu              sync.Mutex
	guardrails      GuardrailConfig
	tierRouting     TierRoutingConfig
	configLoaded    bool
	configPath      string
	configExists    bool
	configModTime   time.Time
	configSize      int64
	configNextStat  time.Time
	loopTracker     *guardrailLoopTracker
	alertsTotal     int64
	recentAlerts    []GuardrailAlert // newest first, capped at guardrailMaxRecentAlerts
	alertSeq        uint64
	lastBudgetAlert map[string]time.Time
	nowFn           func() time.Time
}

func newGuardrailManager() *guardrailManager {
	return &guardrailManager{
		guardrails:      defaultGuardrailConfig(),
		tierRouting:     defaultTierRoutingConfig(),
		loopTracker:     newGuardrailLoopTracker(guardrailMaxLoopTrackerKeys),
		lastBudgetAlert: make(map[string]time.Time, 8),
		nowFn:           time.Now,
	}
}

var proxyGuardrails = newGuardrailManager()

// resetProxyGuardrailsState resets all in-memory guardrail config cache, loop history,
// budget alert cooldowns, and recent alerts. Designed for isolateProxyState(t).
func resetProxyGuardrailsState() {
	proxyGuardrails.mu.Lock()
	defer proxyGuardrails.mu.Unlock()
	proxyGuardrails.guardrails = defaultGuardrailConfig()
	proxyGuardrails.tierRouting = defaultTierRoutingConfig()
	proxyGuardrails.configLoaded = false
	proxyGuardrails.configPath = ""
	proxyGuardrails.configExists = false
	proxyGuardrails.configModTime = time.Time{}
	proxyGuardrails.configSize = 0
	proxyGuardrails.configNextStat = time.Time{}
	if proxyGuardrails.loopTracker != nil {
		proxyGuardrails.loopTracker.reset()
	} else {
		proxyGuardrails.loopTracker = newGuardrailLoopTracker(guardrailMaxLoopTrackerKeys)
	}
	proxyGuardrails.alertsTotal = 0
	proxyGuardrails.recentAlerts = nil
	proxyGuardrails.alertSeq = 0
	clear(proxyGuardrails.lastBudgetAlert)
	proxyGuardrails.nowFn = time.Now
}

func (m *guardrailManager) nowLocked() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *guardrailManager) now() time.Time {
	m.mu.Lock()
	fn := m.nowFn
	m.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// ensureConfigLoadedLocked hot-reloads ~/.babel_runtime/guardrails.json when the path,
// existence, size, or mtime changes (throttled to guardrailsStatRecheckTTL for hot paths).
func (m *guardrailManager) ensureConfigLoadedLocked(force bool) {
	path := guardrailsConfigFilePath()
	now := time.Now()
	if !force && m.configLoaded && m.configPath == path && now.Before(m.configNextStat) {
		return
	}
	m.configNextStat = now.Add(guardrailsStatRecheckTTL)
	if path == "" {
		if !m.configLoaded {
			m.guardrails = defaultGuardrailConfig()
			m.tierRouting = defaultTierRoutingConfig()
			m.configLoaded = true
			m.configPath = ""
			m.configExists = false
		}
		return
	}
	info, statErr := os.Lstat(path)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			if !m.configLoaded || m.configPath != path || m.configExists {
				m.guardrails = defaultGuardrailConfig()
				m.tierRouting = defaultTierRoutingConfig()
				m.configLoaded = true
				m.configPath = path
				m.configExists = false
				m.configModTime = time.Time{}
				m.configSize = 0
			}
			return
		}
		// Stat error (e.g., permission issue): keep existing in-memory config or defaults.
		if !m.configLoaded {
			m.guardrails = defaultGuardrailConfig()
			m.tierRouting = defaultTierRoutingConfig()
			m.configLoaded = true
			m.configPath = path
		}
		return
	}
	if !force && m.configLoaded && m.configPath == path && m.configExists &&
		info.Size() == m.configSize && info.ModTime().Equal(m.configModTime) {
		return
	}
	g, t, exists, err := loadGuardrailsConfigFile(path)
	if err != nil {
		if !m.configLoaded {
			m.guardrails = defaultGuardrailConfig()
			m.tierRouting = defaultTierRoutingConfig()
			m.configLoaded = true
			m.configPath = path
		}
		return
	}
	m.guardrails = g
	m.tierRouting = t
	m.configLoaded = true
	m.configPath = path
	m.configExists = exists
	m.configModTime = info.ModTime()
	m.configSize = info.Size()
}

func (m *guardrailManager) snapshotConfig() (GuardrailConfig, TierRoutingConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureConfigLoadedLocked(false)
	return m.guardrails, m.tierRouting
}

func (m *guardrailManager) isLoopDetectionEnabled() bool {
	g, _ := m.snapshotConfig()
	return g.LoopDetectionEnabled
}

func isGuardrailLoopDetectionEnabled() bool {
	return proxyGuardrails.isLoopDetectionEnabled()
}

func (m *guardrailManager) updateConfig(gPatch *guardrailConfigPatch, tPatch *tierRoutingConfigPatch, persist bool) (GuardrailConfig, TierRoutingConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureConfigLoadedLocked(true)

	nextG, err := applyGuardrailConfigPatch(m.guardrails, gPatch)
	if err != nil {
		return GuardrailConfig{}, TierRoutingConfig{}, err
	}
	nextT, err := applyTierRoutingConfigPatch(m.tierRouting, tPatch)
	if err != nil {
		return GuardrailConfig{}, TierRoutingConfig{}, err
	}

	path := guardrailsConfigFilePath()
	now := m.nowLocked()
	if persist && path != "" && isStatePersistenceWritable() {
		if err := saveGuardrailsConfigFileAtomic(path, nextG, nextT, now); err != nil {
			return GuardrailConfig{}, TierRoutingConfig{}, err
		}
		if info, statErr := os.Lstat(path); statErr == nil {
			m.configExists = true
			m.configModTime = info.ModTime()
			m.configSize = info.Size()
		}
	}
	// If budget limits changed, clear budget alert cooldowns so breaches under new limits report immediately.
	if nextG.HourlyBudgetUSD != m.guardrails.HourlyBudgetUSD || nextG.DailyBudgetUSD != m.guardrails.DailyBudgetUSD || nextG.BudgetHardStop != m.guardrails.BudgetHardStop {
		clear(m.lastBudgetAlert)
	}
	m.guardrails = nextG
	m.tierRouting = nextT
	m.configLoaded = true
	m.configPath = path
	m.configNextStat = time.Now().Add(guardrailsStatRecheckTTL)
	return nextG, nextT, nil
}

func (m *guardrailManager) resetAlerts() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.alertsTotal = 0
	m.recentAlerts = nil
	if m.loopTracker != nil {
		m.loopTracker.reset()
	}
	clear(m.lastBudgetAlert)
}

func (m *guardrailManager) resetAll(persist bool) (GuardrailConfig, TierRoutingConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defG := defaultGuardrailConfig()
	defT := defaultTierRoutingConfig()
	path := guardrailsConfigFilePath()
	now := m.nowLocked()
	if persist && path != "" && isStatePersistenceWritable() {
		if err := saveGuardrailsConfigFileAtomic(path, defG, defT, now); err != nil {
			return GuardrailConfig{}, TierRoutingConfig{}, err
		}
		if info, statErr := os.Lstat(path); statErr == nil {
			m.configExists = true
			m.configModTime = info.ModTime()
			m.configSize = info.Size()
		}
	}
	m.guardrails = defG
	m.tierRouting = defT
	m.configLoaded = true
	m.configPath = path
	m.configNextStat = time.Now().Add(guardrailsStatRecheckTTL)
	m.alertsTotal = 0
	m.recentAlerts = nil
	if m.loopTracker != nil {
		m.loopTracker.reset()
	}
	clear(m.lastBudgetAlert)
	return defG, defT, nil
}

func (m *guardrailManager) recordAlertLocked(now time.Time, alert GuardrailAlert) GuardrailAlert {
	m.alertSeq++
	alert.ID = fmt.Sprintf("guard-%d-%d", now.Unix(), m.alertSeq)
	alert.Timestamp = now.UTC().Format(time.RFC3339)
	alert.Protocol = sanitizeGuardLabel(alert.Protocol, 32)
	alert.Model = sanitizeGuardLabel(alert.Model, 128)
	alert.Detail = sanitizeGuardDetail(alert.Detail, 320)
	m.alertsTotal++

	if len(m.recentAlerts) >= guardrailMaxRecentAlerts {
		copy(m.recentAlerts[1:], m.recentAlerts[:guardrailMaxRecentAlerts-1])
		m.recentAlerts[0] = alert
	} else {
		m.recentAlerts = append(m.recentAlerts, GuardrailAlert{})
		copy(m.recentAlerts[1:], m.recentAlerts[:len(m.recentAlerts)-1])
		m.recentAlerts[0] = alert
	}
	return alert
}

func getGuardrailAndTierConfig() (GuardrailConfig, TierRoutingConfig) {
	return proxyGuardrails.snapshotConfig()
}

func updateGuardrailAndTierConfig(gPatch *guardrailConfigPatch, tPatch *tierRoutingConfigPatch) (GuardrailConfig, TierRoutingConfig, error) {
	return proxyGuardrails.updateConfig(gPatch, tPatch, true)
}

func resetGuardrailAlerts() {
	proxyGuardrails.resetAlerts()
}

func resetGuardrailsAll() (GuardrailConfig, TierRoutingConfig, error) {
	return proxyGuardrails.resetAll(true)
}

// ==================== 1. Runaway-Loop Detector ====================

type extractedFailureSignal struct {
	toolName    string
	isTool      bool
	explicitErr bool
	rawText     string
}

// evaluateLoopGuard inspects the latest turn of an incoming request payload across
// OpenAI Chat, OpenAI Responses, Anthropic, and Gemini for repeated identical tool
// failures or error signatures. It NEVER stores raw prompts or secrets (SHA-256 only).
func evaluateLoopGuard(proto, model string, payload map[string]any) GuardrailDecision {
	if len(payload) == 0 {
		return GuardrailDecision{}
	}
	cfg, _ := proxyGuardrails.snapshotConfig()
	if !cfg.LoopDetectionEnabled {
		return GuardrailDecision{}
	}

	normProto := normalizeGuardProtocol(proto)
	sig, ok := extractLatestFailureSignal(normProto, payload)
	if !ok {
		return GuardrailDecision{}
	}
	normErr := normalizeErrorSignature(sig.rawText)
	if normErr == "" {
		if !sig.explicitErr {
			return GuardrailDecision{}
		}
		normErr = "explicit_tool_error"
	}

	// Build privacy-safe SHA-256 loop fingerprint: sessionFingerprint + toolName + normalizedErr.
	sessionFP := computeGuardSessionFingerprint(normProto, model, payload)
	toolKey := strings.ToLower(sanitizeGuardLabel(sig.toolName, 48))
	if toolKey == "" {
		if sig.isTool {
			toolKey = "tool"
		} else {
			toolKey = "turn"
		}
	}
	h := sha256.New()
	_, _ = h.Write(sessionFP[:])
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(toolKey))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(normErr))
	var loopKey [32]byte
	h.Sum(loopKey[:0])

	window := time.Duration(cfg.LoopWindowSeconds) * time.Second
	threshold := cfg.LoopThreshold
	if threshold < minLoopThreshold {
		threshold = defaultLoopThreshold
	}

	proxyGuardrails.mu.Lock()
	now := proxyGuardrails.nowLocked()
	if proxyGuardrails.loopTracker == nil {
		proxyGuardrails.loopTracker = newGuardrailLoopTracker(guardrailMaxLoopTrackerKeys)
	}
	repeatCount := proxyGuardrails.loopTracker.record(loopKey, now, window)
	if repeatCount < threshold {
		proxyGuardrails.mu.Unlock()
		return GuardrailDecision{}
	}

	severity := guardSeverityWarn
	if cfg.LoopHardStop {
		severity = guardSeverityBlocked
	}
	shortSig := hex.EncodeToString(loopKey[:4])
	detail := fmt.Sprintf("检测到疑似死循环：相同错误签名在 %ds 内连续重复 %d 次 (source=%s, sig=%s)", cfg.LoopWindowSeconds, repeatCount, toolKey, shortSig)
	proxyGuardrails.recordAlertLocked(now, GuardrailAlert{
		Kind:      guardAlertKindLoop,
		Severity:  severity,
		Protocol:  normProto,
		Model:     model,
		Detail:    detail,
		RepeatCnt: repeatCount,
	})
	proxyGuardrails.mu.Unlock()

	dec := GuardrailDecision{
		Triggered:   true,
		AlertKind:   guardAlertKindLoop,
		AlertHeader: fmt.Sprintf("%s;severity=%s;repeats=%d", guardAlertKindLoop, severity, repeatCount),
		LogAlert:    fmt.Sprintf("loop_detected (%s, %dx)", severity, repeatCount),
		HardBlock:   cfg.LoopHardStop,
		RepeatCount: repeatCount,
	}
	if cfg.LoopHardStop {
		dec.BlockMessage = fmt.Sprintf("Babel 防失控护栏已拦截疑似死循环请求（相同错误在 %d 秒内重复 %d 次，阈值 %d）；请检查工具调用参数或在设置中关闭 loop_hard_stop。", cfg.LoopWindowSeconds, repeatCount, threshold)
	}
	return dec
}

func computeGuardSessionFingerprint(proto, model string, payload map[string]any) [32]byte {
	sysExcerpt, firstUserExcerpt := extractMCPSystemAndFirstUser(proto, payload)
	cacheKey, _ := payload["prompt_cache_key"].(string)
	cacheKey = firstBoundedString(strings.TrimSpace(cacheKey), 128)
	h := sha256.New()
	_, _ = h.Write([]byte(proto))
	_, _ = h.Write([]byte{0})
	if cacheKey != "" {
		_, _ = h.Write([]byte(cacheKey))
		_, _ = h.Write([]byte{0})
	}
	if sysExcerpt != "" || firstUserExcerpt != "" {
		_, _ = h.Write([]byte(sysExcerpt))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(firstUserExcerpt))
	} else {
		_, _ = h.Write([]byte(strings.TrimSpace(model)))
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func extractLatestFailureSignal(proto string, payload map[string]any) (extractedFailureSignal, bool) {
	switch proto {
	case "anthropic":
		return extractAnthropicLatestFailure(payload)
	case "responses":
		return extractResponsesLatestFailure(payload)
	case "gemini":
		return extractGeminiLatestFailure(payload)
	default:
		return extractOpenAIChatLatestFailure(payload)
	}
}

func extractOpenAIChatLatestFailure(payload map[string]any) (extractedFailureSignal, bool) {
	msgs, ok := payload["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return extractedFailureSignal{}, false
	}
	// Map tool_call_id -> function name from assistant turns.
	callNames := make(map[string]string, 8)
	lastAssistantIdx := -1
	for i, raw := range msgs {
		mm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		if role == "assistant" {
			lastAssistantIdx = i
			if tcs, ok := mm["tool_calls"].([]any); ok {
				for _, rawTC := range tcs {
					tc, ok := rawTC.(map[string]any)
					if !ok {
						continue
					}
					id, _ := tc["id"].(string)
					if id == "" {
						continue
					}
					if fn, ok := tc["function"].(map[string]any); ok {
						if name, ok := fn["name"].(string); ok && name != "" {
							callNames[id] = name
						}
					} else if name, ok := tc["name"].(string); ok && name != "" {
						callNames[id] = name
					}
				}
			}
		}
	}

	// Scan trailing turn (after last assistant message, or the final message if none) backwards.
	startIdx := lastAssistantIdx + 1
	if startIdx >= len(msgs) {
		return extractedFailureSignal{}, false
	}
	var latestUserFallback string
	for i := len(msgs) - 1; i >= startIdx; i-- {
		mm, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		switch role {
		case "tool", "function":
			txt := extractTextFromContentValue(mm["content"], guardrailMaxErrorExcerptBytes)
			if isToolOutputError(txt) {
				name, _ := mm["name"].(string)
				if name == "" {
					if cid, ok := mm["tool_call_id"].(string); ok {
						name = callNames[cid]
					}
				}
				return extractedFailureSignal{toolName: name, isTool: true, rawText: txt}, true
			}
		case "user":
			if latestUserFallback == "" {
				latestUserFallback = extractTextFromContentValue(mm["content"], guardrailMaxErrorExcerptBytes)
			}
		}
	}
	if latestUserFallback != "" && isStrongUserErrorTrace(latestUserFallback) {
		return extractedFailureSignal{isTool: false, rawText: latestUserFallback}, true
	}
	return extractedFailureSignal{}, false
}

func extractAnthropicLatestFailure(payload map[string]any) (extractedFailureSignal, bool) {
	msgs, ok := payload["messages"].([]any)
	if !ok || len(msgs) == 0 {
		return extractedFailureSignal{}, false
	}
	callNames := make(map[string]string, 8)
	lastAssistantIdx := -1
	for i, raw := range msgs {
		mm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		if role == "assistant" {
			lastAssistantIdx = i
			if blocks, ok := mm["content"].([]any); ok {
				for _, rawBlk := range blocks {
					bm, ok := rawBlk.(map[string]any)
					if !ok {
						continue
					}
					if bt, _ := bm["type"].(string); bt == "tool_use" || bt == "server_tool_use" {
						id, _ := bm["id"].(string)
						name, _ := bm["name"].(string)
						if id != "" && name != "" {
							callNames[id] = name
						}
					}
				}
			}
		}
	}

	startIdx := lastAssistantIdx + 1
	if startIdx >= len(msgs) {
		return extractedFailureSignal{}, false
	}
	var latestUserFallback string
	for i := len(msgs) - 1; i >= startIdx; i-- {
		mm, ok := msgs[i].(map[string]any)
		if !ok {
			continue
		}
		if role, _ := mm["role"].(string); role != "user" {
			continue
		}
		switch content := mm["content"].(type) {
		case []any:
			for j := len(content) - 1; j >= 0; j-- {
				bm, ok := content[j].(map[string]any)
				if !ok {
					continue
				}
				bType, _ := bm["type"].(string)
				if bType == "tool_result" || bType == "web_search_tool_result" {
					isErr, _ := bm["is_error"].(bool)
					txt := extractTextFromContentValue(bm["content"], guardrailMaxErrorExcerptBytes)
					if isErr || isToolOutputError(txt) {
						cid, _ := bm["tool_use_id"].(string)
						return extractedFailureSignal{
							toolName:    callNames[cid],
							isTool:      true,
							explicitErr: isErr,
							rawText:     txt,
						}, true
					}
				} else if bType == "text" && latestUserFallback == "" {
					if t, ok := bm["text"].(string); ok {
						latestUserFallback = firstBoundedString(t, guardrailMaxErrorExcerptBytes)
					}
				}
			}
		case string:
			if latestUserFallback == "" {
				latestUserFallback = firstBoundedString(content, guardrailMaxErrorExcerptBytes)
			}
		}
	}
	if latestUserFallback != "" && isStrongUserErrorTrace(latestUserFallback) {
		return extractedFailureSignal{isTool: false, rawText: latestUserFallback}, true
	}
	return extractedFailureSignal{}, false
}

func extractResponsesLatestFailure(payload map[string]any) (extractedFailureSignal, bool) {
	switch inp := payload["input"].(type) {
	case string:
		if isStrongUserErrorTrace(inp) {
			return extractedFailureSignal{isTool: false, rawText: firstBoundedString(inp, guardrailMaxErrorExcerptBytes)}, true
		}
		return extractedFailureSignal{}, false
	case []any:
		if len(inp) == 0 {
			return extractedFailureSignal{}, false
		}
		callNames := make(map[string]string, 8)
		lastModelTurnIdx := -1
		for i, raw := range inp {
			im, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			itemType, _ := im["type"].(string)
			role, _ := im["role"].(string)
			switch itemType {
			case "function_call", "custom_tool_call", "local_shell_call", "shell_call", "apply_patch_call", "computer_call", "mcp_call":
				lastModelTurnIdx = i
				cid, _ := im["call_id"].(string)
				if cid == "" {
					cid, _ = im["id"].(string)
				}
				name, _ := im["name"].(string)
				if name == "" {
					name = itemType
				}
				if cid != "" {
					callNames[cid] = name
				}
			default:
				if role == "assistant" {
					lastModelTurnIdx = i
				}
			}
		}

		startIdx := lastModelTurnIdx + 1
		if startIdx >= len(inp) {
			return extractedFailureSignal{}, false
		}
		var latestUserFallback string
		for i := len(inp) - 1; i >= startIdx; i-- {
			im, ok := inp[i].(map[string]any)
			if !ok {
				continue
			}
			itemType, _ := im["type"].(string)
			switch itemType {
			case "function_call_output", "custom_tool_call_output", "local_shell_call_output", "shell_call_output", "apply_patch_call_output", "computer_call_output":
				txt := extractTextFromContentValue(im["output"], guardrailMaxErrorExcerptBytes)
				status, _ := im["status"].(string)
				explicitErr := strings.EqualFold(strings.TrimSpace(status), "failed") || strings.EqualFold(strings.TrimSpace(status), "error")
				if explicitErr || isToolOutputError(txt) {
					cid, _ := im["call_id"].(string)
					name := callNames[cid]
					if name == "" {
						name = strings.TrimSuffix(itemType, "_output")
					}
					return extractedFailureSignal{
						toolName:    name,
						isTool:      true,
						explicitErr: explicitErr,
						rawText:     txt,
					}, true
				}
			default:
				if role, _ := im["role"].(string); role == "user" && latestUserFallback == "" {
					latestUserFallback = extractTextFromContentValue(im["content"], guardrailMaxErrorExcerptBytes)
				}
			}
		}
		if latestUserFallback != "" && isStrongUserErrorTrace(latestUserFallback) {
			return extractedFailureSignal{isTool: false, rawText: latestUserFallback}, true
		}
	}
	return extractedFailureSignal{}, false
}

func extractGeminiLatestFailure(payload map[string]any) (extractedFailureSignal, bool) {
	contents, ok := payload["contents"].([]any)
	if !ok || len(contents) == 0 {
		return extractedFailureSignal{}, false
	}
	lastModelIdx := -1
	for i, raw := range contents {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := cm["role"].(string); role == "model" || role == "assistant" {
			lastModelIdx = i
		}
	}
	startIdx := lastModelIdx + 1
	if startIdx >= len(contents) {
		return extractedFailureSignal{}, false
	}
	var latestUserFallback string
	for i := len(contents) - 1; i >= startIdx; i-- {
		cm, ok := contents[i].(map[string]any)
		if !ok {
			continue
		}
		parts, ok := cm["parts"].([]any)
		if !ok {
			continue
		}
		for j := len(parts) - 1; j >= 0; j-- {
			pm, ok := parts[j].(map[string]any)
			if !ok {
				continue
			}
			var fr map[string]any
			if m, ok := pm["functionResponse"].(map[string]any); ok {
				fr = m
			} else if m, ok := pm["function_response"].(map[string]any); ok {
				fr = m
			}
			if fr != nil {
				name, _ := fr["name"].(string)
				explicitErr, txt := inspectGeminiFunctionResponse(fr["response"])
				if explicitErr || isToolOutputError(txt) {
					return extractedFailureSignal{
						toolName:    name,
						isTool:      true,
						explicitErr: explicitErr,
						rawText:     txt,
					}, true
				}
				continue
			}
			if txt, ok := pm["text"].(string); ok && latestUserFallback == "" {
				latestUserFallback = firstBoundedString(txt, guardrailMaxErrorExcerptBytes)
			}
		}
	}
	if latestUserFallback != "" && isStrongUserErrorTrace(latestUserFallback) {
		return extractedFailureSignal{isTool: false, rawText: latestUserFallback}, true
	}
	return extractedFailureSignal{}, false
}

func inspectGeminiFunctionResponse(resp any) (bool, string) {
	switch v := resp.(type) {
	case string:
		return false, firstBoundedString(v, guardrailMaxErrorExcerptBytes)
	case map[string]any:
		explicitErr := false
		if errVal, ok := v["error"]; ok && errVal != nil {
			s := strings.TrimSpace(fmt.Sprint(errVal))
			if s != "" && s != "false" && s != "0" && s != "<nil>" {
				explicitErr = true
			}
		}
		if isErr, ok := v["is_error"].(bool); ok && isErr {
			explicitErr = true
		}
		if ec, ok := jsonNumberToInt(v["exit_code"]); ok && ec != 0 {
			explicitErr = true
		}
		if b, err := json.Marshal(v); err == nil {
			return explicitErr, firstBoundedString(string(b), guardrailMaxErrorExcerptBytes)
		}
		return explicitErr, ""
	default:
		if v == nil {
			return false, ""
		}
		return false, firstBoundedString(fmt.Sprint(v), guardrailMaxErrorExcerptBytes)
	}
}

func jsonNumberToInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

var toolFailureMarkers = []string{
	"traceback (most recent call last)",
	"--- fail:",
	"\nfail\t",
	"panic:",
	"fatal error:",
	"fatal:",
	"exit status ",
	"exit code ",
	"command failed",
	"build failed",
	"compilation failed",
	"error:",
	"error[",
	"exception:",
	"syntaxerror",
	"typeerror",
	"referenceerror",
	"valueerror",
	"keyerror",
	"nameerror",
	"attributeerror",
	"assertionerror",
	"runtimeerror",
	"segmentation fault",
	"permission denied",
	"no such file or directory",
	"cannot find ",
	"undefined:",
	"enoent",
	"eacces",
	"econnrefused",
	"etimedout",
	"\"error\":",
	"failed to ",
	"failure:",
	"non-zero exit",
}

var strongUserErrorMarkers = []string{
	"traceback (most recent call last)",
	"--- fail:",
	"panic:",
	"fatal error:",
	"exit status ",
	"command failed",
	"build failed",
	"compilation failed",
	"segmentation fault",
	"syntaxerror:",
	"typeerror:",
	"referenceerror:",
	"assertionerror:",
	"runtimeerror:",
	"error: ",
}

func isBenignZeroErrorSummary(lower string) bool {
	// Guard against test/linter summaries like "12 passed, 0 failed, 0 errors" falsely
	// matching loose substrings if the text contains no real failure markers.
	if strings.Contains(lower, "0 failed") || strings.Contains(lower, "0 errors") ||
		strings.Contains(lower, "errors: 0") || strings.Contains(lower, "failed: 0") ||
		strings.Contains(lower, "no errors") {
		return true
	}
	return false
}

func isToolOutputError(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	// Explicit "exit status 0" or "exit code 0" is success unless another failure marker exists.
	for _, marker := range toolFailureMarkers {
		if idx := strings.Index(lower, marker); idx >= 0 {
			if marker == "exit status " || marker == "exit code " {
				rest := strings.TrimSpace(lower[idx+len(marker):])
				if strings.HasPrefix(rest, "0") && (len(rest) == 1 || !isGuardASCIIDigit(rest[1])) {
					continue
				}
			}
			return true
		}
	}
	if strings.HasPrefix(lower, "fail ") || strings.HasPrefix(lower, "fail\t") ||
		strings.HasPrefix(lower, "error ") || strings.HasPrefix(lower, "err:") {
		if !isBenignZeroErrorSummary(lower) {
			return true
		}
	}
	if strings.Contains(lower, "exception") && !isBenignZeroErrorSummary(lower) {
		return true
	}
	return false
}

func isStrongUserErrorTrace(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, marker := range strongUserErrorMarkers {
		if idx := strings.Index(lower, marker); idx >= 0 {
			if marker == "exit status " {
				rest := strings.TrimSpace(lower[idx+len(marker):])
				if strings.HasPrefix(rest, "0") && (len(rest) == 1 || !isGuardASCIIDigit(rest[1])) {
					continue
				}
			}
			return true
		}
	}
	return false
}

// normalizeErrorSignature extracts a compact, deterministic canonical form of an error
// message with volatile numbers/timestamps/hex addresses normalized before SHA-256 hashing.
func normalizeErrorSignature(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// Prefer error-bearing lines when tool output has many lines.
	lines := strings.Split(trimmed, "\n")
	var selected []string
	if len(lines) > 6 {
		for _, line := range lines {
			l := strings.TrimSpace(line)
			if l == "" {
				continue
			}
			low := strings.ToLower(l)
			if isToolOutputError(low) || strings.Contains(low, "fail") || strings.Contains(low, "err") || strings.Contains(low, "panic") || strings.Contains(low, "line ") {
				selected = append(selected, l)
				if len(selected) >= 6 {
					break
				}
			}
		}
	}
	if len(selected) == 0 {
		for _, line := range lines {
			l := strings.TrimSpace(line)
			if l != "" {
				selected = append(selected, l)
				if len(selected) >= 6 {
					break
				}
			}
		}
	}
	joined := strings.ToLower(strings.Join(selected, " "))
	if len(joined) > 512 {
		joined = joined[:512]
	}

	// Normalize volatile numeric runs (timestamps, durations, hex addresses, PIDs)
	// in a single linear pass (zero regex overhead).
	var b strings.Builder
	b.Grow(len(joined))
	prevSpace := true
	for i := 0; i < len(joined); {
		c := joined[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			i++
			continue
		}
		// Normalize 0x... hex addresses/IDs.
		if c == '0' && i+2 < len(joined) && joined[i+1] == 'x' && isGuardASCIIHex(joined[i+2]) {
			i += 2
			for i < len(joined) && isGuardASCIIHex(joined[i]) {
				i++
			}
			b.WriteString("0x#")
			prevSpace = false
			continue
		}
		// Normalize multi-digit numbers / fractional durations (e.g. 0.042s, 2026-12-25T10:01:02Z, pid 48291)
		// while preserving single-digit exit codes (e.g. "exit status 1").
		if isGuardASCIIDigit(c) {
			start := i
			for i < len(joined) && (isGuardASCIIDigit(joined[i]) || joined[i] == '.' || joined[i] == '-' || joined[i] == ':' || joined[i] == 't' || joined[i] == 'z') {
				if (joined[i] == 't' || joined[i] == 'z') && i-start < 8 {
					break
				}
				if (joined[i] == '-' || joined[i] == ':') && (i+1 >= len(joined) || !isGuardASCIIDigit(joined[i+1])) {
					break
				}
				if joined[i] == '.' && (i+1 >= len(joined) || !isGuardASCIIDigit(joined[i+1])) {
					break
				}
				i++
			}
			tok := joined[start:i]
			if len(tok) == 1 {
				b.WriteString(tok)
			} else {
				b.WriteByte('#')
			}
			prevSpace = false
			continue
		}
		b.WriteByte(c)
		prevSpace = false
		i++
	}
	return strings.TrimSpace(b.String())
}

func isGuardASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isGuardASCIIHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// ==================== 2. USD Spend Budget Guard ====================

// computeLedgerWindowSpendUSD computes honest actual USD spend for a time window
// ("1h" | "24h" | "7d") from a telemetry MemoryLedgerStore:
//
//	actualSpendUSD = max(0, OriginalEstimatedCostUSD - ProxyGrossSavedUSD - UpstreamCacheSavedUSD) + TotalOperatingCostUSD
func computeLedgerWindowSpendUSD(store *telemetry.MemoryLedgerStore, rangeKey string, now time.Time) float64 {
	if store == nil {
		return 0
	}
	rep, err := store.QueryReport(rangeKey, now)
	if err != nil {
		return 0
	}
	ns := rep.NetSavings
	upstreamSpend := ns.OriginalEstimatedCostUSD - ns.ProxyGrossSavedUSD - ns.UpstreamCacheSavedUSD
	if upstreamSpend < 0 {
		upstreamSpend = 0
	}
	operatingSpend := ns.TotalOperatingCostUSD
	if operatingSpend < 0 {
		operatingSpend = 0
	}
	return telemetry.RoundUSD(upstreamSpend + operatingSpend)
}

func currentGuardrailSpendsUSD(now time.Time) (hourlyUSD, dailyUSD float64) {
	return computeLedgerWindowSpendUSD(costLedger, "1h", now), computeLedgerWindowSpendUSD(costLedger, "24h", now)
}

// evaluateBudgetGuard checks actual 1h and 24h USD spend from costLedger against configured
// HourlyBudgetUSD and DailyBudgetUSD guardrails. Returns HardBlock=true ONLY when BudgetHardStop is enabled.
func evaluateBudgetGuard(proto, model string) GuardrailDecision {
	cfg, _ := proxyGuardrails.snapshotConfig()
	if cfg.HourlyBudgetUSD <= 0 && cfg.DailyBudgetUSD <= 0 {
		return GuardrailDecision{}
	}

	now := proxyGuardrails.now()
	normProto := normalizeGuardProtocol(proto)

	var (
		hourlySpend float64
		dailySpend  float64
		hourlyHit   bool
		dailyHit    bool
	)
	if cfg.HourlyBudgetUSD > 0 {
		hourlySpend = computeLedgerWindowSpendUSD(costLedger, "1h", now)
		hourlyHit = hourlySpend >= cfg.HourlyBudgetUSD
	}
	if cfg.DailyBudgetUSD > 0 {
		dailySpend = computeLedgerWindowSpendUSD(costLedger, "24h", now)
		dailyHit = dailySpend >= cfg.DailyBudgetUSD
	}
	if !hourlyHit && !dailyHit {
		return GuardrailDecision{}
	}

	severity := guardSeverityWarn
	if cfg.BudgetHardStop {
		severity = guardSeverityBlocked
	}

	proxyGuardrails.mu.Lock()
	recordIfNotRateLimited := func(kind string, spend, limit float64, windowLabel string) {
		cooldownKey := kind + ":" + severity
		if lastAt, ok := proxyGuardrails.lastBudgetAlert[cooldownKey]; ok && now.Sub(lastAt) < guardrailBudgetAlertCooldown {
			return
		}
		proxyGuardrails.lastBudgetAlert[cooldownKey] = now
		detail := fmt.Sprintf("%s实际花费 $%.4f 已达到预算上限 $%.4f", windowLabel, spend, limit)
		proxyGuardrails.recordAlertLocked(now, GuardrailAlert{
			Kind:     kind,
			Severity: severity,
			Protocol: normProto,
			Model:    model,
			Detail:   detail,
			SpendUSD: spend,
			LimitUSD: limit,
		})
	}
	if hourlyHit {
		recordIfNotRateLimited(guardAlertKindHourlyBudget, hourlySpend, cfg.HourlyBudgetUSD, "近 1 小时")
	}
	if dailyHit {
		recordIfNotRateLimited(guardAlertKindDailyBudget, dailySpend, cfg.DailyBudgetUSD, "近 24 小时")
	}
	proxyGuardrails.mu.Unlock()

	kind := guardAlertKindHourlyBudget
	spend := hourlySpend
	limit := cfg.HourlyBudgetUSD
	windowDesc := "近 1 小时"
	if !hourlyHit {
		kind = guardAlertKindDailyBudget
		spend = dailySpend
		limit = cfg.DailyBudgetUSD
		windowDesc = "近 24 小时"
	}

	dec := GuardrailDecision{
		Triggered:   true,
		AlertKind:   kind,
		AlertHeader: fmt.Sprintf("%s;severity=%s;spend=%.4f;limit=%.4f", kind, severity, spend, limit),
		LogAlert:    fmt.Sprintf("%s (%s, $%.4f/$%.4f)", kind, severity, spend, limit),
		HardBlock:   cfg.BudgetHardStop,
		SpendUSD:    spend,
		LimitUSD:    limit,
	}
	if cfg.BudgetHardStop {
		dec.BlockMessage = fmt.Sprintf("Babel 预算护栏已拦截请求：%s实际花费 $%.4f 已达到上限 $%.4f；请调高预算上限或在设置中关闭 budget_hard_stop。", windowDesc, spend, limit)
	}
	return dec
}

// evaluateRequestGuardrails runs both runaway-loop detection and USD budget guardrails
// in a single pre-flight hook for proxy.go. If either triggers HardBlock, returns that
// blocking decision immediately while still recording any active alerts.
func evaluateRequestGuardrails(proto, model string, payload map[string]any) GuardrailDecision {
	loopDec := evaluateLoopGuard(proto, model, payload)
	budgetDec := evaluateBudgetGuard(proto, model)

	if loopDec.HardBlock {
		return loopDec
	}
	if budgetDec.HardBlock {
		return budgetDec
	}
	if loopDec.Triggered {
		return loopDec
	}
	if budgetDec.Triggered {
		return budgetDec
	}
	return GuardrailDecision{}
}

// writeGuardrailBlockResponse writes a clean protocol-native HTTP 429 JSON error response
// when an opt-in guardrail hard stop blocks a request.
func writeGuardrailBlockResponse(w http.ResponseWriter, protocol, requestID string, decision GuardrailDecision) {
	if requestID != "" {
		setDiagnosticHeader(w.Header(), "X-Babel-Request-Id", requestID)
	}
	setDiagnosticHeader(w.Header(), "X-Babel-Status", "guardrail_blocked")
	if decision.AlertHeader != "" {
		setDiagnosticHeader(w.Header(), "X-Babel-Guard-Alert", sanitizeGuardHeaderValue(decision.AlertHeader))
	}
	w.Header().Set("Retry-After", "60")
	msg := strings.TrimSpace(decision.BlockMessage)
	if msg == "" {
		msg = "Request blocked by Babel guardrail policy"
	}
	writeProxyError(w, protocol, http.StatusTooManyRequests, "rate_limit_error", msg)
}

// emitGuardrailAndTierHeaders writes X-Babel-Guard-Alert and X-Babel-Tier-Routed response
// headers (strictly printable ASCII) when applicable.
func emitGuardrailAndTierHeaders(h http.Header, decision GuardrailDecision, tierRoutedHeader string) {
	if h == nil {
		return
	}
	if decision.Triggered && decision.AlertHeader != "" {
		setDiagnosticHeader(h, "X-Babel-Guard-Alert", sanitizeGuardHeaderValue(decision.AlertHeader))
	}
	if tierRoutedHeader != "" {
		setDiagnosticHeader(h, "X-Babel-Tier-Routed", sanitizeGuardHeaderValue(tierRoutedHeader))
	}
}

// ==================== 3. Opt-In Complexity-Aware Fast-Tier Model Routing ====================

// evaluateFastTierRouting runs a deterministic <0.2ms complexity classifier to decide
// whether an incoming request qualifies for automatic routing to a fast/cheap model.
// STRICTLY NO-OP unless TierRouting.Enabled && strings.TrimSpace(TierRouting.FastModel) != "".
// When FastUpstreamURL is set, it is STRICTLY enforced to share the exact same origin
// as candidates[0].URL so caller credentials or route api_key can NEVER leak cross-origin.
func evaluateFastTierRouting(r *http.Request, proto, origModel string, payload map[string]any, origTokens int, candidates []resolvedUpstreamCandidate) (fastModel, fastUpstreamURL, reason string, eligible bool) {
	_, cfg := proxyGuardrails.snapshotConfig()
	if !cfg.Enabled {
		return "", "", "disabled", false
	}
	fastModel = strings.TrimSpace(cfg.FastModel)
	if fastModel == "" || containsControlChars(fastModel) {
		return "", "", "missing_fast_model", false
	}

	normProto := normalizeGuardProtocol(proto)
	if strings.EqualFold(strings.TrimSpace(origModel), fastModel) {
		return "", "", "already_fast_model", false
	}
	if normProto == "gemini" {
		if _, err := validateRouteModelRewrite(fastModel, "gemini"); err != nil {
			return "", "", "invalid_gemini_fast_model", false
		}
	}

	maxTok := cfg.MaxPromptTokens
	if maxTok < minTierMaxPromptTokens || maxTok > maxTierMaxPromptTokens {
		maxTok = defaultTierMaxPromptTokens
	}
	if origTokens > 0 {
		if origTokens > maxTok {
			return "", "", "exceeds_max_prompt_tokens", false
		}
	} else if len(payload) > 0 {
		if approxPayloadTokens(normProto, payload) > maxTok {
			return "", "", "exceeds_max_prompt_tokens", false
		}
	}

	if len(payload) > 0 {
		// Honor explicit extended thinking / high reasoning requests — never silently downgrade them.
		if payloadRequestsDeepReasoning(payload) {
			return "", "", "deep_reasoning_requested", false
		}
		// Never downgrade multimodal inputs (images, PDFs, audio, files) to a cheaper/text-only tier.
		if payloadContainsMultimodalContent(normProto, payload) {
			return "", "", "multimodal_payload", false
		}
		if cfg.SkipIfToolsUsed && payloadHasActiveToolsOrForcedChoice(normProto, payload) {
			return "", "", "tools_active", false
		}
		if complexReason := classifyPayloadHighComplexity(normProto, payload); complexReason != "" {
			return "", "", complexReason, false
		}
	}

	fastUpstreamURL = strings.TrimSpace(cfg.FastUpstreamURL)
	if fastUpstreamURL != "" {
		if err := validateOutboundURL(fastUpstreamURL); err != nil {
			return "", "", "invalid_fast_upstream_url", false
		}
		if r != nil && isProxySelfTarget(r, fastUpstreamURL) {
			return "", "", "fast_upstream_self_loop", false
		}
		if len(candidates) == 0 || !sameUpstreamTargetOrigin(candidates[0].URL, fastUpstreamURL) {
			return "", "", "fast_upstream_cross_origin", false
		}
	}

	return fastModel, fastUpstreamURL, "low_complexity", true
}

// applyFastTierCandidateOverride rewrites candidate model/upstream cleanly for proxy.go
// without mutating shared slices, leaking credentials cross-origin, or overwriting
// ModelRewrite on cross-protocol fallback candidates.
func applyFastTierCandidateOverride(incomingProto string, candidates []resolvedUpstreamCandidate, fastModel, fastUpstreamURL string) []resolvedUpstreamCandidate {
	fastModel = strings.TrimSpace(fastModel)
	fastUpstreamURL = strings.TrimSpace(fastUpstreamURL)
	if fastModel == "" || len(candidates) == 0 {
		return candidates
	}
	if fastUpstreamURL != "" {
		// Strictly enforce same-origin at runtime: NEVER prepend a cross-origin candidate
		// carrying caller credentials or route api_key.
		if !sameUpstreamTargetOrigin(candidates[0].URL, fastUpstreamURL) {
			return candidates
		}
		out := make([]resolvedUpstreamCandidate, 0, 1+len(candidates))
		out = append(out, resolvedUpstreamCandidate{
			URL:            fastUpstreamURL,
			APIKey:         candidates[0].APIKey,
			ModelRewrite:   fastModel,
			TargetProtocol: candidates[0].TargetProtocol,
			Role:           "primary",
		})
		for _, c := range candidates {
			cp := c
			cp.Role = "fallback"
			out = append(out, cp)
		}
		return out
	}
	out := make([]resolvedUpstreamCandidate, len(candidates))
	for i, c := range candidates {
		cp := c
		if !isCrossProtocolCandidate(incomingProto, cp) {
			cp.ModelRewrite = fastModel
		}
		out[i] = cp
	}
	return out
}

// formatTierRoutedHeader formats an RFC 9110 ASCII-safe "<orig>-><fast>" diagnostic tag
// for X-Babel-Tier-Routed and ProxyLog.TierRouted.
func formatTierRoutedHeader(origModel, fastModel string) string {
	orig := sanitizeGuardHeaderToken(origModel)
	fast := sanitizeGuardHeaderToken(fastModel)
	if fast == "" {
		return ""
	}
	if orig == "" {
		orig = "unknown"
	}
	return orig + "->" + fast
}

func isHighReasoningEffort(raw any) bool {
	effort, ok := raw.(string)
	if !ok {
		return false
	}
	le := strings.ToLower(strings.TrimSpace(effort))
	return le == "high" || le == "xhigh" || le == "max"
}

func isGeminiThinkingConfigActive(tc map[string]any) bool {
	if len(tc) == 0 {
		return false
	}
	for _, budgetKey := range []string{"thinkingBudget", "thinking_budget"} {
		if b, ok := jsonNumberToInt(tc[budgetKey]); ok && b > 0 {
			return true
		}
	}
	for _, levelKey := range []string{"thinkingLevel", "thinking_level"} {
		if lvl, ok := tc[levelKey].(string); ok {
			ll := strings.ToLower(strings.TrimSpace(lvl))
			if ll != "" && ll != "off" && ll != "none" && ll != "disabled" {
				return true
			}
		}
	}
	for _, incKey := range []string{"includeThoughts", "include_thoughts"} {
		if inc, ok := tc[incKey].(bool); ok && inc {
			return true
		}
	}
	return false
}

func payloadRequestsDeepReasoning(payload map[string]any) bool {
	if thinking, ok := payload["thinking"].(map[string]any); ok {
		if tType, _ := thinking["type"].(string); strings.EqualFold(strings.TrimSpace(tType), "enabled") ||
			strings.EqualFold(strings.TrimSpace(tType), "adaptive") {
			return true
		}
	}
	if outCfg, ok := payload["output_config"].(map[string]any); ok {
		if isHighReasoningEffort(outCfg["effort"]) {
			return true
		}
	}
	if isHighReasoningEffort(payload["reasoning_effort"]) {
		return true
	}
	if reasoning, ok := payload["reasoning"].(map[string]any); ok {
		if isHighReasoningEffort(reasoning["effort"]) {
			return true
		}
	}
	// Gemini thinkingConfig / thinking_config (inside generationConfig/generation_config or top-level).
	for _, tcKey := range []string{"thinkingConfig", "thinking_config"} {
		if tc, ok := payload[tcKey].(map[string]any); ok && isGeminiThinkingConfigActive(tc) {
			return true
		}
	}
	for _, genKey := range []string{"generationConfig", "generation_config"} {
		if genCfg, ok := payload[genKey].(map[string]any); ok {
			for _, tcKey := range []string{"thinkingConfig", "thinking_config"} {
				if tc, ok := genCfg[tcKey].(map[string]any); ok && isGeminiThinkingConfigActive(tc) {
					return true
				}
			}
		}
	}
	return false
}

func isMultimodalContentBlock(bm map[string]any, depth int) bool {
	if len(bm) == 0 {
		return false
	}
	if rawType, ok := bm["type"].(string); ok {
		switch strings.ToLower(strings.TrimSpace(rawType)) {
		case "image_url", "input_audio", "file",
			"image", "document",
			"input_image", "input_file", "computer_screenshot":
			return true
		}
	}
	if bm["image_url"] != nil || bm["input_audio"] != nil || bm["file"] != nil ||
		bm["inlineData"] != nil || bm["inline_data"] != nil ||
		bm["fileData"] != nil || bm["file_data"] != nil {
		return true
	}
	if depth >= 2 {
		return false
	}
	if nested, ok := bm["content"].([]any); ok && contentSliceHasMultimodal(nested, depth+1) {
		return true
	}
	if nested, ok := bm["output"].([]any); ok && contentSliceHasMultimodal(nested, depth+1) {
		return true
	}
	for _, frKey := range []string{"functionResponse", "function_response"} {
		if fr, ok := bm[frKey].(map[string]any); ok {
			if parts, ok := fr["parts"].([]any); ok && contentSliceHasMultimodal(parts, depth+1) {
				return true
			}
		}
	}
	return false
}

func contentSliceHasMultimodal(items []any, depth int) bool {
	for _, raw := range items {
		bm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if isMultimodalContentBlock(bm, depth) {
			return true
		}
	}
	return false
}

func payloadContainsMultimodalContent(proto string, payload map[string]any) bool {
	switch proto {
	case "anthropic":
		if sysBlocks, ok := payload["system"].([]any); ok && contentSliceHasMultimodal(sysBlocks, 0) {
			return true
		}
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if blocks, ok := mm["content"].([]any); ok && contentSliceHasMultimodal(blocks, 0) {
					return true
				}
			}
		}
	case "responses":
		if inp, ok := payload["input"].([]any); ok && contentSliceHasMultimodal(inp, 0) {
			return true
		}
	case "gemini":
		for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
			if si, ok := payload[sysKey].(map[string]any); ok {
				if parts, ok := si["parts"].([]any); ok && contentSliceHasMultimodal(parts, 0) {
					return true
				}
			}
		}
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if parts, ok := cm["parts"].([]any); ok && contentSliceHasMultimodal(parts, 0) {
					return true
				}
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if parts, ok := mm["content"].([]any); ok && contentSliceHasMultimodal(parts, 0) {
					return true
				}
			}
		}
	}
	return false
}

func payloadHasActiveToolsOrForcedChoice(proto string, payload map[string]any) bool {
	// 1. Check whether tool_choice / toolConfig forces a tool invocation.
	if tc := payload["tool_choice"]; tc != nil {
		switch v := tc.(type) {
		case string:
			lv := strings.ToLower(strings.TrimSpace(v))
			if lv == "required" || lv == "any" {
				return true
			}
		case map[string]any:
			tType, _ := v["type"].(string)
			lt := strings.ToLower(strings.TrimSpace(tType))
			switch lt {
			case "any", "required", "tool", "function", "custom", "mcp":
				return true
			case "allowed_tools":
				if mode, ok := v["mode"].(string); ok {
					lm := strings.ToLower(strings.TrimSpace(mode))
					if lm == "required" || lm == "any" {
						return true
					}
				}
			}
			if name, ok := v["name"].(string); ok && strings.TrimSpace(name) != "" {
				return true
			}
			if fn, ok := v["function"].(map[string]any); ok && fn != nil {
				if name, ok := fn["name"].(string); ok && strings.TrimSpace(name) != "" {
					return true
				}
			}
		}
	}
	for _, cfgKey := range []string{"toolConfig", "tool_config"} {
		cfgMap, ok := payload[cfgKey].(map[string]any)
		if !ok {
			continue
		}
		for _, fcKey := range []string{"functionCallingConfig", "function_calling_config"} {
			fcMap, ok := cfgMap[fcKey].(map[string]any)
			if !ok {
				continue
			}
			mode, _ := fcMap["mode"].(string)
			lm := strings.ToUpper(strings.TrimSpace(mode))
			if lm == "ANY" {
				return true
			}
			if lm != "NONE" {
				for _, allowKey := range []string{"allowedFunctionNames", "allowed_function_names"} {
					if arr, ok := fcMap[allowKey].([]any); ok && len(arr) > 0 {
						return true
					}
				}
			}
		}
	}

	// 2. Check whether conversation history contains ANY tool calls or tool results.
	switch proto {
	case "anthropic":
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if blocks, ok := mm["content"].([]any); ok {
					for _, rawBlk := range blocks {
						bm, ok := rawBlk.(map[string]any)
						if !ok {
							continue
						}
						switch bt, _ := bm["type"].(string); bt {
						case "tool_use", "tool_result", "server_tool_use", "web_search_tool_result":
							return true
						}
					}
				}
			}
		}
	case "responses":
		if inp, ok := payload["input"].([]any); ok {
			for _, raw := range inp {
				im, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				switch it, _ := im["type"].(string); it {
				case "function_call", "function_call_output",
					"custom_tool_call", "custom_tool_call_output",
					"local_shell_call", "local_shell_call_output",
					"shell_call", "shell_call_output",
					"apply_patch_call", "apply_patch_call_output",
					"computer_call", "computer_call_output",
					"mcp_call", "web_search_call", "file_search_call":
					return true
				}
			}
		}
	case "gemini":
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if parts, ok := cm["parts"].([]any); ok {
					for _, rawPart := range parts {
						pm, ok := rawPart.(map[string]any)
						if !ok {
							continue
						}
						if pm["functionCall"] != nil || pm["function_call"] != nil ||
							pm["functionResponse"] != nil || pm["function_response"] != nil ||
							pm["executableCode"] != nil || pm["executable_code"] != nil ||
							pm["codeExecutionResult"] != nil || pm["code_execution_result"] != nil {
							return true
						}
					}
				}
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				if role == "tool" || role == "function" {
					return true
				}
				if tcs, ok := mm["tool_calls"].([]any); ok && len(tcs) > 0 {
					return true
				}
				if fnCall, ok := mm["function_call"].(map[string]any); ok && len(fnCall) > 0 {
					return true
				}
			}
		}
	}
	return false
}

func collectBoundedConversationText(proto string, payload map[string]any, maxBytes int) string {
	var b strings.Builder
	appendText := func(s string) {
		if b.Len() >= maxBytes {
			return
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(firstBoundedString(trimmed, maxBytes-b.Len()))
	}

	switch proto {
	case "anthropic":
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				if b.Len() >= maxBytes {
					break
				}
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				appendText(extractTextFromContentValue(mm["content"], maxBytes-b.Len()))
			}
		}
	case "responses":
		switch inp := payload["input"].(type) {
		case string:
			appendText(inp)
		case []any:
			for _, raw := range inp {
				if b.Len() >= maxBytes {
					break
				}
				im, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				appendText(extractTextFromContentValue(im["content"], maxBytes-b.Len()))
				if out, ok := im["output"]; ok {
					appendText(extractTextFromContentValue(out, maxBytes-b.Len()))
				}
			}
		}
	case "gemini":
		if contents, ok := payload["contents"].([]any); ok {
			for _, raw := range contents {
				if b.Len() >= maxBytes {
					break
				}
				cm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				appendText(extractGeminiPartsText(cm["parts"], maxBytes-b.Len()))
			}
		}
	default: // openai chat
		if msgs, ok := payload["messages"].([]any); ok {
			for _, raw := range msgs {
				if b.Len() >= maxBytes {
					break
				}
				mm, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				role, _ := mm["role"].(string)
				if role == "system" || role == "developer" {
					continue
				}
				appendText(extractTextFromContentValue(mm["content"], maxBytes-b.Len()))
			}
		}
	}
	return b.String()
}

func approxPayloadTokens(proto string, payload map[string]any) int {
	txt := collectBoundedConversationText(proto, payload, guardrailMaxScanBytes)
	if len(txt) == 0 {
		return 0
	}
	return (len(txt) + 2) / 3
}

func classifyPayloadHighComplexity(proto string, payload map[string]any) string {
	text := collectBoundedConversationText(proto, payload, guardrailMaxScanBytes)
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)

	// 1. Fenced code diffs / unified patches.
	if strings.Contains(text, "diff --git ") ||
		strings.Contains(text, "*** Begin Patch") ||
		strings.Contains(lower, "```diff") ||
		strings.Contains(lower, "```patch") ||
		(strings.Contains(text, "\n--- a/") && strings.Contains(text, "\n+++ b/")) ||
		(strings.HasPrefix(text, "--- a/") && strings.Contains(text, "\n+++ b/")) ||
		(strings.Contains(text, "\n@@ -") && strings.Contains(text, " @@")) {
		return "code_diff_detected"
	}

	// 2. Multi-file edits / large multi-block code changes & long stack traces in one linear line scan.
	fenceCount := 0
	stackFrames := 0
	fileHeaders := 0
	patchFileOps := 0
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "```") {
			fenceCount++
		}
		if strings.HasPrefix(line, "*** Update File:") || strings.HasPrefix(line, "*** Add File:") || strings.HasPrefix(line, "*** Delete File:") {
			patchFileOps++
		}
		lowLine := strings.ToLower(line)
		if strings.HasPrefix(lowLine, "file: ") || strings.HasPrefix(lowLine, "=== ") {
			fileHeaders++
		}
		// Detect stack trace frames across Python, JS/TS/Java/C#, Go, Rust.
		if isStackTraceFrameLine(line, lowLine) {
			stackFrames++
		}
	}
	if patchFileOps >= 2 || fenceCount >= 6 || fileHeaders >= 3 {
		return "multi_file_edit"
	}
	if stackFrames >= 4 {
		return "long_stack_trace"
	}
	return ""
}

func isStackTraceFrameLine(line, lowLine string) bool {
	// Python: File "/path/to/foo.py", line 42, in func
	if strings.HasPrefix(line, `File "`) && strings.Contains(line, `", line `) {
		return true
	}
	// JS / Node / Java / .NET: at func (/path/file.js:12:34) or at com.pkg.Cls.m(Cls.java:10)
	if strings.HasPrefix(lowLine, "at ") && (strings.Contains(line, ":") || strings.Contains(line, "(")) {
		return true
	}
	// Go stack frame: /path/file.go:123 +0x45 or pkg/file.go:123
	if strings.Contains(line, ".go:") && (strings.Contains(line, "+0x") || strings.HasPrefix(line, "/")) {
		return true
	}
	// Rust backtrace frame: "   3: app::module::fn" or "at src/main.rs:42:5"
	if strings.Contains(line, ".rs:") && strings.HasPrefix(lowLine, "at ") {
		return true
	}
	return false
}

// ==================== 4. Status, /healthz & HTTP API (/api/guardrails) ====================

// snapshotGuardrailStatus returns the complete live GuardrailStatusResponse.
func snapshotGuardrailStatus() GuardrailStatusResponse {
	now := proxyGuardrails.now()
	hourlySpend, dailySpend := currentGuardrailSpendsUSD(now)

	proxyGuardrails.mu.Lock()
	proxyGuardrails.ensureConfigLoadedLocked(false)
	gCfg := proxyGuardrails.guardrails
	tCfg := proxyGuardrails.tierRouting
	alertsTotal := proxyGuardrails.alertsTotal
	alerts := make([]GuardrailAlert, len(proxyGuardrails.recentAlerts))
	copy(alerts, proxyGuardrails.recentAlerts)
	proxyGuardrails.mu.Unlock()

	return GuardrailStatusResponse{
		Guardrails:     gCfg,
		TierRouting:    tCfg,
		HourlySpendUSD: hourlySpend,
		DailySpendUSD:  dailySpend,
		AlertsTotal:    alertsTotal,
		RecentAlerts:   alerts,
	}
}

// snapshotGuardrailHealthSummary returns compact guardrail telemetry for /healthz.
func snapshotGuardrailHealthSummary() GuardrailHealthSummary {
	now := proxyGuardrails.now()
	hourlySpend, dailySpend := currentGuardrailSpendsUSD(now)

	proxyGuardrails.mu.Lock()
	proxyGuardrails.ensureConfigLoadedLocked(false)
	tEnabled := proxyGuardrails.tierRouting.Enabled
	alertsTotal := proxyGuardrails.alertsTotal
	var latest *GuardrailAlert
	if len(proxyGuardrails.recentAlerts) > 0 {
		cp := proxyGuardrails.recentAlerts[0]
		latest = &cp
	}
	proxyGuardrails.mu.Unlock()

	return GuardrailHealthSummary{
		GuardrailAlertsTotal: alertsTotal,
		LatestGuardrailAlert: latest,
		HourlySpendUSD:       hourlySpend,
		DailySpendUSD:        dailySpend,
		TierRoutingEnabled:   tEnabled,
	}
}

// applyGuardrailHealthSummary merges guardrail health fields directly into a /healthz payload map.
func applyGuardrailHealthSummary(healthPayload map[string]any) {
	if healthPayload == nil {
		return
	}
	sum := snapshotGuardrailHealthSummary()
	healthPayload["guardrail_alerts_total"] = sum.GuardrailAlertsTotal
	if sum.LatestGuardrailAlert != nil {
		healthPayload["latest_guardrail_alert"] = sum.LatestGuardrailAlert
	}
	healthPayload["hourly_spend_usd"] = sum.HourlySpendUSD
	healthPayload["daily_spend_usd"] = sum.DailySpendUSD
	healthPayload["tier_routing_enabled"] = sum.TierRoutingEnabled
}

// handleAPIGuardrails serves GET /api/guardrails and POST /api/guardrails (auth-gated with BABEL_AUTH_TOKEN).
func handleAPIGuardrails(w http.ResponseWriter, r *http.Request) {
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Vary", "Authorization, X-Babel-Auth-Token")
	w.Header().Set("Cache-Control", "no-store")

	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(snapshotGuardrailStatus())
		return

	case http.MethodPost:
		bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxGuardrailsAPIRequestBytes+1))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": "读取请求体失败"})
			return
		}
		if len(bodyBytes) > maxGuardrailsAPIRequestBytes {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": "请求体超过大小上限"})
			return
		}
		var req guardrailsAPIUpdateRequest
		dec := json.NewDecoder(bytes.NewReader(bodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": "无效的 JSON 请求: " + err.Error()})
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": "请求体包含多余 JSON 数据"})
			return
		}

		action := strings.ToLower(strings.TrimSpace(req.Action))
		switch action {
		case "reset_alerts":
			proxyGuardrails.resetAlerts()
			_ = json.NewEncoder(w).Encode(snapshotGuardrailStatus())
			return
		case "reset_all":
			if _, _, err := proxyGuardrails.resetAll(true); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]string{"detail": "重置护栏配置失败: " + err.Error()})
				return
			}
			_ = json.NewEncoder(w).Encode(snapshotGuardrailStatus())
			return
		case "":
			if req.Guardrails == nil && req.TierRouting == nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"detail": "至少需要提供 guardrails、tier_routing 或 action 字段"})
				return
			}
			if _, _, err := proxyGuardrails.updateConfig(req.Guardrails, req.TierRouting, true); err != nil {
				status := http.StatusInternalServerError
				var valErr guardrailValidationError
				if errors.As(err, &valErr) {
					status = http.StatusBadRequest
				}
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
				return
			}
			_ = json.NewEncoder(w).Encode(snapshotGuardrailStatus())
			return
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"detail": fmt.Sprintf("不支持的 action %q（仅支持 reset_alerts / reset_all）", req.Action)})
			return
		}

	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET 与 POST"})
		return
	}
}

// ==================== Sanitization Helpers ====================

func normalizeGuardProtocol(proto string) string {
	p := strings.ToLower(strings.TrimSpace(proto))
	switch p {
	case "anthropic", "responses", "gemini", "openai":
		return p
	default:
		return "openai"
	}
}

func sanitizeGuardLabel(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	n := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func sanitizeGuardDetail(raw string, maxRunes int) string {
	return sanitizeGuardLabel(raw, maxRunes)
}

func sanitizeGuardHeaderToken(raw string) string {
	clean := sanitizeGuardLabel(raw, 96)
	if clean == "" {
		return ""
	}
	if isPrintableASCII(clean) && !strings.ContainsAny(clean, " \t;,") {
		return clean
	}
	return url.PathEscape(clean)
}

func sanitizeGuardHeaderValue(raw string) string {
	clean := sanitizeGuardLabel(raw, 256)
	if clean == "" {
		return ""
	}
	if isPrintableASCII(clean) {
		return clean
	}
	return url.PathEscape(clean)
}

// parseGuardBoolToggle parses "on"/"off"/"true"/"false"/"1"/"0" for CLI flags.
func parseGuardBoolToggle(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1", "yes", "enable", "enabled":
		return true, nil
	case "off", "false", "0", "no", "disable", "disabled":
		return false, nil
	default:
		return false, fmt.Errorf("无效开关值 %q（仅支持 on / off）", raw)
	}
}

// formatGuardBudgetLimit formats a USD limit cleanly for CLI display.
func formatGuardBudgetLimit(limit float64) string {
	if limit <= 0 {
		return cliText("不限", "unlimited")
	}
	return "$" + strconv.FormatFloat(limit, 'f', 4, 64)
}
