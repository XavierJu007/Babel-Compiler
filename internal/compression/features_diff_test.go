package compression

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadDiffTextsFromJSONL(t *testing.T, relPath string) []string {
	t.Helper()
	path := filepath.Join("..", "..", relPath)
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	var texts []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", relPath, err)
		}
		for _, k := range []string{"system_prompt", "user_input", "source", "valid_candidate"} {
			if s, ok := doc[k].(string); ok && s != "" {
				texts = append(texts, s)
			}
		}
		if msgs, ok := doc["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					if c, ok := mm["content"].(string); ok && c != "" {
						texts = append(texts, c)
					}
				}
			}
		}
		if cands, ok := doc["invalid_candidates"].([]any); ok {
			for _, c := range cands {
				if cm, ok := c.(map[string]any); ok {
					if txt, ok := cm["text"].(string); ok && txt != "" {
						texts = append(texts, txt)
					}
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan %s: %v", relPath, err)
	}
	return texts
}

func TestFeaturesFastExit_BitForBitDifferential(t *testing.T) {
	var samples []string
	samples = append(samples, loadDiffTextsFromJSONL(t, filepath.Join("eval", "benchmark_v1.jsonl"))...)
	samples = append(samples, loadDiffTextsFromJSONL(t, filepath.Join("eval", "cases.jsonl"))...)
	samples = append(samples, loadDiffTextsFromJSONL(t, filepath.Join("eval", "parity_cases.jsonl"))...)

	if len(samples) < 1000 {
		t.Fatalf("expected >=1000 corpus texts, got %d", len(samples))
	}

	edgeCases := []string{
		"",
		"   ",
		"Clean single-paragraph prompt with normal punctuation, variables like foo_bar, and numbers 42.",
		"First paragraph cleanly formatted.\n\nSecond paragraph cleanly formatted.",
		"Line with trailing space \nNext line.",
		"Line with trailing newline\n",
		"\nLeading newline",
		"Line one\r\nLine two\r\n",
		"First\n\n\nSecond",
		"Tab\tseparated",
		"Double  space inside prose.",
		"Para 1\n- - -\nPara 2",
		"Para 1\n\n---\n\nPara 2",
		"--- \ntitle: test\n---\n\nBody",
		"## ATX Heading ##",
		"<instructions>\n\nFollow rules.\n\n</instructions>",
		"In order to preserve stability, follow every constraint.",
		"Here is some text in order to satisfy the test cleanly.",
		"请注意：务必严格遵守规则。",
		"Pure {\n  \"a\": 1,\n  \"b\": 2\n}",
		"1.\n   Nested list line",
	}
	samples = append(samples, edgeCases...)

	for i, s := range samples {
		fastComp, fastOrig, fastCompTok, fastChanged := localCompressDeterministicCore(s, nil, nil, 0, false, nil, 0, nil, true)
		fullComp, fullOrig, fullCompTok, fullChanged := localCompressDeterministicCore(s, nil, nil, 0, false, nil, 0, nil, false)
		if fastComp != fullComp || fastOrig != fullOrig || fastCompTok != fullCompTok || fastChanged != fullChanged {
			t.Fatalf("differential mismatch at sample %d:\nfast=(changed=%v %d->%d) %q\nfull=(changed=%v %d->%d) %q\ninput=%q",
				i, fastChanged, fastOrig, fastCompTok, fastComp, fullChanged, fullOrig, fullCompTok, fullComp, s)
		}
	}
}

func BenchmarkLocalCompressNoOp(b *testing.B) {
	cleanPrompt := strings.TrimRight(strings.Repeat("You are an engineering assistant focused on concise, exact analysis and minimal diffs. Always cite verified paths and symbols accurately.\n\n", 12), "\n")
	b.ReportAllocs()
	b.SetBytes(int64(len(cleanPrompt)))
	for i := 0; i < b.N; i++ {
		_, _, _, changed := localCompressDeterministicWithPrecomputed(cleanPrompt, nil, nil, 300, true, nil, 0, nil)
		if changed {
			b.Fatalf("expected clean multi-paragraph prose to hit no-op")
		}
	}
}
