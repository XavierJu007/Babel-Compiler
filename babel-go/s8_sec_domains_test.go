package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestS8SecUpgradeTarGzGzipBombAndMaxEntries(t *testing.T) {
	tmp := t.TempDir()

	// 1. Reproduce 273 KB -> 264 MiB gzip-bomb (single oversized junk entry before babel).
	bombPath := filepath.Join(tmp, "bomb-single.tar.gz")
	{
		f, err := os.Create(bombPath)
		if err != nil {
			t.Fatal(err)
		}
		gzw, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		tw := tar.NewWriter(gzw)
		const bombSize = 264 << 20 // 264 MiB > 256 MiB upgradeDownloadLimit
		if err := tw.WriteHeader(&tar.Header{
			Name:     "junk.txt",
			Mode:     0644,
			Size:     bombSize,
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		zeros := make([]byte, 1<<20)
		for rem := int64(bombSize); rem > 0; rem -= int64(len(zeros)) {
			if _, err := tw.Write(zeros); err != nil {
				t.Fatal(err)
			}
		}
		binPayload := []byte("#!/bin/sh\necho ok\n")
		if err := tw.WriteHeader(&tar.Header{
			Name:     "babel",
			Mode:     0755,
			Size:     int64(len(binPayload)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(binPayload); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t0 := time.Now()
	_, err := extractBinaryFromTarGz(bombPath, "babel")
	elapsed := time.Since(t0)
	if err == nil {
		t.Fatal("expected gzip-bomb tar.gz to be rejected, got nil error")
	}
	if !strings.Contains(err.Error(), "decompressed size limit") {
		t.Fatalf("expected decompressed size limit error, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("gzip-bomb rejection took too long: %v", elapsed)
	}

	// 2. Cumulative multi-entry bomb: 5 x 64 MiB = 320 MiB > 256 MiB (each entry <= limit).
	multiBombPath := filepath.Join(tmp, "bomb-multi.tar.gz")
	{
		f, err := os.Create(multiBombPath)
		if err != nil {
			t.Fatal(err)
		}
		gzw, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
		if err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		tw := tar.NewWriter(gzw)
		zeros := make([]byte, 1<<20)
		for i := 0; i < 5; i++ {
			const partSize = 64 << 20
			if err := tw.WriteHeader(&tar.Header{
				Name:     fmt.Sprintf("junk-%d.bin", i),
				Mode:     0644,
				Size:     partSize,
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatal(err)
			}
			for rem := int64(partSize); rem > 0; rem -= int64(len(zeros)) {
				if _, err := tw.Write(zeros); err != nil {
					t.Fatal(err)
				}
			}
		}
		binPayload := []byte("#!/bin/sh\necho ok\n")
		if err := tw.WriteHeader(&tar.Header{
			Name:     "babel",
			Mode:     0755,
			Size:     int64(len(binPayload)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(binPayload); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := extractBinaryFromTarGz(multiBombPath, "babel"); err == nil || !strings.Contains(err.Error(), "decompressed size limit") {
		t.Fatalf("expected cumulative decompressed size limit error, got: %v", err)
	}

	// 3. Tar entry flood (> upgradeMaxTarEntries empty headers).
	manyEntriesPath := filepath.Join(tmp, "many-entries.tar.gz")
	{
		var buf bytes.Buffer
		gzw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gzw)
		for i := 0; i < upgradeMaxTarEntries+2; i++ {
			if err := tw.WriteHeader(&tar.Header{
				Name:     fmt.Sprintf("e/%05d.txt", i),
				Mode:     0644,
				Size:     0,
				Typeflag: tar.TypeReg,
			}); err != nil {
				t.Fatal(err)
			}
		}
		_ = tw.Close()
		_ = gzw.Close()
		if err := os.WriteFile(manyEntriesPath, buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := extractBinaryFromTarGz(manyEntriesPath, "babel"); err == nil || !strings.Contains(err.Error(), "maximum entry count") {
		t.Fatalf("expected maximum entry count error, got: %v", err)
	}
}

func TestS8SecSemverAntisymmetryTransitivityAndSpec(t *testing.T) {
	// Invalid SemVer inputs per SemVer 2.0.0 §2 & §9 (leading zeroes in numeric IDs, +/- signs, bad chars).
	invalid := []string{
		"1.2.3-01",
		"1.2.3-00",
		"1.2.3-rc.01",
		"01.2.3",
		"1.02.3",
		"1.2.03",
		"v+1.2.3",
		"v1.-2.3",
		"1.2.3-",
		"1.2.3-a..b",
		"1.2.3-rc_1",
	}
	for _, bad := range invalid {
		if cmp, ok := compareSemver(bad, "1.2.3"); ok || cmp != 0 {
			t.Fatalf("expected invalid semver %q to fail, got (%d,%v)", bad, cmp, ok)
		}
		if cmp, ok := compareSemver("1.2.3", bad); ok || cmp != 0 {
			t.Fatalf("expected invalid semver %q (rhs) to fail, got (%d,%v)", bad, cmp, ok)
		}
	}

	// Strictly ascending canonical SemVer order (verifies numeric vs alphanumeric, -1, >int64, 01a).
	ordered := []string{
		"0.0.0-0",
		"1.2.3-0",
		"1.2.3-1",
		"1.2.3-2",
		"1.2.3-10",
		"1.2.3-99999999999999999999999999",
		"1.2.3-999999999999999999999999990",
		"1.2.3--1",
		"1.2.3-01a",
		"1.2.3-alpha",
		"1.2.3-alpha.1",
		"1.2.3-alpha.beta",
		"1.2.3-beta",
		"1.2.3-rc.1",
		"1.2.3",
		"v1.2.4",
		"v1.10.0",
		"v2.0.0",
		"99999999999999999999999999.0.0",
	}
	for i := range ordered {
		if cmp, ok := compareSemver(ordered[i], ordered[i]); !ok || cmp != 0 {
			t.Fatalf("reflexivity failed for %q: (%d,%v)", ordered[i], cmp, ok)
		}
		for j := i + 1; j < len(ordered); j++ {
			ab, okAB := compareSemver(ordered[i], ordered[j])
			ba, okBA := compareSemver(ordered[j], ordered[i])
			if !okAB || !okBA || ab != -1 || ba != 1 {
				t.Fatalf("ordering/antisymmetry failed for (%q, %q): ab=(%d,%v) ba=(%d,%v)",
					ordered[i], ordered[j], ab, okAB, ba, okBA)
			}
		}
	}
}

func TestS8SecSSRFIPv6EmbeddedMetadataAndTrailingDots(t *testing.T) {
	blockedURLs := []string{
		"https://[64:ff9b::169.254.169.254]/latest/meta-data/",
		"https://[64:ff9b::100.100.100.200]/latest/meta-data/",
		"https://[64:ff9b::192.0.0.192]/",
		"https://[64:ff9b::0.0.0.0]/",
		"https://[64:ff9b::255.255.255.255]/",
		"https://[64:ff9b:1::169.254.169.254]/latest/meta-data/",
		"https://[64:ff9b:1:abcd::169.254.169.254]/",
		"https://[64:ff9b:1:a9fe:a9fe::]/",
		"https://[64:ff9b:1::a9:fea9:fe00:0]/",
		"https://[::ffff:0:169.254.169.254]/latest/meta-data/",
		"https://[::ffff:0:100.100.100.200]/",
		"https://[2002:a9fe:a9fe::1]/",
		"https://[::169.254.169.254]/",
		"https://[::ffff:169.254.169.254]/",
		"https://169.254.169.254../latest/meta-data/",
		"https://169.254.169.254.../",
		"https://127.0.0.1../",
	}
	for _, rawURL := range blockedURLs {
		if err := validateOutboundURL(rawURL); err == nil {
			t.Fatalf("validateOutboundURL(%q) unexpectedly succeeded; want SSRF rejection", rawURL)
		}
	}

	// Direct isBlockedOutboundAddr checks on IPv6-embedded metadata vs allowed addresses.
	for _, ipStr := range []string{
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::169.254.169.254",
		"::ffff:0:169.254.169.254",
		"2002:a9fe:a9fe::1",
		"::169.254.169.254",
		"::ffff:169.254.169.254",
	} {
		addr := netip.MustParseAddr(ipStr)
		if !isBlockedOutboundAddr(addr) {
			t.Fatalf("isBlockedOutboundAddr(%s) = false, want true", ipStr)
		}
	}

	allowedURLs := []string{
		"https://[64:ff9b::8.8.8.8]/v1",
		"https://[64:ff9b:1::10.0.0.1]/v1",
		"https://[::ffff:0:8.8.8.8]/v1",
		"https://[2002:0808:0808::1]/v1",
	}
	for _, rawURL := range allowedURLs {
		if err := validateOutboundURL(rawURL); err != nil {
			t.Fatalf("validateOutboundURL(%q) unexpectedly rejected legitimate HTTPS IPv6 target: %v", rawURL, err)
		}
	}
}

func TestS8SecSecretRedactionUnicodeFoldParity(t *testing.T) {
	refRedact := func(text string) string {
		res := text
		for _, p := range secretPatterns {
			res = p.re.ReplaceAllString(res, p.repl)
		}
		return res
	}
	cases := []string{
		"api_key=se\u017fword",
		"api_key=my\u212aey123",
		"Bearer abcd\u212aefghijkl",
		"Bearer abcd\u017fefghijkl",
		"password=\"\u017f\u017f\u017f\u017f\u017f\u017f\"",
		"Authorization: Bearer \u212a\u212a\u212a\u212a\u212a\u212a\u017f\u017f\u017f\u017f\u017f\u017f",
	}
	for _, tc := range cases {
		got := redactSecrets(tc)
		want := refRedact(tc)
		if got != want {
			t.Fatalf("redactSecrets(%q) = %q, want pure-regex %q", tc, got, want)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("expected secret in %q to be redacted, got %q", tc, got)
		}
	}
}

func TestS8SecDomainPackHardening(t *testing.T) {
	isolateDomainIntegration(t)

	// 1. Reject "auto" and Windows reserved device names in validDomainName and POST /api/domains.
	reserved := []string{
		"auto", "con", "prn", "aux", "nul",
		"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9",
	}
	for _, name := range reserved {
		if validDomainName(name) {
			t.Fatalf("validDomainName(%q) = true, want false", name)
		}
		pack := DomainPack{
			SchemaVersion: domainSchemaVersion,
			Name:          name,
			Label:         "Reserved test",
			Version:       1,
			Entries: []DomainEntry{{
				ID:        "e1",
				Canonical: "rule",
				UseWhen:   []string{"always"},
			}},
		}
		sendDomainAPI(t, http.MethodPost, "/api/domains", map[string]any{
			"action": "save",
			"scope":  "workspace",
			"domain": pack,
		}, http.StatusBadRequest)
	}

	// 2. Case-folding collision on macOS/Windows: stale Finance.json replaced cleanly by finance.json.
	ws := t.TempDir()
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevDir) })

	if err := os.MkdirAll(workspaceDomainsDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceDomainsDir(), "Finance.json"), []byte(`{"stale":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	financePack := DomainPack{
		SchemaVersion: domainSchemaVersion,
		Name:          "finance",
		Label:         "Finance Rules",
		Version:       1,
		Entries: []DomainEntry{{
			ID:        "ledger",
			Canonical: "Ledger Invariants",
			Triggers:  []string{"ledger"},
			UseWhen:   []string{"when reconciling ledger totals"},
		}},
	}
	resp := sendDomainAPI(t, http.MethodPost, "/api/domains", map[string]any{
		"action": "save",
		"scope":  "workspace",
		"domain": financePack,
	}, http.StatusOK)
	if warningRaw, hasWarn := resp["warning"]; hasWarn {
		t.Fatalf("expected zero reload warning after replacing Finance.json -> finance.json, got %s", warningRaw)
	}
	// Verify exact lowercase directory entry on disk (critical on case-insensitive APFS/NTFS).
	dirEntries, err := os.ReadDir(workspaceDomainsDir())
	if err != nil {
		t.Fatal(err)
	}
	foundLower := false
	for _, de := range dirEntries {
		if de.Name() == "Finance.json" {
			t.Fatal("stale uppercase Finance.json survived saveDomain")
		}
		if de.Name() == "finance.json" {
			foundLower = true
		}
	}
	if !foundLower {
		t.Fatalf("expected exact lowercase finance.json in %v", dirEntries)
	}
	var count int
	var domains []DomainPack
	if err := json.Unmarshal(resp["count"], &count); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(resp["domains"], &domains); err != nil {
		t.Fatal(err)
	}
	if count != len(domains) {
		t.Fatalf("non-atomic domain API response: count=%d len(domains)=%d", count, len(domains))
	}
	if _, err := resolveDomainPacks("standard", []string{"finance"}); err != nil {
		t.Fatalf("saved finance pack failed to resolve: %v", err)
	}

	// 3. English-only guidance emits ZERO Han runes and omits all-Han entries with no non-Han ID.
	allHanEntry := DomainEntry{
		ID:        "全中文标识",
		Canonical: "全中文规范",
		Triggers:  []string{"triggerword"},
		UseWhen:   []string{"仅在中文语境使用"},
	}
	if sn, sz := formatDomainEntryGuidanceOpts(allHanEntry, true, true); sn != "" || sz != 0 {
		t.Fatalf("expected all-Han entry to be omitted in englishOnly mode, got (%q, %d)", sn, sz)
	}
	mixedEntry := DomainEntry{
		ID:        "全中文标识",
		Canonical: "全中文规范",
		Triggers:  []string{"triggerword"},
		UseWhen:   []string{"仅在中文语境使用", "preserve exact decimals"},
	}
	sn, sz := formatDomainEntryGuidanceOpts(mixedEntry, true, true)
	if sz <= 0 || containsHanScript(sn) || !strings.Contains(sn, "preserve exact decimals") || strings.Contains(sn, `"canonical"`) {
		t.Fatalf("expected English-only snippet without Han canonical, got (%q, %d)", sn, sz)
	}
	// Builtin English-only guidance across all builtin packs must contain zero Han runes.
	for name, pack := range getBuiltinDomainPacks() {
		for _, entry := range pack.Entries {
			s1, _ := formatDomainEntryGuidanceOpts(entry, true, true)
			s2, _ := formatDomainEntryGuidanceOpts(entry, false, true)
			if containsHanScript(s1) || containsHanScript(s2) {
				t.Fatalf("builtin pack %s entry %s leaked Han script in English-only guidance: %q / %q", name, entry.ID, s1, s2)
			}
		}
	}

	// 4. Tightened Chinese triggers must NOT falsely suggest concurrency or api-contract on ordinary prose.
	for _, prose := range []string{
		"请按顺序总结该文档的最新版本，并在发布之前检查是否有需要取消或调整的章节，之后发给编辑团队。",
		"请回复我的请求，并尽快给我响应，使用默认值即可。",
	} {
		if sug := suggestDomainsForText(prose, 4); len(sug) != 0 {
			t.Fatalf("ordinary Chinese prose %q falsely triggered domain suggestions: %+v", prose, sug)
		}
	}
	// Genuine domain specs must still suggest api-contract and concurrency cleanly.
	apiSpec := "POST /orders 请求体缺少 Idempotency-Key 时返回状态码 400；字段缺失时使用字段默认值，值为 null 时返回 409。"
	if sug := suggestDomainsForText(apiSpec, 4); len(sug) == 0 || sug[0].Name != "api-contract" {
		t.Fatalf("expected api-contract suggestion for API spec, got %+v", sug)
	}
	concSpec := "以原子操作校验版本号并防止版本冲突，收到取消任务信号后按先后顺序等待并发控制任务终止，禁止重复重试。"
	if sug := suggestDomainsForText(concSpec, 4); len(sug) == 0 || sug[0].Name != "concurrency" {
		t.Fatalf("expected concurrency suggestion for concurrency spec, got %+v", sug)
	}
}
