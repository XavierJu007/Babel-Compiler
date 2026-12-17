package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

func s8BuildTarGzBytes(entries []struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
}) []byte {
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0755,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if tf != tar.TypeReg && tf != tar.TypeRegA {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			continue
		}
		if len(e.body) > 0 && (tf == tar.TypeReg || tf == tar.TypeRegA) {
			_, _ = tw.Write(e.body)
		}
	}
	_ = tw.Close()
	_ = gzw.Close()
	return buf.Bytes()
}

func s8BuildZipBytes(entries []struct {
	name string
	body []byte
	mode os.FileMode
}) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0755)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			continue
		}
		if len(e.body) > 0 {
			_, _ = w.Write(e.body)
		}
	}
	_ = zw.Close()
	return buf.Bytes()
}

// FuzzPassthroughScannerVsJSON fuzzes the Sprint 5 passthroughScanner / inspectPassthroughPayload
// against encoding/json ground truth across arbitrary valid and malformed JSON payloads
// covering OpenAI Chat, OpenAI Responses, Anthropic Messages, and Gemini GenerateContent.
func FuzzPassthroughScannerVsJSON(f *testing.F) {
	type seed struct {
		raw   []byte
		proto uint8
		path  string
	}
	largeText := strings.Repeat("Large passthrough prompt segment with escapes \\\" and 中文. ", 1200)
	largeJSON, _ := json.Marshal(map[string]any{
		"model":  "gpt-4o-large",
		"stream": true,
		"messages": []map[string]any{
			{"role": "system", "content": largeText},
			{"role": "user", "content": "final question"},
		},
	})
	seeds := []seed{
		{[]byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`), 0, "/v1/chat/completions"},
		{[]byte(`{"messages":[{"content":"nested","model":"wrong-model","role":"user"}],"stream":false,"model":"real-model"}`), 0, "/v1/chat/completions"},
		{[]byte(`{"\u006dodel":"escaped-model","\u0073tream":true,"messages":[{"role":"user","content":"ok"}]}`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":"first","model":"second","stream":true,"stream":false}`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":"o3","instructions":"be concise","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"ping"}]},{"type":"function_call_output","output":"tool-out"}]}`), 1, "/v1/responses"},
		{[]byte(`{"model":"claude-sonnet-4-5","system":[{"type":"text","text":"rules"}],"messages":[{"content":[{"type":"text","text":"hello"},{"type":"tool_result","content":"res"}],"role":"user"}]}`), 2, "/v1/messages"},
		{[]byte(`{"systemInstruction":{"parts":[{"text":"sys"}]},"contents":[{"role":"user","parts":[{"text":"hi"},{"text":"thinking","thought":true},{"functionResponse":{"response":{"ok":true}}}]}]}`), 3, "/v1beta/models/gemini-2.5-pro:streamGenerateContent"},
		{[]byte(`{"model":"  gpt-4.1  ","tools":[{"type":"function","function":{"name":"f"}}]}`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":123,"stream":"true","messages":[{"role":"user","content":["bad",{"type":"text","text":"   \t\n  "}]}]}`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"\uD83D\uDE80\uD800\u0000"}]}`), 0, "/v1/chat/completions"},
		{[]byte(``), 0, "/v1/chat/completions"},
		{[]byte(`{`), 0, "/v1/chat/completions"},
		{[]byte(`[1,2,3]`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":"gpt-4o"} trailing`), 0, "/v1/chat/completions"},
		{[]byte(`{"model":"unterminated`), 0, "/v1/chat/completions"},
		{[]byte(`{"a":txxx,"model":"m"}`), 0, "/v1/chat/completions"},
		{[]byte(strings.Repeat(`{"a":`, 150) + `1` + strings.Repeat(`}`, 150)), 0, "/v1/chat/completions"},
		{[]byte("{\"model\":\"\xff\xfe\"}"), 0, "/v1/chat/completions"},
		{largeJSON, 0, "/v1/chat/completions"},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.proto, s.path)
	}

	protoConfigs := []struct {
		proto string
		kind  protocol.Kind
		path  string
	}{
		{"openai", protocol.KindOpenAI, "/v1/chat/completions"},
		{"openai", protocol.KindResponses, "/v1/responses"},
		{"anthropic", protocol.KindAnthropic, "/v1/messages"},
		{"gemini", protocol.KindGemini, "/v1beta/models/gemini-2.5-pro:generateContent"},
	}

	f.Fuzz(func(t *testing.T, raw []byte, protoSel uint8, reqPath string) {
		if len(raw) > 128*1024 {
			raw = raw[:128*1024]
		}
		cfg := protoConfigs[int(protoSel)%len(protoConfigs)]
		path := cfg.path
		if reqPath != "" && len(reqPath) <= 256 && strings.HasPrefix(reqPath, "/") {
			path = reqPath
		}

		// 1. Direct scanner helpers must NEVER panic on arbitrary valid/malformed/invalid-UTF-8 bytes.
		_, _ = fastSkipValidJSONString(raw, 0)
		_ = jsonStringTokenIsBlank(raw)
		_, _ = decodeJSONStringBounded(raw, 64)
		_, _ = decodeJSONStringBounded(raw, 0)
		sc := passthroughScanner{raw: raw}
		_ = sc.skipValue()

		// Always call inspectPassthroughPayload even on invalid bytes — must never panic or hang.
		got, fastOK := inspectPassthroughPayload(context.Background(), raw, cfg.proto, cfg.kind, path, "o200k_base")

		// 2. Ground-truth comparison against encoding/json whenever raw is a valid JSON object
		// (matching proxy.go:3960 precondition: firstNonWS == '{' && json.Valid(raw)).
		firstNonWS := skipJSONWhitespace(raw, 0)
		isValidObj := firstNonWS < len(raw) && raw[firstNonWS] == '{' && json.Valid(raw)
		if !isValidObj {
			// Verify proxy.go's pre-check never rejects a valid single JSON object accepted by encoding/json.
			var checkMap map[string]any
			dec := json.NewDecoder(bytes.NewReader(raw))
			if err := dec.Decode(&checkMap); err == nil && checkMap != nil {
				var extra any
				if errors.Is(dec.Decode(&extra), io.EOF) && json.Valid(raw) {
					t.Fatalf("valid single JSON object rejected by pre-check: %q", raw)
				}
			}
			return
		}

		// Differential check on valid JSON string tokens if raw itself wasn't a string,
		// and ground truth on the JSON object via encoding/json + decodeProxyPayload.
		var stdPayload map[string]any
		if err := json.Unmarshal(raw, &stdPayload); err != nil {
			t.Fatalf("json.Valid accepted object but json.Unmarshal failed: %v on %q", err, raw)
		}
		decodedPayload, decErr := decodeProxyPayload(raw)
		if decErr != nil {
			// Exceeded maxProxyJSONDepth or rejected by decodeProxyPayload: fast scanner must not falsely accept deeper nesting.
			if fastOK {
				t.Fatalf("inspectPassthroughPayload accepted valid JSON that decodeProxyPayload rejected (%v) on %q", decErr, raw)
			}
			return
		}
		if !fastOK {
			t.Fatalf("inspectPassthroughPayload returned ok=false on valid decodeProxyPayload object: proto=%s path=%q raw=%q", cfg.proto, path, raw)
		}

		// Parity on model (using encoding/json ground truth!).
		wantModel := protocol.For(cfg.kind).ExtractModel(stdPayload, path)
		if got.upstreamModel != wantModel {
			t.Fatalf("upstreamModel mismatch (proto=%s kind=%s path=%q): got=%q want=%q raw=%q",
				cfg.proto, cfg.kind, path, got.upstreamModel, wantModel, raw)
		}

		// Parity on stream (using encoding/json ground truth!).
		wantStream, _ := stdPayload["stream"].(bool)
		if !wantStream && isGeminiStreamGeneratePath(path) {
			wantStream = true
		}
		if got.isStream != wantStream {
			t.Fatalf("isStream mismatch (proto=%s path=%q): got=%v want=%v raw=%q",
				cfg.proto, path, got.isStream, wantStream, raw)
		}

		// Parity on prompt snapshot role/text (compare against extractProxyPromptSnapshot on decodedPayload).
		wantRole, wantSnap := extractProxyPromptSnapshot(cfg.proto, decodedPayload)
		if got.snapRole != wantRole {
			t.Fatalf("snapRole mismatch (proto=%s): got=%q want=%q raw=%q", cfg.proto, got.snapRole, wantRole, raw)
		}
		// For single-segment > maxProxyLogTextBytes, fast path bounds early; otherwise compare bounded output.
		if len(wantSnap) <= maxProxyLogTextBytes && cfg.proto != "gemini" {
			if got.snapText != wantSnap {
				t.Fatalf("snapText mismatch (proto=%s):\n got:  %q\n want: %q\n raw:  %q", cfg.proto, got.snapText, wantSnap, raw)
			}
		}
	})
}

