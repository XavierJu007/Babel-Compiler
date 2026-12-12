package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"sync"
	"testing"
)

type tokenCountReferenceCase struct {
	Name   string         `json:"name"`
	Text   string         `json:"text"`
	Counts map[string]int `json:"counts"`
}

func tokenCountReferenceCases(t *testing.T) []tokenCountReferenceCase {
	t.Helper()
	data, err := os.ReadFile("testdata/token_count_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Reference struct {
			Implementation string `json:"implementation"`
			Version        string `json:"version"`
			Method         string `json:"method"`
		} `json:"reference"`
		Cases []tokenCountReferenceCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Reference.Implementation != "openai/tiktoken" || fixture.Reference.Version != "0.12.0" || fixture.Reference.Method != "encode_ordinary" || len(fixture.Cases) == 0 {
		t.Fatal("missing independent ordinary-text reference metadata or cases")
	}
	return fixture.Cases
}

// These counts come from OpenAI's Python implementation, not from the Go
// dependency under test. Normal go test runs need no Python or network access.
func TestTokenCounterOfficialReferenceVectors(t *testing.T) {
	for _, tc := range tokenCountReferenceCases(t) {
		for encoding, want := range tc.Counts {
			t.Run(tc.Name+"/"+encoding, func(t *testing.T) {
				got, err := measureTokens(tc.Text, encoding)
				if err != nil {
					t.Fatal(err)
				}
				if got.Tokens != want {
					t.Errorf("tokens = %d, official tiktoken encode_ordinary = %d for %q", got.Tokens, want, tc.Text)
				}
				if got.Kind != "exact" || got.Source != "tiktoken-go/tokenizer" || got.Scope != "text" || got.Encoding != encoding || got.Version != tokenCounterVersion {
					t.Errorf("misleading measurement metadata: %+v", got)
				}
			})
		}
	}
}

func TestTokenCounterExplicitEstimate(t *testing.T) {
	const input = "保留 100 ms 上限，禁止泄露秘密。"
	for _, encoding := range []string{"", "estimate", "  estimate  ", "ESTIMATE"} {
		got, err := measureTokens(input, encoding)
		if err != nil {
			t.Fatal(err)
		}
		if got.Tokens != estimateTokensBPE(input) || got.Kind != "estimated" || got.Source != "heuristic-v2" || got.Scope != "text" || got.Encoding != "estimate" || got.Version != "2" {
			t.Errorf("estimate %q has incorrect count or provenance: %+v", encoding, got)
		}
	}
}

func TestTokenCounterUnknownEncodingFailsClosed(t *testing.T) {
	// A model name is not an encoding. In particular, choosing a compiler model
	// from another family never opts the user into an OpenAI tokenizer.
	for _, encoding := range []string{"gpt-4o", "qwen3", "claude-sonnet-4", "auto", "exact", "o200k_harmony", "cl100k_base,estimate"} {
		if err := validateTokenEncoding(encoding); err == nil {
			t.Errorf("validateTokenEncoding(%q) unexpectedly succeeded", encoding)
		}
		got, err := measureTokens("Some text", encoding)
		if err == nil || got != (TokenCount{}) {
			t.Errorf("unsupported encoding %q returned a measurement: %+v, %v", encoding, got, err)
		}
	}
}

func TestTokenCounterInvalidUTF8FailsClosed(t *testing.T) {
	for _, encoding := range supportedTokenEncodings() {
		got, err := measureTokens(string([]byte{'a', 0xff, 'b'}), encoding)
		if err == nil || got != (TokenCount{}) {
			t.Errorf("invalid UTF-8 produced a measurement for %s: %+v, %v", encoding, got, err)
		}
	}
}

func TestTokenCounterEncodingSelection(t *testing.T) {
	encodings := supportedTokenEncodings()
	encodings[0] = "gpt-4o"
	if supportedTokenEncodings()[0] != "estimate" {
		t.Fatal("caller mutated the supported encoding list")
	}
	for _, encoding := range supportedTokenEncodings() {
		if err := validateTokenEncoding(encoding); err != nil {
			t.Fatal(err)
		}
	}
	got, err := measureTokens("お誕生日おめでとう", "  O200K_BASE  ")
	if err != nil || got.Encoding != "o200k_base" || got.Tokens != 8 {
		t.Fatalf("explicit normalized encoding was not respected: %+v, %v", got, err)
	}
}

