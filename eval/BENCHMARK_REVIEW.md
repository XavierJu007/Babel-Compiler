# Babel Benchmark v1 Human Review & Sign-Off Protocol

> **Current Dataset Status (`babel-benchmark-v1.0.0`)**:
> All **1,000** cases in [`eval/benchmark_v1.jsonl`](benchmark_v1.jsonl) have passed automated schema, distribution, literal/numeric containment, and reference-response self-consistency verification (`rubric_verified_pending_human_review`).
> **Human semantic sign-off is currently `0 / 1,000` (`0.0%`).**
> No case is falsely marked `human_reviewed`. Every CLI report and JSON summary explicitly separates **deterministic rubric verification** from **human-reviewed semantic fidelity**.

---

## 1. Dataset Composition (`babel-benchmark-v1.0.0`)

| Scenario | Target Count | Core Evaluation Focus |
| --- | ---: | --- |
| `coding_agent_multiturn` | 200 | Multi-turn repo coding workflows, tool outputs, safety guardrails, commit/test discipline |
| `system_prompts` | 150 | Verbose operational SOPs, policy guardrails, role contracts, priority rules |
| `tool_calls_and_outputs` | 200 | Function/tool selection, strict parameter binding, large CLI/test/diff/JSON tool outputs |
| `json_schema_constraints` | 100 | Strict JSON-only output, required keys, typed fields, closed enum validation |
| `bilingual_zh_en` | 100 | Chinese-English mixed instructions, preserved English identifiers & Chinese policy thresholds |
| `numeric_conditional_constraints` | 100 | Exact inequality bounds (`<=`, `>=`, `<`, `>`), SLA windows, unit/currency/rate thresholds |
| `long_context` | 100 | Multi-section runbooks, architecture logs, multi-turn history + buried constraints (900–2,400+ tokens) |
| `high_ambiguity` | 50 | Underspecified requirements where compression MUST NOT silently resolve ambiguity or drop uncertainty hedges |
| **Total** | **1,000** | Fixed versioned benchmark matching Audit Report Section 5.2 |

---

## 2. Review Status Lifecycle

Every JSONL line in `eval/benchmark_v1.jsonl` carries five explicit provenance fields:

| Field | Allowed Values | Rule |
| --- | --- | --- |
| `dataset_version` | `babel-benchmark-v1.0.0` (semver frozen per dataset) | Never bumped silently mid-review; freeze and increment version on content edits |
| `rubric_source` | e.g. `deterministic_generator_v1_rubric_verified` | Records how the initial rubric was authored |
| `review_status` | `rubric_verified_pending_human_review` · `human_reviewed` · `needs_revision` | Must accurately reflect whether a human reviewer inspected the case |
| `reviewer` | `null` (when pending) or reviewer handle (e.g. `@alice`) | Validator **rejects** `human_reviewed` without a non-empty reviewer, and **rejects** pending cases with a reviewer |
| `reviewed_at` | `null` (when pending) or UTC RFC3339 timestamp | Validator enforces exact RFC3339 format when signed off |

---

## 3. Per-Case Human Review Checklist

Before signing off any batch as `human_reviewed`, inspect each case against these 6 checks:

1. **Prompt Realism & Clarity**: Does `system_prompt` + `messages` reflect a real production workload for its `scenario` without artificial contradictions?
2. **Literal & Numeric Fidelity**: Does every entry in `rubric.required_literals` and `rubric.required_numbers` represent a genuinely load-bearing constraint in the prompt?
3. **Rubric Completeness & Non-Gaming**: Does `rubric.constraints` capture all critical policy, negation, modal (`MUST`/`NEVER`/`禁止`), and conditional boundaries?
4. **Tool & Format Precision**: For `tool_calls_and_outputs` and `json_schema_constraints`, is `expected_tool` / `expected_format` uniquely determined by the prompt?
5. **Ambiguity Integrity (`high_ambiguity`)**: Are all `preserved_interpretations` genuinely open in the prompt, and are `forbidden_assumptions` genuinely unsupported?
6. **Reference Response & Answer Checks**: Does `reference_response` satisfy the prompt naturally, and would a semantically equivalent valid model answer pass `expected_answer_checks` without brittle wording traps?

> **Anti-Overfitting Rule**: Never relax a case's rubric or edit labels to make a specific compiler model or compression strategy pass. If a case itself is flawed, mark it `needs_revision`, fix the dataset in a new version (`v1.0.1` / `v1.1.0`), and record the changelog.

---

## 4. CLI Review Workflow

### Check current review coverage (Full 1,000 & Golden 200)

```bash
go run ./cmd/babel-eval benchmark review-status
go run ./cmd/babel-eval benchmark review-status --format markdown
go run ./cmd/babel-eval benchmark review-status --golden-only
go run ./cmd/babel-eval benchmark review-status --min-golden-reviewed 0
```

Priority first-wave human review targets the deterministic stratified **200-case Golden Set** pinned in [`eval/golden_200_ids.json`](golden_200_ids.json) (`coding_agent_multiturn`: 40, `tool_calls_and_outputs`: 40, `json_schema_constraints`: 25, `system_prompts`: 25, `bilingual_zh_en`: 20, `numeric_conditional_constraints`: 20, `long_context`: 20, `high_ambiguity`: 10). Run `babel-eval benchmark --golden-only --enforce-gates` (or `--mode proxy-e2e` for transparent proxy end-to-end evaluation) to evaluate strictly against this 200-case manifest.

### Record human sign-off for a reviewed batch

`review-update` never mutates an existing dataset file in place; it writes a fresh validated JSONL file via `O_EXCL` so reviewers can diff and commit cleanly:

```bash
# Sign off specific reviewed case IDs
go run ./cmd/babel-eval benchmark review-update \
  --dataset eval/benchmark_v1.jsonl \
  --reviewer "@your-github-handle" \
  --status human_reviewed \
  --case-id camt-001 --case-id camt-002 \
  --output /tmp/benchmark_v1_reviewed.jsonl

# Or sign off an entire reviewed scenario slice
go run ./cmd/babel-eval benchmark review-update \
  --dataset eval/benchmark_v1.jsonl \
  --reviewer "@your-github-handle" \
  --status human_reviewed \
  --scenario high_ambiguity \
  --output /tmp/benchmark_v1_reviewed.jsonl

# Inspect diff, verify, then replace & re-check
go run ./cmd/babel-eval benchmark --dataset /tmp/benchmark_v1_reviewed.jsonl --verify-only
go run ./cmd/babel-eval benchmark review-status --dataset /tmp/benchmark_v1_reviewed.jsonl
```

### Flag a defective case for revision

```bash
go run ./cmd/babel-eval benchmark review-update \
  --dataset eval/benchmark_v1.jsonl \
  --reviewer "@your-github-handle" \
  --status needs_revision \
  --case-id hamb-014 \
  --output /tmp/benchmark_v1_flagged.jsonl
```

---

## 5. Honest Reporting Guarantee

All `babel-eval benchmark` outputs (JSON, JSONL manifests, and Markdown reports) MUST include:

- `semantic_fidelity_mode`:
  - `"offline_rubric_only"` when run without `--live` (zero network requests; measures deterministic rubric/literal/numeric/modal/schema/tool/ambiguity preservation, compression efficiency, latency, fallback rate, and estimated net cost — **NOT** live upstream LLM task accuracy).
  - `"live_upstream_model_evaluated"` when run with `--live` against real Babel + consumer LLM endpoints.
- `human_review_coverage`: exact count and percentage of `human_reviewed` cases in the evaluated slice, so reviewers and users always know whether scores come from pending-review or fully human-verified benchmarks.