// FuzzSecretRedactionAndURLSanitizer fuzzes secret redaction fast guards, URL credential
// sanitizers, and outbound error sanitization for parity, ReDoS resilience, and zero leaks.
func FuzzSecretRedactionAndURLSanitizer(f *testing.F) {
	seeds := []struct {
		raw    string
		secret string
	}{
		{"", ""},
		{"https://user:pass@api.example.com/v1?key=AIzaSy1234567890abcdefghij&api-version=2024-06-01#frag", "sk-proj-abc1234567890defgh"},
		{"Authorization: Bearer tok_1234567890abcdef and sk-ant-1234567890abcdef", "ghp_0123456789abcdefghij"},
		{"api_key=\"my_secret_12345\" password='p@ssword123' AKIA1234567890ABCDEF", "AIzaSySecretKey0123456789abcd"},
		{"\u212aey=secret123 ?\u212aey=secret123 api_\u212aey=secret123 pa\u017f\u017fword=secret123", "Bearer token1234567890ab"},
		{"api_key=se\u017fword api_key=my\u212aey123 Bearer abcd\u212aefghijkl Bearer abcd\u017fefghijkl", "api_key=se\u017fword"},
		{"\xff\xfe\xfd\x00://user:pass@host/?token=secret", "raw\xffsecret"},
		// Compact adversarial ReDoS / fast-guard seeds (64KB ReDoS tested separately to avoid fuzzer minimizer stalls):
		{strings.Repeat("sk-12345 ", 40), "sk-proj-0123456789abcdef"},
		{strings.Repeat("Bearer  ", 40), "Bearer 0123456789abcdef"},
		{strings.Repeat("api_key = \"\" ", 40), "api_key=supersecret123"},
		{strings.Repeat("://", 80) + "@", "https://u:p@h/?key=k"},
		{strings.Repeat("?key=", 80), "https://h/?key=val"},
		{strings.Repeat("a:b=c:", 60), "password=secretvalue"},
		{strings.Repeat("ghp_short ", 40), "ghp_0123456789abcdefghij"},
	}
	for _, s := range seeds {
		f.Add(s.raw, s.secret)
	}

	// Canonical regex-only redactor (bypasses maybeMatch fast guards) as differential oracle!
	refRedactSecrets := func(text string) string {
		res := text
		for _, p := range secretPatterns {
			res = p.re.ReplaceAllString(res, p.repl)
		}
		return res
	}

	injectedSecrets := []string{
		"sk-proj-FuzzInjected0123456789",
		"sk-ant-FuzzInjected0123456789",
		"AIzaSyFuzzInjected0123456789abcd",
		"ghp_FuzzInjected0123456789abcdef",
		"AKIAFUZZINJECTED1234",
		"FUZZ_BEARER_SECRET_TOKEN_987654",
		"eyJ0eXAiOiJKV1Qi.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIz",
		"FUZZUSER99:FUZZPASS99",
		"FUZZQUERYSECRET99",
	}

	f.Fuzz(func(t *testing.T, raw, secretSeed string) {
		if len(raw) > 8*1024 {
			raw = raw[:8*1024]
		}
		if len(secretSeed) > 4096 {
			secretSeed = secretSeed[:4096]
		}

		// 1. Differential parity: fast-guarded redactSecrets MUST match unguarded regexes 100%.
		gotRed := redactSecrets(raw)
		wantRed := refRedactSecrets(raw)
		if gotRed != wantRed {
			t.Fatalf("redactSecrets fast-guard miss/mismatch on %q:\n got:  %q\n want: %q", raw, gotRed, wantRed)
		}

		// 2. Differential parity: redactURLQuerySecretFast MUST match redactURLQuerySecret 100%.
		gotURL := redactURLQuerySecretFast(raw)
		wantURL := redactURLQuerySecret(raw)
		if gotURL != wantURL {
			t.Fatalf("redactURLQuerySecretFast != redactURLQuerySecret on %q:\n got:  %q\n want: %q", raw, gotURL, wantURL)
		}

		// 3. URL sanitizers must never panic and must strip userinfo/fragment/auth query params.
		dispCred := sanitizeURLCredentialsForDisplay(raw)
		dispFull := sanitizeURLForDisplay(raw)
		_ = sanitizeEndpointForCacheKey(raw)
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Scheme != "" && u.Host != "" {
			if parsedDisp, err2 := url.Parse(dispFull); err2 == nil {
				if parsedDisp.User != nil || parsedDisp.RawQuery != "" || parsedDisp.Fragment != "" {
					t.Fatalf("sanitizeURLForDisplay leaked user/query/fragment: %q -> %q", raw, dispFull)
				}
			}
			if parsedCred, err2 := url.Parse(dispCred); err2 == nil {
				if parsedCred.User != nil || parsedCred.Fragment != "" {
					t.Fatalf("sanitizeURLCredentialsForDisplay leaked user/fragment: %q -> %q", raw, dispCred)
				}
			}
		}

		// 4. sanitizeOutboundError must preserve Unwrap() and never leak injected credentials.
		baseErr := errors.New("dial failed: " + secretSeed + " https://FUZZUSER99:FUZZPASS99@api.example.com/v1?key=FUZZQUERYSECRET99 Bearer FUZZ_BEARER_SECRET_TOKEN_987654")
		uErr := &url.Error{
			Op:  "Post",
			URL: "https://FUZZUSER99:FUZZPASS99@api.example.com/v1?key=FUZZQUERYSECRET99&api-version=2024-06-01#frag",
			Err: baseErr,
		}
		sanErr := sanitizeOutboundError(uErr)
		if !errors.Is(sanErr, baseErr) {
			t.Fatalf("sanitizeOutboundError broke errors.Is/Unwrap")
		}
		sanMsg := sanErr.Error()
		for _, leaked := range []string{"FUZZUSER99", "FUZZPASS99", "FUZZQUERYSECRET99", "FUZZ_BEARER_SECRET_TOKEN_987654"} {
			if strings.Contains(sanMsg, leaked) {
				t.Fatalf("sanitizeOutboundError leaked %q in %q", leaked, sanMsg)
			}
		}
		_ = sanitizeOutboundError(errors.New(raw))
		if sanitizeOutboundError(nil) != nil {
			t.Fatalf("sanitizeOutboundError(nil) != nil")
		}

		// 5. Injected secret matrix around fuzzed payload must be reliably redacted.
		prefix := raw
		if len(prefix) > 1024 {
			prefix = prefix[:1024]
		}
		combined := prefix + " " +
			"sk-proj-FuzzInjected0123456789 sk-ant-FuzzInjected0123456789 " +
			"AIzaSyFuzzInjected0123456789abcd ghp_FuzzInjected0123456789abcdef " +
			"AKIAFUZZINJECTED1234 Bearer FUZZ_BEARER_SECRET_TOKEN_987654 " +
			"eyJ0eXAiOiJKV1Qi.eyJzdWIiOiIxMjM0NTY3ODkwIn0.c2lnbmF0dXJlMTIz " +
			"https://FUZZUSER99:FUZZPASS99@api.example.com/v1?key=FUZZQUERYSECRET99 " +
			prefix
		redacted := redactSecrets(redactURLQuerySecretFast(combined))
		for _, sec := range injectedSecrets {
			if strings.Contains(redacted, sec) {
				t.Fatalf("injected secret %q leaked after redaction: %q", sec, redacted)
			}
		}

		// Valid UTF-8 in -> valid UTF-8 out.
		if utf8.ValidString(raw) {
			if !utf8.ValidString(gotRed) {
				t.Fatalf("redactSecrets corrupted valid UTF-8 on %q", raw)
			}
			if !utf8.ValidString(gotURL) {
				t.Fatalf("redactURLQuerySecretFast corrupted valid UTF-8 on %q", raw)
			}
		}
	})
}

