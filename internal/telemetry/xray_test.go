package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestXRayTrackerRingBufferAndTimeWindows(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tracker := NewXRayTracker(3)

	// Record 4 events into a capacity-3 ring: oldest (8d ago) is evicted.
	tracker.Record(XRayEvent{
		Timestamp:   now.Add(-8 * 24 * time.Hour),
		Protocol:    "anthropic",
		Model:       "claude-sonnet-4-5",
		TotalTokens: 99999,
		Composition: XRayComposition{Conversation: 99999},
	})
	tracker.Record(XRayEvent{
		Timestamp:   now.Add(-3 * 24 * time.Hour), // inside 7d only
		Protocol:    "anthropic",
		Model:       "claude-sonnet-4-5",
		TotalTokens: 1000,
		SavedTokens: 200,
		Composition: XRayComposition{SystemPrompt: 400, Conversation: 600},
	})
	tracker.Record(XRayEvent{
		Timestamp:   now.Add(-5 * time.Hour), // inside 24h & 7d
		Protocol:    "openai",
		Model:       "gpt-5",
		TotalTokens: 2000,
		SavedTokens: 500,
		Composition: XRayComposition{ToolSchemas: 1200, Conversation: 800},
	})
	tracker.Record(XRayEvent{
		Timestamp:   now.Add(-15 * time.Minute), // inside 1h, 24h, 7d
		Protocol:    "responses",
		Model:       "gpt-5-codex",
		TotalTokens: 3000,
		SavedTokens: 900,
		Composition: XRayComposition{FileReads: 2000, ShellLogs: 1000},
	})

	if got := tracker.Len(); got != 3 {
		t.Fatalf("ring len = %d, want 3", got)
	}

	r1h := tracker.Snapshot("1h", now)
	if r1h.Range != "1h" || r1h.RequestsAnalyzed != 1 || r1h.TotalTokens != 3000 || r1h.SavedTokens != 900 {
		t.Fatalf("1h snapshot mismatch: %+v", r1h)
	}
	if r1h.Composition.FileReads != 2000 || r1h.Composition.ShellLogs != 1000 {
		t.Fatalf("1h composition mismatch: %+v", r1h.Composition)
	}

	r24h := tracker.Snapshot("24h", now)
	if r24h.Range != "24h" || r24h.RequestsAnalyzed != 2 || r24h.TotalTokens != 5000 || r24h.SavedTokens != 1400 {
		t.Fatalf("24h snapshot mismatch: %+v", r24h)
	}

	r7d := tracker.Snapshot("7d", now)
	if r7d.Range != "7d" || r7d.RequestsAnalyzed != 3 || r7d.TotalTokens != 6000 || r7d.SavedTokens != 1600 {
		t.Fatalf("7d snapshot mismatch: %+v", r7d)
	}

	// Default range falls back to 24h.
	rDef := tracker.Snapshot("", now)
	if rDef.Range != "24h" || rDef.RequestsAnalyzed != 2 {
		t.Fatalf("default range snapshot mismatch: %+v", rDef)
	}
}

