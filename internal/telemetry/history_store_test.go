package telemetry

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMemoryHistoryStoreQueryCasePreservingFiltersAndPersistence(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	store := NewMemoryHistoryStore(50)

	records := []HistoryRecord{
		{
			ID:            "h-1",
			UnixTS:        now.Add(-2 * time.Hour).Unix(),
			Source:        "Proxy",
			Protocol:      "Anthropic",
			ClientName:    "Claude Code",
			UpstreamModel: "Claude-Sonnet-4-5",
			Decision:      "  ADOPTED  ",
			ReasonLabel:   "缓存命中",
			ReasonDetail:  "Prompt Café match",
		},
		{
			ID:            "h-2",
			UnixTS:        now.Add(-30 * time.Minute).Unix(),
			Source:        "proxy",
			Protocol:      "OpenAI",
			ClientName:    "Codex CLI",
			UpstreamModel: "GPT-4o",
			Decision:      "BYPASS",
			ReasonLabel:   "原文透传",
		},
		{
			ID:            "h-3",
			UnixTS:        now.Add(-20 * time.Minute).Unix(),
			Source:        "Compile",
			Protocol:      "Custom-Proto",
			ClientName:    "Workbench",
			UpstreamModel: "DeepSeek-Chat",
			Decision:      "Custom_Decision",
			ReasonLabel:   "本地压缩",
		},
		{
			ID:            "h-4",
			UnixTS:        now.Add(-10 * time.Minute).Unix(),
			Source:        "proxy",
			Protocol:      "gemini",
			ClientName:    "Gemini CLI",
			UpstreamModel: "gemini-2.5-pro",
			Decision:      "dry_run_would_adopt",
		},
		{
			ID:            "h-5",
			UnixTS:        now.Add(-5 * time.Minute).Unix(),
			Source:        "proxy",
			Protocol:      "responses",
			ClientName:    "Codex",
			UpstreamModel: "gpt-5.4",
			Decision:      "canceled",
		},
	}
	for _, r := range records {
		if err := store.Append(r); err != nil {
			t.Fatalf("Append(%s): %v", r.ID, err)
		}
	}

	// 1. Standard protocol + decision match preserves original casing on display fields.
	got, total, filtered := store.Query(HistoryFilter{
		Source:   "PROXY",
		Protocol: "ANTHROPIC",
		Decision: "adopted",
		Range:    "24h",
	}, now)
	if total != 5 || filtered != 1 || len(got) != 1 {
		t.Fatalf("anthropic adopted query: total=%d filtered=%d len=%d", total, filtered, len(got))
	}
	if got[0].ID != "h-1" || got[0].Source != "Proxy" || got[0].Protocol != "Anthropic" ||
		got[0].ClientName != "Claude Code" || got[0].Decision != "  ADOPTED  " {
		t.Fatalf("display fields casing altered: %+v", got[0])
	}

	// 2. Decision groups: kept_original includes BYPASS, dry_run includes dry_run_would_adopt, upstream_error includes canceled.
	gotKept, _, filtKept := store.Query(HistoryFilter{Decision: "kept_original"}, now)
	if filtKept != 1 || len(gotKept) != 1 || gotKept[0].ID != "h-2" {
		t.Fatalf("kept_original group mismatch: filt=%d got=%+v", filtKept, gotKept)
	}
	gotBypass, _, filtBypass := store.Query(HistoryFilter{Decision: "bypass"}, now)
	if filtBypass != 1 || len(gotBypass) != 1 || gotBypass[0].ID != "h-2" {
		t.Fatalf("explicit bypass mismatch: filt=%d got=%+v", filtBypass, gotBypass)
	}
	gotDry, _, filtDry := store.Query(HistoryFilter{Decision: "dry_run"}, now)
	if filtDry != 1 || len(gotDry) != 1 || gotDry[0].ID != "h-4" {
		t.Fatalf("dry_run group mismatch: filt=%d got=%+v", filtDry, gotDry)
	}
	gotErr, _, filtErr := store.Query(HistoryFilter{Decision: "upstream_error"}, now)
	if filtErr != 1 || len(gotErr) != 1 || gotErr[0].ID != "h-5" {
		t.Fatalf("upstream_error group mismatch: filt=%d got=%+v", filtErr, gotErr)
	}

	// 3. Non-standard custom protocol/decision and case-insensitive ASCII + Unicode free-text queries.
	gotCustom, _, filtCustom := store.Query(HistoryFilter{
		Source:   "compile",
		Protocol: "custom-proto",
		Decision: "custom_decision",
	}, now)
	if filtCustom != 1 || len(gotCustom) != 1 || gotCustom[0].ID != "h-3" || gotCustom[0].Protocol != "Custom-Proto" {
		t.Fatalf("custom filter mismatch: filt=%d got=%+v", filtCustom, gotCustom)
	}
	gotASCIIQ, _, _ := store.Query(HistoryFilter{Query: "CODEX cli"}, now)
	if len(gotASCIIQ) != 1 || gotASCIIQ[0].ID != "h-2" {
		t.Fatalf("ASCII search mismatch: %+v", gotASCIIQ)
	}
	gotUniQ, _, _ := store.Query(HistoryFilter{Query: "café"}, now)
	if len(gotUniQ) != 1 || gotUniQ[0].ID != "h-1" {
		t.Fatalf("Unicode search mismatch: %+v", gotUniQ)
	}

	// 4. Range 1h excludes h-1 (-2h).
	got1h, _, filt1h := store.Query(HistoryFilter{Range: "1h"}, now)
	if filt1h != 4 || len(got1h) != 4 {
		t.Fatalf("1h range mismatch: filt=%d len=%d", filt1h, len(got1h))
	}

	// 5. Save -> Load rebuilds compact keys cleanly and produces identical query results.
	path := filepath.Join(t.TempDir(), "history-store.json")
	if err := store.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded := NewMemoryHistoryStore(50)
	if err := reloaded.Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	gotReload, totalReload, filtReload := reloaded.Query(HistoryFilter{
		Protocol: "anthropic",
		Decision: "adopted",
	}, now)
	if totalReload != 5 || filtReload != 1 || len(gotReload) != 1 || gotReload[0].ID != "h-1" {
		t.Fatalf("reloaded query mismatch: total=%d filt=%d got=%+v", totalReload, filtReload, gotReload)
	}

	// 6. Eviction at maxRecords keeps keys/records/idIndex in sync.
	small := NewMemoryHistoryStore(5)
	for i := 0; i < 12; i++ {
		proto := "openai"
		if i%2 == 0 {
			proto = "anthropic"
		}
		_ = small.Append(HistoryRecord{
			ID:       "ev-" + string(rune('a'+i)),
			UnixTS:   now.Unix() + int64(i),
			Source:   "proxy",
			Protocol: proto,
			Decision: "adopted",
		})
	}
	evGot, evTot, evFilt := small.Query(HistoryFilter{Protocol: "anthropic"}, now)
	if evTot != 5 || evFilt != 2 || len(evGot) != 2 {
		t.Fatalf("post-eviction query mismatch: total=%d filt=%d got=%+v", evTot, evFilt, evGot)
	}
}