func TestTokenCounterConcurrent(t *testing.T) {
	cases := tokenCountReferenceCases(t)
	var wg sync.WaitGroup
	errors := make(chan error, 24)
	for worker := 0; worker < 24; worker++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for step := 0; step < 24; step++ {
				tc := cases[(offset+step)%len(cases)]
				for encoding, want := range tc.Counts {
					got, err := measureTokens(tc.Text, encoding)
					if err != nil || got.Tokens != want {
						errors <- fmt.Errorf("%s/%s: got %+v, want %d, error %v", tc.Name, encoding, got, want, err)
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
}

func TestTokenCounterCacheEvictionAndFallback(t *testing.T) {
	if n := countProxyTokens("", "o200k_base"); n != 0 {
		t.Fatalf("expected 0 tokens for empty string, got %d", n)
	}
	if n := countProxyTokens("hello", "unknown-enc"); n != estimateTokensBPE("hello") {
		t.Fatalf("expected estimate fallback for unknown encoding, got %d", n)
	}
	invalid := string([]byte{'a', 0xff, 'b'})
	if n := countProxyTokens(invalid, "o200k_base"); n != estimateTokensBPE(invalid) {
		t.Fatalf("expected estimate fallback for invalid UTF-8, got %d", n)
	}

	// Verify sharded clock cache eviction and concurrent access under capacity pressure.
	cache := newShardedTokenCountCache(256) // 64 shards * min 16 = 1024 slots
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				text := fmt.Sprintf("worker-%d-msg-%d", id, i)
				key := tokenCountCacheKey{sum: sha256SumString(text), enc: 2}
				cache.Put(key, i+1)
				if got, ok := cache.Get(key); ok && got != i+1 {
					t.Errorf("cache mismatch for %s: got %d, want %d", text, got, i+1)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	for _, shard := range cache.shards {
		if len(shard.entries) > len(shard.slots) {
			t.Fatalf("shard entries %d exceeded slot capacity %d", len(shard.entries), len(shard.slots))
		}
	}
}

func TestTokenCounterPieceDifferentialParity(t *testing.T) {
	encodings := []struct {
		name  string
		encID uint8
	}{
		{"cl100k_base", 1},
		{"o200k_base", 2},
	}

	assertExact := func(label, s string) {
		t.Helper()
		for _, enc := range encodings {
			state := tokenCodecs[enc.name]
			if _, err := countExactTokens(s, enc.name); err != nil {
				t.Fatalf("%s (%s): countExactTokens error: %v", label, enc.name, err)
			}
			got, err := countExactTokensViaPieces(s, enc.encID, state.codec)
			if err != nil {
				t.Fatalf("%s (%s): countExactTokensViaPieces error: %v", label, enc.name, err)
			}
			ids, _, err := state.codec.Encode(s)
			if err != nil {
				t.Fatalf("%s (%s): codec.Encode error: %v", label, enc.name, err)
			}
			if got != len(ids) {
				t.Fatalf("piece parity mismatch (%s / %s) for %q: got=%d want=%d", label, enc.name, s, got, len(ids))
			}
		}
	}

	// 1. Official reference vectors + realistic 15KB system prompt & tool outputs
	for _, tc := range tokenCountReferenceCases(t) {
		assertExact("ref-"+tc.Name, tc.Text)
	}
	assertExact("sys15", buildRealCodingAgentSystemPrompt())
	for _, h := range buildRealCodingAgentToolHistory() {
		assertExact("hist-"+h.ID, h.Output)
	}

	// 2. Targeted edge cases across contractions, case runs, combining marks, spaces, CRLF, slashes, emojis
	edges := []string{
		"",
		" ",
		"  ",
		"   ",
		"  a",
		"   a",
		"  123",
		" \n",
		"\n\n  \n\n",
		"  \n  a",
		"\r\n/\n/",
		" .\n/ .\r\n \n",
		"don't don't's DON'T I'm I'M A's A'S A'she A'the a're a'reX a'll a'lly a'l 's 'S 'a 'A '1 ' 's ' 'a",
		"camelCase XMLHttp XML A中B A中文 中文A 中文abc ʰA ʰAa",
		"a\u0301 A\u0301 A\u0301b A\u0301B !\u0301 \u0301! \u0301",
		"1 12 123 1234 12345 007 42ms <=-5ms",
		"<|endoftext|> <|fim_prefix|> <|fim_middle|> <|endofprompt|>",
		"😀 👍🏽 🏳️‍🌈 \u00a0\u3000\t\v\f\r\n",
	}
	for i, s := range edges {
		assertExact(fmt.Sprintf("edge-%d", i), s)
	}

	// 3. 3,000 fuzzed multilingual & boundary strings
	rng := rand.New(rand.NewSource(20261212))
	frags := []string{
		"a", "A", "b", "Z", "0", "9", " ", "  ", "\t", "\n", "\r", "\r\n", "/", "\\", ".", ",", "!", "'",
		"'s", "'S", "'t", "'re", "'VE", "'m", "'LL", "'d",
		"中", "文", "ʰ", "\u0301", "\u00a0", "😀", "foo", "Bar", "UPPER", "123", "4567", "<|endoftext|>",
	}
	for iter := 0; iter < 3000; iter++ {
		var b strings.Builder
		n := 1 + rng.Intn(24)
		for k := 0; k < n; k++ {
			b.WriteString(frags[rng.Intn(len(frags))])
		}
		assertExact(fmt.Sprintf("fuzz-%d", iter), b.String())
	}
}

func BenchmarkTokenCounter(b *testing.B) {
	const samplePrompt = `You are a helpful coding assistant. Follow every rule strictly:
1. All requests must pass authentication and authorization before accessing /api/v1/orders.
2. Never expose API keys, bearer tokens, or private credentials in logs or error messages.
3. Enforce timeout <= 30s, retries <= 3, and payload size <= 2 MiB for every outbound call.`

	// Pre-warm codecs outside timed sections.
	if _, err := measureTokens(samplePrompt, "cl100k_base"); err != nil {
		b.Fatal(err)
	}
	if _, err := measureTokens(samplePrompt, "o200k_base"); err != nil {
		b.Fatal(err)
	}

	b.Run("estimate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := measureTokens(samplePrompt, "estimate"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("cl100k_cache_hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := measureTokens(samplePrompt, "cl100k_base"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("o200k_cache_hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := measureTokens(samplePrompt, "o200k_base"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("count_proxy_tokens_hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if n := countProxyTokens(samplePrompt, "o200k_base"); n <= 0 {
				b.Fatalf("unexpected count %d", n)
			}
		}
	})

	b.Run("o200k_cache_hit_parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if n := countProxyTokens(samplePrompt, "o200k_base"); n <= 0 {
					b.Fatalf("unexpected count %d", n)
				}
			}
		})
	})

	b.Run("o200k_cache_miss", func(b *testing.B) {
		inputs := make([]string, b.N)
		for i := range inputs {
			inputs[i] = fmt.Sprintf("Request #%d: validate timeout <= %ds and keep audit log intact.", i, (i%60)+1)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := measureTokens(inputs[i], "o200k_base"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