func TestXRayAggregationSortingAndRecommendations(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tracker := NewXRayTracker(200)

	// 6 turns with zombie mcp__playwright (22 tools, 8400 tok/turn -> 50400 total & wasted),
	// active mcp__github (4 tools, 2 called across turns), repeated reads of babel-go/proxy.go (7x),
	// cold passthrough on 2 turns, and heavy shell logs.
	for i := 0; i < 6; i++ {
		calledGH := []string{"mcp__github__list_issues"}
		if i%2 == 1 {
			calledGH = []string{"mcp__github__get_pr"}
		}
		readCount := int64(1)
		if i == 5 {
			readCount = 2 // total = 7 reads
		}
		tracker.Record(XRayEvent{
			Timestamp:       now.Add(-time.Duration(60-i*5) * time.Minute),
			Protocol:        "anthropic",
			Model:           "claude-sonnet-4-5",
			TotalTokens:     30000,
			SavedTokens:     10000,
			ColdPassthrough: i < 2,
			Composition: XRayComposition{
				SystemPrompt: 4000,
				ToolSchemas:  10400,
				FileReads:    5200,
				ShellLogs:    8400,
				Conversation: 2000,
			},
			MCPServers: []XRayMCPServerSample{
				{
					Server:       "mcp__playwright",
					DefinedTools: 22,
					CallCount:    0,
					Tokens:       8400,
				},
				{
					Server:           "mcp__github",
					DefinedToolNames: []string{"mcp__github__list_issues", "mcp__github__get_pr", "mcp__github__create_issue", "mcp__github__merge_pr"},
					CalledToolNames:  calledGH,
					CallCount:        1,
					Tokens:           1200,
				},
				{
					Server:       "builtin",
					DefinedTools: 10,
					CallCount:    0,
					Tokens:       800,
				},
			},
			FileReads: []XRayFileReadSample{
				{
					Path:        "babel-go/proxy.go",
					ReadCount:   readCount,
					TotalTokens: 5200,
					SavedTokens: 3000,
				},
			},
		})
	}

	rep := tracker.Snapshot("24h", now)
	if rep.RequestsAnalyzed != 6 || rep.TotalTokens != 180000 || rep.SavedTokens != 60000 {
		t.Fatalf("totals mismatch: %+v", rep)
	}
	if len(rep.MCPServers) != 3 {
		t.Fatalf("expected 3 mcp servers, got %d: %+v", len(rep.MCPServers), rep.MCPServers)
	}
	topSrv := rep.MCPServers[0]
	if topSrv.Server != "mcp__playwright" || !topSrv.IsZombie || topSrv.DefinedTools != 22 ||
		topSrv.CalledTools != 0 || topSrv.UnusedTools != 22 || topSrv.AvgTokensPerTurn != 8400 ||
		topSrv.TotalTokens != 50400 || topSrv.WastedTokens != 50400 {
		t.Fatalf("unexpected top MCP server: %+v", topSrv)
	}

	// Verify union of called tools on mcp__github: 2 distinct called out of 4 defined -> 2 unused, not zombie.
	var gh *XRayMCPServer
	var builtin *XRayMCPServer
	for i := range rep.MCPServers {
		switch rep.MCPServers[i].Server {
		case "mcp__github":
			gh = &rep.MCPServers[i]
		case "builtin":
			builtin = &rep.MCPServers[i]
		}
	}
	if gh == nil || gh.IsZombie || gh.DefinedTools != 4 || gh.CalledTools != 2 || gh.UnusedTools != 2 || gh.CallCount != 6 || gh.WastedTokens != 3600 {
		t.Fatalf("unexpected mcp__github aggregation: %+v", gh)
	}
	if builtin == nil || builtin.IsZombie {
		t.Fatalf("builtin must never be flagged as zombie MCP server: %+v", builtin)
	}

	if len(rep.FileHotspots) != 1 {
		t.Fatalf("expected 1 file hotspot, got %+v", rep.FileHotspots)
	}
	hot := rep.FileHotspots[0]
	if hot.Path != "babel-go/proxy.go" || hot.ReadCount != 7 || hot.TotalTokens != 31200 || hot.SavedTokens != 18000 || hot.RemainingTokens != 13200 {
		t.Fatalf("unexpected file hotspot: %+v", hot)
	}

	// Verify all 4 recommendation categories are generated and builtin is NOT recommended for disable.
	cats := make(map[string]XRayRecommendation)
	for _, rec := range rep.Recommendations {
		cats[rec.Category] = rec
		if strings.Contains(rec.ID, "builtin") {
			t.Fatalf("unexpected disable recommendation for builtin: %+v", rec)
		}
	}
	if rec, ok := cats["mcp_zombie"]; !ok || rec.ID != "disable-zombie-mcp:mcp__playwright" || rec.Severity != "high" || rec.EstSavedTokensPerTurn != 8400 {
		t.Fatalf("missing/invalid mcp_zombie recommendation: %+v", cats["mcp_zombie"])
	}
	if rec, ok := cats["file_reread"]; !ok || rec.ID != "file-reread:babel-go/proxy.go" {
		t.Fatalf("missing/invalid file_reread recommendation: %+v", cats["file_reread"])
	}
	if rec, ok := cats["cold_passthrough"]; !ok || rec.ActionCommand != "babel prewarm" {
		t.Fatalf("missing/invalid cold_passthrough recommendation: %+v", cats["cold_passthrough"])
	}
	if rec, ok := cats["shell_bloat"]; !ok || rec.Severity != "high" {
		t.Fatalf("missing/invalid shell_bloat recommendation: %+v", cats["shell_bloat"])
	}

	// Verify exact JSON contract keys (non-nil slices and snake_case keys).
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal generic: %v", err)
	}
	for _, key := range []string{
		"range", "requests_analyzed", "total_tokens", "saved_tokens",
		"composition", "mcp_servers", "file_hotspots", "recommendations", "updated_at",
	} {
		if _, ok := generic[key]; !ok {
			t.Fatalf("missing required JSON key %q in %s", key, string(raw))
		}
	}
}

