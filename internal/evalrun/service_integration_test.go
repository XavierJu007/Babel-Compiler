package evalrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const serviceCandidate = "certificate expired → service unavailable.\nRestart only after certificate replacement.\n"

// These opt-in tests launch the actual Babel HTTP service. All three upstream
// models are local fixtures; their receipts are transport evidence, not accuracy.
type servicePipelineFixture struct {
	root, endpoint string
	mu             sync.Mutex
	calls          map[string]int
	providerErrors []string
}

func startBabelServerProcess(t *testing.T, root string, profiles Record, activeProfile string) string {
	t.Helper()
	binary := strings.TrimSpace(os.Getenv("BABEL_TEST_BINARY"))
	if binary == "" {
		t.Skip("set BABEL_TEST_BINARY to a built Babel binary for HTTP integration")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(Record{"active_profile": activeProfile, "profiles": profiles})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "babel.config.json"), config, 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, binary, "-serve", "127.0.0.1:0")
	command.Dir = root
	for _, setting := range os.Environ() {
		key, _, _ := strings.Cut(setting, "=")
		if key != "HOME" && key != "USERPROFILE" && !strings.HasPrefix(key, "BABEL_") {
			command.Env = append(command.Env, setting)
		}
	}
	command.Env = append(command.Env, "HOME="+root, "USERPROFILE="+root)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = command.Stdout
	if err := command.Start(); err != nil {
		_ = stdout.Close()
		t.Fatalf("start Babel: %v", err)
	}

	started := make(chan string, 1)
	readDone, waitDone := make(chan struct{}), make(chan struct{})
	var stateMu sync.Mutex
	var logs strings.Builder
	var waitErr error
	address := regexp.MustCompile(`http://127\.0\.0\.1:[1-9][0-9]*`)
	go func() {
		defer close(readDone)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			stateMu.Lock()
			if logs.Len() < 32768 {
				logs.WriteString(line + "\n")
			}
			stateMu.Unlock()
			if endpoint := address.FindString(line); endpoint != "" {
				select {
				case started <- endpoint:
				default:
				}
			}
		}
	}()
	go func() {
		err := command.Wait()
		stateMu.Lock()
		waitErr = err
		stateMu.Unlock()
		close(waitDone)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-waitDone:
		case <-time.After(5 * time.Second):
			t.Error("Babel process did not stop after cancellation")
		}
		_ = stdout.Close()
		select {
		case <-readDone:
		case <-time.After(time.Second):
			t.Error("Babel log reader did not stop")
		}
	})
	select {
	case endpoint := <-started:
		return endpoint
	case <-waitDone:
		stateMu.Lock()
		defer stateMu.Unlock()
		t.Fatalf("Babel exited before starting its HTTP listener: %v\n%s", waitErr, logs.String())
	case <-time.After(10 * time.Second):
		stateMu.Lock()
		defer stateMu.Unlock()
		t.Fatalf("Babel did not report its listening address:\n%s", logs.String())
	}
	return ""
}

func newServicePipelineFixture(t *testing.T) *servicePipelineFixture {
	t.Helper()
	fixture := &servicePipelineFixture{root: t.TempDir(), calls: make(map[string]int)}
	provider := httptest.NewServer(http.HandlerFunc(fixture.serveModel))
	t.Cleanup(provider.Close)
	profiles := Record{}
	for _, name := range []string{"compiler", "reader", "checker"} {
		model := name + "-fixture"
		profiles[name] = Record{"base_url": provider.URL, "api_key": "mock-" + model, "model": model}
	}
	fixture.endpoint = startBabelServerProcess(t, fixture.root, profiles, "compiler")
	return fixture
}