// FuzzOutboundURLAndSSRFValidator fuzzes outbound URL validation, IP/metadata/non-canonical
// host checks, and proxy self-target loop detection against SSRF bypasses and panics.
func FuzzOutboundURLAndSSRFValidator(f *testing.F) {
	seeds := []struct {
		rawURL     string
		reqHost    string
		listenAddr string
		ipBytes    []byte
	}{
		{"https://api.openai.com/v1", "127.0.0.1:8080", "127.0.0.1:8080", []byte{169, 254, 169, 254}},
		{"http://127.0.0.1:8080/v1", "127.0.0.1:8080", "127.0.0.1:8080", []byte{127, 0, 0, 1}},
		{"http://localhost:8080/v1", "localhost:8080", "127.0.0.1:8080", []byte{0, 0, 0, 0}},
		{"http://[::1]:8080/v1", "[::1]:8080", "[::]:8080", net.ParseIP("::1").To16()},
		{"https://[::ffff:169.254.169.254]/latest/meta-data/", "127.0.0.1:8080", "0.0.0.0:8080", net.ParseIP("::ffff:169.254.169.254").To16()},
		{"https://[::ffff:a9fe:a9fe]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("fe80::1").To16()},
		{"https://[::169.254.169.254]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("::169.254.169.254").To16()},
		{"https://[64:ff9b::169.254.169.254]/latest/meta-data/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("64:ff9b::169.254.169.254").To16()},
		{"https://[64:ff9b:1::169.254.169.254]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("64:ff9b:1::169.254.169.254").To16()},
		{"https://[::ffff:0:169.254.169.254]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("::ffff:0:169.254.169.254").To16()},
		{"https://[2002:a9fe:a9fe::1]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("2002:a9fe:a9fe::1").To16()},
		{"https://169.254.169.254../latest/meta-data/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{169, 254, 169, 254}},
		{"https://[fe80::1%25eth0]/", "127.0.0.1:8080", "127.0.0.1:8080", net.ParseIP("fd00:ec2::254").To16()},
		{"https://[fd00:ec2::254]/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{100, 100, 100, 200}},
		{"https://169.254.169.254./latest/meta-data/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{192, 0, 0, 192}},
		{"https://0177.0.0.1/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{255, 255, 255, 255}},
		{"https://0x7f000001/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{0, 1, 2, 3}},
		{"https://2130706433/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{10, 0, 0, 1}},
		{"https://127.1/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{169, 254, 0, 1}},
		{"https://metadata.google.internal./computeMetadata/v1/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{224, 0, 0, 1}},
		{"https://sub.metadata.google.internal/", "127.0.0.1:8080", "127.0.0.1:8080", []byte{192, 168, 1, 1}},
		{"https://user:pass@api.example.com/v1", "127.0.0.1:8080", "127.0.0.1:8080", []byte{8, 8, 8, 8}},
		{"file:///etc/passwd", "127.0.0.1:8080", "127.0.0.1:8080", []byte{1, 1, 1, 1}},
		{"gopher://127.0.0.1:6379/_INFO", "127.0.0.1:8080", "127.0.0.1:8080", []byte{127, 0, 0, 2}},
		{"https://api.example.com:99999/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"https://api.example.com:0/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"https://api.example.com/v1#frag", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"https://api.example.com\x00.evil.com/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"http://[::ffff:127.0.0.1]:8080/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"http://127.0.0.1:08080/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"https://example.com:+443/v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
		{"http://localhost./v1", "127.0.0.1:8080", "127.0.0.1:8080", nil},
	}
	for _, s := range seeds {
		f.Add(s.rawURL, s.reqHost, s.listenAddr, s.ipBytes)
	}

	f.Fuzz(func(t *testing.T, rawURL, reqHost, listenAddr string, ipBytes []byte) {
		if len(rawURL) > 4096 {
			rawURL = rawURL[:4096]
		}
		if len(reqHost) > 512 {
			reqHost = reqHost[:512]
		}
		if len(listenAddr) > 512 {
			listenAddr = listenAddr[:512]
		}

		// 1. validateOutboundURL security invariants.
		err := validateOutboundURL(rawURL)
		if err == nil {
			u, parseErr := url.Parse(rawURL)
			if parseErr != nil {
				t.Fatalf("validateOutboundURL(%q) passed but url.Parse failed: %v", rawURL, parseErr)
			}
			if u.Scheme != "http" && u.Scheme != "https" {
				t.Fatalf("validateOutboundURL(%q) allowed non-HTTP(S) scheme %q", rawURL, u.Scheme)
			}
			if u.User != nil || u.Fragment != "" || u.Opaque != "" {
				t.Fatalf("validateOutboundURL(%q) allowed user/fragment/opaque: user=%v frag=%q opaque=%q", rawURL, u.User, u.Fragment, u.Opaque)
			}
			host := u.Hostname()
			if host == "" {
				t.Fatalf("validateOutboundURL(%q) allowed empty hostname", rawURL)
			}
			for i := 0; i < len(host); i++ {
				if host[i] < 0x20 || host[i] == 0x7f {
					t.Fatalf("validateOutboundURL(%q) allowed control char 0x%02x in host %q", rawURL, host[i], host)
				}
			}
			if isBlockedMetadataHostname(host) {
				t.Fatalf("validateOutboundURL(%q) allowed blocked metadata host %q", rawURL, host)
			}
			if u.Scheme == "http" && !isOutboundLoopback(host) {
				t.Fatalf("validateOutboundURL(%q) allowed plaintext HTTP to non-loopback host %q", rawURL, host)
			}
			// Check IP parsing after stripping trailing dots and zone IDs.
			cleanHost := strings.TrimRight(host, ".")
			if z := strings.IndexByte(cleanHost, '%'); z > 0 {
				cleanHost = cleanHost[:z]
			}
			if addr, aErr := netip.ParseAddr(cleanHost); aErr == nil {
				if isBlockedOutboundAddr(addr) {
					t.Fatalf("validateOutboundURL(%q) bypassed blocked IP %s (host=%q)", rawURL, addr, host)
				}
				// Verify cloud metadata IPs and link-local/unspecified/multicast/broadcast are never permitted.
				unmapped := addr.WithZone("").Unmap()
				if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsUnspecified() || unmapped.IsMulticast() {
					t.Fatalf("validateOutboundURL(%q) allowed link-local/unspecified/multicast IP %s", rawURL, unmapped)
				}
				for _, m := range blockedMetadataAddrs {
					if unmapped == m {
						t.Fatalf("validateOutboundURL(%q) allowed metadata IP %s", rawURL, unmapped)
					}
				}
			}
		}

		// 2. Direct IP & hostname helpers panic safety + IPv4-mapped IPv6 consistency.
		_, _ = parseOutboundIP(rawURL)
		_ = isBlockedMetadataHostname(rawURL)
		_ = isNonCanonicalIPv4Host(rawURL)
		_ = isOutboundLoopback(rawURL)
		if len(ipBytes) == 4 {
			a4, ok := netip.AddrFromSlice(ipBytes)
			if ok {
				b4 := isBlockedOutboundAddr(a4)
				mapped := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, ipBytes[0], ipBytes[1], ipBytes[2], ipBytes[3]})
				if isBlockedOutboundAddr(mapped) != b4 {
					t.Fatalf("IPv4-mapped parity mismatch for %s: v4=%v mapped=%v", a4, b4, isBlockedOutboundAddr(mapped))
				}
				nat64WellKnown := netip.AddrFrom16([16]byte{0x00, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0, ipBytes[0], ipBytes[1], ipBytes[2], ipBytes[3]})
				if isBlockedOutboundAddr(nat64WellKnown) != b4 {
					t.Fatalf("NAT64 64:ff9b::/96 parity mismatch for %s: v4=%v nat64=%v", a4, b4, isBlockedOutboundAddr(nat64WellKnown))
				}
				nat64Local := netip.AddrFrom16([16]byte{0x00, 0x64, 0xff, 0x9b, 0x00, 0x01, 0, 0, 0, 0, 0, 0, ipBytes[0], ipBytes[1], ipBytes[2], ipBytes[3]})
				if isBlockedOutboundAddr(nat64Local) != b4 {
					t.Fatalf("Local NAT64 64:ff9b:1::/96 parity mismatch for %s: v4=%v nat64Local=%v", a4, b4, isBlockedOutboundAddr(nat64Local))
				}
				v4Translated := netip.AddrFrom16([16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, ipBytes[0], ipBytes[1], ipBytes[2], ipBytes[3]})
				if isBlockedOutboundAddr(v4Translated) != b4 {
					t.Fatalf("IPv4-translated ::ffff:0:0/96 parity mismatch for %s: v4=%v translated=%v", a4, b4, isBlockedOutboundAddr(v4Translated))
				}
				sixToFour := netip.AddrFrom16([16]byte{0x20, 0x02, ipBytes[0], ipBytes[1], ipBytes[2], ipBytes[3], 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
				if isBlockedOutboundAddr(sixToFour) != b4 {
					t.Fatalf("6to4 2002::/16 parity mismatch for %s: v4=%v 6to4=%v", a4, b4, isBlockedOutboundAddr(sixToFour))
				}
			}
		} else if len(ipBytes) >= 16 {
			if a16, ok := netip.AddrFromSlice(ipBytes[:16]); ok {
				_ = isBlockedOutboundAddr(a16)
			}
		}

		// 3. isProxySelfTarget panic safety & canonical self-loop guarantees.
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Host = reqHost
		ctx := context.WithValue(req.Context(), serverListenAddrCtxKey, listenAddr)
		req = req.WithContext(ctx)
		_ = isProxySelfTarget(req, rawURL)
		_ = isProxySelfTarget(nil, rawURL)

		// Canonical self-loop check: listener on 127.0.0.1:8080 must always detect loopback aliases.
		fixedReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		fixedReq = fixedReq.WithContext(context.WithValue(fixedReq.Context(), serverListenAddrCtxKey, "127.0.0.1:8080"))
		for _, selfURL := range []string{
			"http://127.0.0.1:8080/v1/chat/completions",
			"http://localhost:8080/v1/chat/completions",
			"http://[::ffff:127.0.0.1]:8080/v1/chat/completions",
			"http://127.0.0.1:08080/v1/chat/completions",
		} {
			if !isProxySelfTarget(fixedReq, selfURL) {
				t.Fatalf("isProxySelfTarget missed loopback self-target %q", selfURL)
			}
		}
	})
}

// FuzzUpgradeSemverChecksumsAndArchives fuzzes self-upgrade parsing and archive extraction:
// compareSemver, parseSHA256Sums, detectInstallMethod, isSafeArchiveEntryPath,
// extractBinaryFromTarGz, and extractBinaryFromZip.
func FuzzUpgradeSemverChecksumsAndArchives(f *testing.F) {
	validTarGz := s8BuildTarGzBytes([]struct {
		name     string
		body     []byte
		typeflag byte
		linkname string
	}{
		{name: "README.md", body: []byte("hello"), typeflag: tar.TypeReg},
		{name: "babel", body: []byte("#!/bin/sh\necho ok\n"), typeflag: tar.TypeReg},
	})
	traversalTarGz := s8BuildTarGzBytes([]struct {
		name     string
		body     []byte
		typeflag byte
		linkname string
	}{
		{name: "../babel", body: []byte("evil"), typeflag: tar.TypeReg},
	})
	symlinkTarGz := s8BuildTarGzBytes([]struct {
		name     string
		body     []byte
		typeflag byte
		linkname string
	}{
		{name: "babel", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
	})
	validZip := s8BuildZipBytes([]struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{name: "babel.exe", body: []byte("MZstub"), mode: 0755},
	})
	symlinkZip := s8BuildZipBytes([]struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{name: "babel", body: []byte("/etc/passwd"), mode: os.ModeSymlink | 0777},
	})
	traversalZip := s8BuildZipBytes([]struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{name: "..\\babel.exe", body: []byte("evil"), mode: 0755},
	})

	goodHash := strings.Repeat("a", 64)
	seeds := []struct {
		verA    string
		verB    string
		sums    []byte
		asset   string
		execP   string
		archive []byte
		isZip   bool
	}{
		{"v2.3.0", "v2.3.1", []byte(goodHash + "  babel_v2.3.0_darwin_arm64.tar.gz\n"), "babel_v2.3.0_darwin_arm64.tar.gz", "/opt/homebrew/bin/babel", validTarGz, false},
		{"2.3.0-rc.1", "2.3.0-rc.2", []byte(strings.ToUpper(goodHash) + " *./babel_v2.3.0_windows_amd64.zip\r\n"), "babel_v2.3.0_windows_amd64.zip", `C:\Users\u\scoop\shims\babel.exe`, validZip, true},
		{"v1.0.0-alpha.1", "v1.0.0-alpha.beta", []byte("# comment\nshort  babel.tar.gz\n"), "babel.tar.gz", "/Users/u/.local/bin/babel", traversalTarGz, false},
		{"v1.0.0+build.1", "1.0.0+build.2", []byte("zzzz" + strings.Repeat("a", 60) + " babel.tar.gz\n"), "babel.tar.gz", "/tmp/go-build123/babel", symlinkTarGz, false},
		{"1.2.3-rc.1", "1.2.3-rc.2", nil, "", "", symlinkZip, true},
		{"1.2.3-01", "1.2.3-1", nil, "", "", validTarGz, false},
		{"1.2.3-00", "1.2.3-0", nil, "", "", validTarGz, false},
		{"1.2.3--1", "1.2.3-0", nil, "", "", validTarGz, false},
		{"1.2.3-99999999999999999999999999", "1.2.3-1", nil, "", "", traversalZip, true},
		{"v1.2.-3", "v+1.+2.+3", []byte("\x00\xff"), "../evil", "\\\\server\\share\\babel", validTarGz[:len(validTarGz)/2], false},
		{"", "dev", []byte(""), "babel", "/usr/local/Cellar/babel/2.3.0/bin/babel", validZip[:len(validZip)/2], true},
	}
	for _, s := range seeds {
		f.Add(s.verA, s.verB, s.sums, s.asset, s.execP, s.archive, s.isZip)
	}

	tmpDir := f.TempDir()
	tmpArchivePath := filepath.Join(tmpDir, "fuzz-archive.bin")

	f.Fuzz(func(t *testing.T, verA, verB string, sums []byte, asset, execPath string, archive []byte, isZip bool) {
		if len(verA) > 256 {
			verA = verA[:256]
		}
		if len(verB) > 256 {
			verB = verB[:256]
		}
		if len(sums) > 64*1024 {
			sums = sums[:64*1024]
		}
		if len(asset) > 512 {
			asset = asset[:512]
		}
		if len(execPath) > 1024 {
			execPath = execPath[:1024]
		}
		if len(archive) > 128*1024 {
			archive = archive[:128*1024]
		}

		// 1. compareSemver invariants: zero panics, reflexivity, antisymmetry.
		cmpAB, okAB := compareSemver(verA, verB)
		cmpBA, okBA := compareSemver(verB, verA)
		if okAB != okBA {
			t.Fatalf("compareSemver ok asymmetry: (%q,%q)=%v vs (%q,%q)=%v", verA, verB, okAB, verB, verA, okBA)
		}
		if okAB {
			if cmpAB != -cmpBA {
				t.Fatalf("compareSemver antisymmetry violation: cmp(%q,%q)=%d cmp(%q,%q)=%d", verA, verB, cmpAB, verB, verA, cmpBA)
			}
			if cmpAA, okAA := compareSemver(verA, verA); !okAA || cmpAA != 0 {
				t.Fatalf("compareSemver reflexivity violation on %q: (%d,%v)", verA, cmpAA, okAA)
			}
			if cmpBB, okBB := compareSemver(verB, verB); !okBB || cmpBB != 0 {
				t.Fatalf("compareSemver reflexivity violation on %q: (%d,%v)", verB, cmpBB, okBB)
			}
			// Transitivity against fixed valid pivots.
			for _, pivot := range []string{"0.0.0-0", "1.2.3-0", "1.2.3--1", "1.2.3"} {
				cmpAP, okAP := compareSemver(verA, pivot)
				cmpPB, okPB := compareSemver(pivot, verB)
				if !okAP || !okPB {
					t.Fatalf("pivot %q unexpectedly invalid", pivot)
				}
				if cmpAP < 0 && cmpPB < 0 && cmpAB >= 0 {
					t.Fatalf("compareSemver transitivity violation: %q < %q < %q but cmp=%d", verA, pivot, verB, cmpAB)
				}
				if cmpAP > 0 && cmpPB > 0 && cmpAB <= 0 {
					t.Fatalf("compareSemver transitivity violation: %q > %q > %q but cmp=%d", verA, pivot, verB, cmpAB)
				}
				if cmpAP == 0 && cmpPB == 0 && cmpAB != 0 {
					t.Fatalf("compareSemver eq transitivity violation: %q == %q == %q but cmp=%d", verA, pivot, verB, cmpAB)
				}
			}
		}

		// 2. parseSHA256Sums invariants: if err==nil, digest MUST be 64 lowercase hex chars.
		if digest, err := parseSHA256Sums(sums, asset); err == nil {
			if len(digest) != 64 || digest != strings.ToLower(digest) {
				t.Fatalf("parseSHA256Sums returned non-canonical digest %q", digest)
			}
			if _, hErr := hex.DecodeString(digest); hErr != nil {
				t.Fatalf("parseSHA256Sums returned invalid hex %q: %v", digest, hErr)
			}
		}

		// 3. detectInstallMethod invariants: zero panics and valid enum.
		switch m := detectInstallMethod(execPath); m {
		case installMethodStandalone, installMethodHomebrew, installMethodScoop, installMethodDev:
		default:
			t.Fatalf("detectInstallMethod(%q) returned unknown method %q", execPath, m)
		}

		// 4. isSafeArchiveEntryPath security invariants.
		if cleaned, safe := isSafeArchiveEntryPath(asset); safe {
			if cleaned == "" || cleaned == "." || cleaned == ".." ||
				strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") ||
				strings.ContainsRune(cleaned, 0) || strings.Contains(cleaned, "\\") ||
				(len(cleaned) >= 2 && cleaned[1] == ':') {
				t.Fatalf("isSafeArchiveEntryPath(%q) returned unsafe cleaned path %q", asset, cleaned)
			}
			for _, seg := range strings.Split(cleaned, "/") {
				if seg == ".." {
					t.Fatalf("isSafeArchiveEntryPath(%q) retained '..' segment in %q", asset, cleaned)
				}
			}
		}

		// 5. extractBinaryFromTarGz / extractBinaryFromZip on arbitrary/adversarial bytes.
		if err := os.WriteFile(tmpArchivePath, archive, 0600); err != nil {
			t.Fatalf("write temp archive: %v", err)
		}
		if isZip {
			data, err := extractBinaryFromZip(tmpArchivePath, "babel.exe")
			if err == nil {
				if len(data) == 0 || int64(len(data)) > upgradeDownloadLimit {
					t.Fatalf("extractBinaryFromZip returned invalid size %d", len(data))
				}
			}
			data2, err2 := extractBinaryFromZip(tmpArchivePath, "babel")
			if err2 == nil {
				if len(data2) == 0 || int64(len(data2)) > upgradeDownloadLimit {
					t.Fatalf("extractBinaryFromZip(babel) returned invalid size %d", len(data2))
				}
			}
		} else {
			data, err := extractBinaryFromTarGz(tmpArchivePath, "babel")
			if err == nil {
				if len(data) == 0 || int64(len(data)) > upgradeDownloadLimit {
					t.Fatalf("extractBinaryFromTarGz returned invalid size %d", len(data))
				}
			}
		}
	})
}