func TestXRayTrackerCapsTop20(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	tracker := NewXRayTracker(100)
	servers := make([]XRayMCPServerSample, 0, 28)
	files := make([]XRayFileReadSample, 0, 28)
	for i := 0; i < 28; i++ {
		servers = append(servers, XRayMCPServerSample{
			Server:       "mcp__srv" + string(rune('a'+(i%26))) + string(rune('0'+(i/26))),
			DefinedTools: 5,
			Tokens:       int64((i + 1) * 100),
		})
		files = append(files, XRayFileReadSample{
			Path:        "pkg/file_" + string(rune('a'+(i%26))) + string(rune('0'+(i/26))) + ".go",
			ReadCount:   1,
			TotalTokens: int64((i + 1) * 50),
		})
	}
	tracker.Record(XRayEvent{
		Timestamp:   now.Add(-time.Minute),
		TotalTokens: 100000,
		MCPServers:  servers,
		FileReads:   files,
	})
	rep := tracker.Snapshot("24h", now)
	if len(rep.MCPServers) != 20 {
		t.Fatalf("mcp_servers cap = %d, want 20", len(rep.MCPServers))
	}
	if len(rep.FileHotspots) != 20 {
		t.Fatalf("file_hotspots cap = %d, want 20", len(rep.FileHotspots))
	}
	if rep.MCPServers[0].WastedTokens < rep.MCPServers[19].WastedTokens {
		t.Fatalf("mcp_servers not sorted desc")
	}
	if rep.FileHotspots[0].TotalTokens < rep.FileHotspots[19].TotalTokens {
		t.Fatalf("file_hotspots not sorted desc")
	}
}

func TestXRayTrackerPersistenceAtomicAndSymlinkReject(t *testing.T) {
	dir := t.TempDir()
	snapPath := filepath.Join(dir, "xray_snapshot.json")
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	t1 := NewXRayTracker(50)
	t1.Record(XRayEvent{
		Timestamp:   now.Add(-10 * time.Minute),
		Protocol:    "anthropic",
		Model:       "claude-sonnet-4-5",
		TotalTokens: 8000,
		SavedTokens: 3200,
		Composition: XRayComposition{SystemPrompt: 2000, ToolSchemas: 4000, FileReads: 2000},
		MCPServers:  []XRayMCPServerSample{{Server: "mcp__linear", DefinedTools: 8, Tokens: 4000}},
		FileReads:   []XRayFileReadSample{{Path: "babel-go/proxy.go", ReadCount: 3, TotalTokens: 2000, SavedTokens: 800}},
	})
	t1.ScheduleSave(snapPath, 20*time.Millisecond)
	if err := t1.Flush(snapPath); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}

	t2 := NewXRayTracker(50)
	if err := t2.Load(snapPath); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	rep := t2.Snapshot("1h", now)
	if rep.RequestsAnalyzed != 1 || rep.TotalTokens != 8000 || rep.SavedTokens != 3200 || len(rep.MCPServers) != 1 || len(rep.FileHotspots) != 1 {
		t.Fatalf("reloaded snapshot mismatch: %+v", rep)
	}

	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(dir, "link_xray.json")
		if err := os.Symlink(snapPath, linkPath); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if err := t1.Save(linkPath); err == nil {
			t.Fatalf("expected Save to reject symlink")
		}
		if err := t2.Load(linkPath); err == nil {
			t.Fatalf("expected Load to reject symlink")
		}
	}
}

func TestXRayTrackerConcurrencyRace(t *testing.T) {
	tracker := NewXRayTracker(64)
	snapPath := filepath.Join(t.TempDir(), "xray_race.json")
	defer tracker.CancelPendingSave()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				tracker.Record(XRayEvent{
					Protocol:    "openai",
					Model:       "gpt-5",
					TotalTokens: 1000,
					SavedTokens: 300,
					Composition: XRayComposition{ToolSchemas: 600, Conversation: 400},
					MCPServers:  []XRayMCPServerSample{{Server: "mcp__test", DefinedTools: 4, Tokens: 600}},
				})
				if i%10 == 0 {
					tracker.ScheduleSave(snapPath, 5*time.Millisecond)
					_ = tracker.Snapshot("24h", time.Now())
				}
			}
		}(g)
	}
	wg.Wait()
	if err := tracker.Flush(snapPath); err != nil {
		t.Fatalf("Flush after concurrent writes: %v", err)
	}
	if tracker.Len() != 64 {
		t.Fatalf("expected ring capped at 64, got %d", tracker.Len())
	}
}