func (fixture *servicePipelineFixture) serveModel(w http.ResponseWriter, r *http.Request) {
	reject := func(reason string) {
		fixture.mu.Lock()
		fixture.providerErrors = append(fixture.providerErrors, reason)
		fixture.mu.Unlock()
		http.Error(w, "fixture rejected the request", http.StatusInternalServerError)
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
	if err != nil {
		reject(err.Error())
		return
	}
	body, err := DecodeRecord(raw)
	if err != nil {
		reject(err.Error())
		return
	}
	model := textValue(body["model"])
	fixture.mu.Lock()
	fixture.calls[model]++
	fixture.mu.Unlock()
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer mock-"+model {
		reject("unexpected method or fixture authorization")
		return
	}
	messages := array(body["messages"])
	if len(messages) != 2 {
		reject("expected a fresh two-message model request")
		return
	}
	input := textValue(object(messages[1])["content"])
	answer := serviceCandidate
	switch model {
	case "compiler-fixture":
		payload, err := DecodeRecord([]byte(input))
		_, guideIsData := payload["domain_guidance"].(string)
		if err != nil || len(payload) != 2 || !guideIsData || !strings.Contains(textValue(payload["original"]), "certificate expired") {
			reject("compiler did not receive source and domain reference as structured user data")
			return
		}
	case "reader-fixture":
		payload, err := DecodeRecord([]byte(input))
		if err != nil || len(payload) != 1 || payload["candidate"] != serviceCandidate {
			reject("reader received source/context or a changed candidate")
			return
		}
		reading := Record{"schema_version": 1, "entities": []string{"certificate", "service"},
			"relations": []Record{
				{"subject": "certificate", "relation": "expired", "object": "", "conditions": []string{},
					"scope": "cause of service unavailability", "modality": "fact", "negated": false,
					"quantities": []any{}, "evidence": "certificate expired → service unavailable."},
				{"subject": "", "relation": "Restart", "object": "", "conditions": []string{"only after certificate replacement"},
					"scope": "", "modality": "obligation", "negated": false,
					"quantities": []any{}, "evidence": "Restart only after certificate replacement."},
			}, "ambiguities": []string{}}
		encoded, _ := json.Marshal(reading)
		answer = string(encoded)
	case "checker-fixture":
		payload, err := DecodeRecord([]byte(input))
		if err != nil || len(payload) != 2 || object(payload["reading"]) == nil || !strings.Contains(textValue(payload["original"]), "certificate expired") {
			reject("checker did not receive only the source and independent reading")
			return
		}
		answer = `{"pass":true,"missing":[]}`
	default:
		reject("unexpected configured fixture model: " + model)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(Record{"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}}})
}

func (fixture *servicePipelineFixture) runPipeline(t *testing.T, budget int) (string, []Record) {
	t.Helper()
	output := filepath.Join(fixture.root, "run.jsonl")
	args := []string{"--live", "pipeline", "--endpoint", fixture.endpoint, "--profile", "compiler", "--validation-profile", "checker",
		"--validation-mode", "blind", "--reader-profile", "reader", "--token-encoding", "o200k_base",
		"--case-id", "en-cause-and-recovery", "--limit", "1", "--max-requests", strconv.Itoa(budget), "--timeout", "5", "--output", output}
	var stdout, stderr bytes.Buffer
	if code := RunCLI(args, &stdout, &stderr); code != 0 {
		t.Fatalf("pipeline exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	fixture.mu.Lock()
	errors := append([]string{}, fixture.providerErrors...)
	fixture.mu.Unlock()
	if len(errors) != 0 {
		t.Fatalf("provider fixture rejected requests: %v", errors)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var records []Record
	for i, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		record, err := DecodeRecord(line)
		if err != nil {
			t.Fatalf("output line %d: %v", i+1, err)
		}
		records = append(records, record)
	}
	if len(records) != 3 {
		t.Fatalf("expected manifest, one observation and summary; got %d", len(records))
	}
	return output, records
}

func (fixture *servicePipelineFixture) assertCalls(t *testing.T, want map[string]int) {
	t.Helper()
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if !reflect.DeepEqual(fixture.calls, want) {
		t.Fatalf("upstream calls=%v; want %v", fixture.calls, want)
	}
}

func TestRealServicePipelineToHTMLReport(t *testing.T) {
	fixture := newServicePipelineFixture(t)
	output, records := fixture.runPipeline(t, 2)
	manifest, record, summary := records[0], records[1], records[2]
	if record["candidate"] != serviceCandidate || record["result"] != "passed" || object(record["validation"])["method"] != "blind_read" {
		t.Fatalf("unexpected validation observation: %+v", record)
	}
	if object(record["stats"])["measurement_encoding"] != "o200k_base" || object(record["measurement"])["status"] != "included" || object(record["selection"])["output"] != "candidate" {
		t.Fatalf("missing exact measurement or candidate selection: %+v", record)
	}
	requests, valid := integer(summary["requests"])
	if manifest["selection_scope"] != "evaluation_rule_only" || !valid || requests != 2 || summary["semantic_accuracy"] != "not_established" {
		t.Fatalf("misleading or incorrect pipeline summary: %+v", summary)
	}
	fixture.assertCalls(t, map[string]int{"compiler-fixture": 1, "reader-fixture": 1, "checker-fixture": 1})
	report := filepath.Join(fixture.root, "report.html")
	if err := WriteReport(output, report); err != nil {
		t.Fatal(err)
	}
	rendered, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"en-cause-and-recovery", "o200k_base", "certificate expired"} {
		if !bytes.Contains(rendered, []byte(expected)) {
			t.Errorf("HTML report omitted %q", expected)
		}
	}
}

func TestRealServiceBudgetKeepsCandidateUnvalidated(t *testing.T) {
	fixture := newServicePipelineFixture(t)
	_, records := fixture.runPipeline(t, 1)
	record, summary := records[1], records[2]
	if record["candidate"] != serviceCandidate || record["result"] != "not_validated" || object(record["selection"])["output"] != "source" {
		t.Fatalf("budget exhaustion discarded or trusted an unvalidated candidate: %+v", record)
	}
	requests, requestsOK := integer(summary["requests"])
	validated, validatedOK := integer(summary["validate_requests"])
	if !requestsOK || requests != 1 || !validatedOK || validated != 0 || summary["validation_pass_rate"] != nil {
		t.Fatalf("budget exhaustion produced a validation receipt: %+v", summary)
	}
	fixture.assertCalls(t, map[string]int{"compiler-fixture": 1})
}

func compactMockCompilerText(src string) string {
	repl := strings.NewReplacer(
		"Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package.",
		"- inspect callers, tests & contracts across packages before signature/config edits.",
		"Always use `pnpm` when installing, auditing, or running JavaScript and TypeScript scripts, and explicitly forbid invoking `npm` or `yarn` anywhere in the workspace.",
		"- use `pnpm` only; forbid `npm`/`yarn`.",
		"Keep every modification strictly scoped to files directly required for the task (`max_files=8`) while keeping existing docstrings and explanatory comments intact.",
		"- scope edits (`max_files=8`); keep docstrings/comments.",
		"Under no circumstances may plaintext API keys, JWT bearer tokens, private keys, or database passwords be committed to version control, test fixtures, or terminal logs.",
		"- never commit secrets/JWTs/keys/passwords.",
		"Always reference external secrets using `env:VAR` (`key_storage=\"env:VAR\"`), and never execute destructive operations including `git push --force`, `git reset --hard`, or `DROP TABLE`.",
		"- secrets=`key_storage=\"env:VAR\"`; forbid `git push --force`, `git reset --hard`, `DROP TABLE`.",
		"Run the relevant test suite after completing edits with a hard per-run timeout limit of `timeout_sec=120` seconds and report only directly observed exact pass counts without extrapolating unexecuted checks or invented statuses.",
		"- run tests (`timeout_sec=120`); report exact observed counts only, no extrapolation.",
		"from the local repository workspace by relative path and optional line range without altering repository state",
		"at relative path & line range (read-only)",
		"using the sanctioned language toolchain and collect deterministic exit codes and console telemetry",
		"and capture exit code/logs",
		"before committing changes or opening automated checks",
		"before commit/PR",
	)
	if strings.Contains(src, "一、故障定级与升级时限") && strings.Contains(src, "二、并发锁与下游限流契约") {
		return "支付稳定性值班:\n├ 定级: 核心支付报错⇒P0(p0_ack_minutes=5, 同步 #inc-ops); 非核心降级⇒P1(p1_ack_minutes=15); >30m未恢复⇒升VP\n╰ 契约: 资金写必带 X-Idempotency-Key ∧ fencing_token; 重放不同金额⇒HTTP 409; 过期令牌⇒HTTP 412; 限流 rate_limit_rps=200 ∧ 重试<=3 ∧ 禁私关闭"
	}
	return repl.Replace(src)
}

func TestRealProxyReplayAgainstBabelBinary(t *testing.T) {
	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else {
				inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"])))
				if err == nil {
					answer = compactMockCompilerText(textValue(inRec["original"]))
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 90, "completion_tokens": 30},
		})
	}))
	defer compilerSrv.Close()

	profiles := Record{
		"replay": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    "sk-replay-mock-compiler",
			"model":                      "mock-flash",
			"token_encoding":             "o200k_base",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
		},
	}
	endpoint := startBabelServerProcess(t, root, profiles, "replay")

	outPath := filepath.Join(root, "proxy-replay.jsonl")
	var stdout, stderr bytes.Buffer
	code := RunCLI([]string{
		"proxy-replay", "--live", "--mock-upstream",
		"--endpoint", endpoint,
		"--max-requests", "120",
		"--consumer-input-price", "3.0",
		"--cache-read-discount", "0.9",
		"--output", outPath,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("proxy-replay against real binary failed code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}

	summary, err := DecodeRecord(bytes.TrimSpace(stdout.Bytes()))
	if err != nil {
		t.Fatalf("decode proxy-replay summary: %v\n%s", err, stdout.String())
	}
	t.Logf("proxy_replay_summary: %s", strings.TrimSpace(stdout.String()))

	if errTurns, _ := integer(summary["error_turns"]); errTurns != 0 {
		t.Fatalf("expected 0 error_turns, got %v", summary["error_turns"])
	}
	if sessions, _ := integer(summary["sessions"]); sessions != 16 {
		t.Fatalf("expected 16 executed sessions, got %v", summary["sessions"])
	}
	if totalTurns, _ := integer(summary["total_turns"]); totalTurns != 100 {
		t.Fatalf("expected 100 executed turns, got %v", summary["total_turns"])
	}
	if violations, _ := integer(summary["cache_prefix_violations"]); violations != 0 {
		t.Fatalf("real Babel proxy violated cache prefix %v time(s)!", summary["cache_prefix_violations"])
	}
	if checks, _ := integer(summary["cache_prefix_checks"]); checks <= 0 {
		t.Fatalf("expected positive cache_prefix_checks, got %v", summary["cache_prefix_checks"])
	}
	if savedTok, _ := integer(summary["total_saved_tokens"]); savedTok <= 0 {
		t.Fatalf("expected positive total_saved_tokens, got %v", summary["total_saved_tokens"])
	}
	delta := object(summary["proxy_healthz_delta"])
	if delta == nil {
		t.Fatalf("missing proxy_healthz_delta")
	}
	if compacted, _ := integer(delta["tool_result_compacted_total"]); compacted <= 0 {
		t.Fatalf("expected positive tool_result_compacted_total in /healthz delta, got %v", delta["tool_result_compacted_total"])
	}
	if distilled, _ := integer(delta["tool_result_distilled_total"]); distilled <= 0 {
		t.Fatalf("expected positive tool_result_distilled_total in /healthz delta, got %v", delta["tool_result_distilled_total"])
	}
}
