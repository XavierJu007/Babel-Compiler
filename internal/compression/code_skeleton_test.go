package compression

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func buildSampleGoSource() string {
	return strings.TrimLeft(`
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	DefaultMaxRetries = 3
	DefaultTimeoutSec = 30
	internalSeed      = 42
)

var (
	ErrRouteNotFound = errors.New("route not found")
	errTokenExpired  = errors.New("token expired")
	internalCache    = map[string]string{"a": "b"}
)

type RouteConfig struct {
	Host    string `+"`json:\"host\"`"+`
	Port    int    `+"`json:\"port\"`"+`
	Timeout int    `+"`json:\"timeout\"`"+`
}

type Router interface {
	Dispatch(ctx context.Context, req *http.Request) error
}

type RouteAlias = RouteConfig

func IsLocal(host string) bool {
	return host == "127.0.0.1" || host == "localhost"
}

func (c *RouteConfig) Validate(ctx context.Context, raw string) error {
	if c == nil {
		return ErrRouteNotFound
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errTokenExpired
	}
	// TODO: enforce strict TLS hostname validation
	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return fmt.Errorf("bad payload: %w", err)
	}
	if c.Port <= 0 || c.Port > 65535 {
		panic("invalid port configured")
	}
	if _, ok := payload["target"]; !ok {
		return fmt.Errorf("missing target in %s", c.Host)
	}
	return nil
}

func ProcessBatch(ctx context.Context, items []string) ([]string, error) {
	out := make([]string, 0, len(items))
	for i, item := range items {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		norm := strings.ToLower(strings.TrimSpace(item))
		if norm == "" {
			continue
		}
		if strings.HasPrefix(norm, "skip:") {
			continue
		}
		out = append(out, fmt.Sprintf("%03d:%s", i, norm))
	}
	if len(out) == 0 {
		return nil, ErrRouteNotFound
	}
	return out, nil
}
`, "\n")
}

func addLineGutter(src string, startLine int, style string) string {
	lines := strings.Split(strings.TrimSuffix(src, "\n"), "\n")
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		ln := startLine + i
		switch style {
		case "arrow":
			fmt.Fprintf(&b, "%6d→%s", ln, l)
		case "colon":
			fmt.Fprintf(&b, "%d: %s", ln, l)
		case "tab":
			fmt.Fprintf(&b, "%d\t%s", ln, l)
		case "pipe":
			fmt.Fprintf(&b, "%4d | %s", ln, l)
		default:
			b.WriteString(l)
		}
	}
	return b.String()
}

func TestDistillCodeToSkeletonGoASTAndGutters(t *testing.T) {
	raw := buildSampleGoSource()

	// Find exact 1-based line numbers of Validate and ProcessBatch bodies in raw.
	rawLines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	findLine := func(substr string) int {
		for i, l := range rawLines {
			if strings.Contains(l, substr) {
				return i + 1
			}
		}
		t.Fatalf("missing fixture line %q", substr)
		return 0
	}
	valHeader := findLine("func (c *RouteConfig) Validate(")
	procHeader := findLine("func ProcessBatch(")

	for _, tc := range []struct {
		name      string
		style     string
		startLine int
	}{
		{"plain", "plain", 1},
		{"arrow_offset100", "arrow", 100},
		{"colon_offset50", "colon", 50},
		{"tab_offset1", "tab", 1},
		{"pipe_offset200", "pipe", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := addLineGutter(raw, tc.startLine, tc.style)
			skel, ok := DistillCodeToSkeleton(input, "")
			if !ok {
				t.Fatalf("expected Go AST skeleton success for %s", tc.name)
			}
			if len(skel) >= len(input) {
				t.Fatalf("expected skeleton smaller than input: %d >= %d", len(skel), len(input))
			}

			// Package, compact imports, types, exported const/var + error sentinel, tiny func verbatim.
			for _, want := range []string{
				"package router",
				"import (...) // 6 imports",
				"DefaultMaxRetries = 3",
				"ErrRouteNotFound = errors.New(",
				"errTokenExpired",
				"type RouteConfig struct",
				"type Router interface",
				"type RouteAlias = RouteConfig",
				"func IsLocal(host string) bool {",
				`return host == "127.0.0.1" || host == "localhost"`,
				"func (c *RouteConfig) Validate(ctx context.Context, raw string) error {",
				"func ProcessBatch(ctx context.Context, items []string) ([]string, error) {",
				"TODO: enforce strict TLS hostname validation",
				`panic("invalid port configured")`,
			} {
				if !strings.Contains(skel, want) {
					t.Fatalf("%s: skeleton missing %q:\n%s", tc.name, want, skel)
				}
			}
			// Unexported non-sentinel const/var omitted.
			if strings.Contains(skel, "internalSeed") || strings.Contains(skel, "internalCache") {
				t.Fatalf("%s: expected unexported non-sentinel const/var omitted:\n%s", tc.name, skel)
			}
			// Exact 1-based original line numbers shifted by startLine-1!
			shift := tc.startLine - 1
			wantValStart := fmt.Sprintf("[L%d-", valHeader+1+shift)
			wantProcStart := fmt.Sprintf("[L%d-", procHeader+1+shift)
			if !strings.Contains(skel, wantValStart) {
				t.Fatalf("%s: expected exact Validate omitted start %q in:\n%s", tc.name, wantValStart, skel)
			}
			if !strings.Contains(skel, wantProcStart) {
				t.Fatalf("%s: expected exact ProcessBatch omitted start %q in:\n%s", tc.name, wantProcStart, skel)
			}
			// Direct idempotency: running DistillCodeToSkeleton again must not re-fold.
			if skel2, ok2 := DistillCodeToSkeleton(skel, "router.go"); ok2 {
				t.Fatalf("%s: expected direct idempotency, got second skeleton:\n%s", tc.name, skel2)
			}
		})
	}
}

func TestDistillCodeToSkeletonGoPartialSliceWithHintAndXMLTrailer(t *testing.T) {
	sliceSrc := strings.TrimLeft(`
func HandleOne(x int) int {
	a := x + 1
	b := a * 2
	c := b - 3
	d := c + 4
	e := d * 5
	f := e - 6
	g := f + 7
	return g
}

func Tiny(x int) int {
	return x + 1
}
`, "\n")
	numbered := addLineGutter(sliceSrc, 120, "arrow") + "\n<system-reminder>\nKeep this reminder.\n</system-reminder>"
	skel, ok := DistillCodeToSkeleton(numbered, "pkg/calc.go")
	if !ok {
		t.Fatalf("expected partial .go slice with hintPath to skeletonize")
	}
	if strings.Contains(skel, "_babel_synth") {
		t.Fatalf("synthetic package must never leak into output:\n%s", skel)
	}
	if !strings.Contains(skel, "func HandleOne(x int) int { /* [L121-L128, 8 lines omitted] */ }") {
		t.Fatalf("expected exact line numbers L121-L128:\n%s", skel)
	}
	if !strings.Contains(skel, "return x + 1") {
		t.Fatalf("expected tiny function kept verbatim:\n%s", skel)
	}
	if !strings.Contains(skel, "<system-reminder>\nKeep this reminder.\n</system-reminder>") {
		t.Fatalf("expected XML trailer preserved verbatim:\n%s", skel)
	}
}

func TestDistillCodeToSkeletonTSJS(t *testing.T) {
	tsSrc := strings.TrimLeft(`
import React, { useMemo, useState } from 'react';
import { apiClient } from '../api/client';
import type { UserProfile, Role } from '../api/types';

export interface PanelProps {
  userId: string;
  compact?: boolean;
}

export type PanelState = 'idle' | 'loading' | 'ready';

export enum AccessLevel {
  Read = 1,
  Write = 2,
}

export function formatShort(name: string): string {
  return name.trim().toUpperCase();
}

export function UserPanel({ userId, compact }: { userId: string; compact?: boolean }): { html: string } {
  const re = /\{escaped_brace\}/g;
  const cleaned = userId.replace(re, '');
  const parts: string[] = [];
  parts.push(cleaned);
  parts.push(compact ? 'compact' : 'full');
  // TODO: add avatar prefetching
  parts.push('header');
  parts.push('footer');
  return { html: parts.join(':') };
}

export class SessionStore {
  private readonly items: Map<string, UserProfile> = new Map();

  size(): number {
    return this.items.size;
  }

  async refresh(
    token: string,
    role: Role,
  ): Promise<UserProfile[]> {
    const res = await apiClient.fetchUsers(token);
    const filtered: UserProfile[] = [];
    for (const u of res) {
      if (u.role === role) {
        filtered.push(u);
      }
    }
    for (const u of filtered) {
      this.items.set(u.id, u);
    }
    return filtered;
  }
}
`, "\n")

	numbered := addLineGutter(tsSrc, 1, "colon")
	skel, ok := DistillCodeToSkeleton(numbered, "src/UserPanel.tsx")
	if !ok {
		t.Fatalf("expected TS/JS skeletonization to succeed")
	}
	for _, want := range []string{
		"import ... // 3 imports",
		"export interface PanelProps",
		"export type PanelState",
		"export enum AccessLevel",
		"export function formatShort(name: string): string {",
		"return name.trim().toUpperCase();",
		"export function UserPanel({ userId, compact }: { userId: string; compact?: boolean }): { html: string } {",
		"lines omitted] */",
		"TODO: add avatar prefetching",
		"export class SessionStore {",
		"async refresh(",
		"size(): number {",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("TS skeleton missing %q:\n%s", want, skel)
		}
	}
	// Content-only auto-detection without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(tsSrc, ""); !ok2 || !strings.Contains(skelNoHint, "export class SessionStore") {
		t.Fatalf("expected TS auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotent on second call.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "src/UserPanel.tsx"); ok3 {
		t.Fatalf("expected TS skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonPython(t *testing.T) {
	pySrc := strings.TrimLeft(`
import os
import sys
from typing import (
    Dict,
    List,
    Optional,
)

MAX_BATCH = 64

def tiny_helper(x: int) -> int:
    return x * 2

@dataclass
class JobRunner:
    """Executes queued background jobs safely.

    Detailed internal notes about thread pools and retries.
    """

    concurrency: int = 4

    @staticmethod
    def normalize_id(raw: str) -> str:
        return raw.strip().lower()

    async def run_batch(
        self,
        jobs: List[Dict[str, str]],
        timeout: Optional[float] = None,
    ) -> int:
        """Process a batch of jobs and return completed count.

        More docstring details that should be collapsed.
        """
        fake_code = """
def not_a_real_function():
    pass
"""
        completed = 0
        # FIXME: propagate cancellation timeout
        for job in jobs:
            key = self.normalize_id(job.get("id", ""))
            if not key:
                continue
            if timeout is not None and timeout <= 0:
                break
            completed += 1
        _ = fake_code
        return completed
`, "\n")

	numbered := addLineGutter(pySrc, 10, "arrow")
	skel, ok := DistillCodeToSkeleton(numbered, "")
	if !ok {
		t.Fatalf("expected Python skeletonization to succeed")
	}
	for _, want := range []string{
		"import ...  # 3 imports",
		"MAX_BATCH = 64",
		"def tiny_helper(x: int) -> int:",
		"return x * 2",
		"@dataclass",
		"class JobRunner:",
		`"""Executes queued background jobs safely."""`,
		"@staticmethod",
		"def normalize_id(raw: str) -> str:",
		"async def run_batch(",
		`"""Process a batch of jobs and return completed count."""`,
		"# [L",
		"lines omitted]",
		"FIXME: propagate cancellation timeout",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("Python skeleton missing %q:\n%s", want, skel)
		}
	}
	if strings.Contains(skel, "not_a_real_function") {
		t.Fatalf("fake def inside triple-quoted string must not be extracted:\n%s", skel)
	}
	if skelAgain, ok2 := DistillCodeToSkeleton(skel, "runner.py"); ok2 {
		t.Fatalf("expected Python skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonRust(t *testing.T) {
	rsSrc := strings.TrimLeft(`
use std::collections::HashMap;
use std::fmt;
use std::sync::Arc;

#[derive(Debug, Clone)]
pub struct LedgerEntry {
    pub id: String,
    pub tokens: u64,
}

pub enum Verdict {
    Allow,
    Deny(String),
}

pub trait Evaluator {
    fn evaluate<'a>(&self, entry: &'a LedgerEntry) -> Verdict;
}

impl Evaluator for HashMap<String, u64> {
    fn evaluate<'a>(&self, entry: &'a LedgerEntry) -> Verdict {
        let brace_char = '{';
        let raw_tpl = r#"{ "fake": "brace }" }"#;
        /* nested /* comment with } */ still comment */
        let mut total = entry.tokens;
        if let Some(prev) = self.get(&entry.id) {
            total += *prev;
        }
        if total == 0 {
            // TODO: emit metric for zero-token entry
            return Verdict::Deny(format!("empty {} {}", brace_char, raw_tpl));
        }
        if total > 1_000_000 {
            panic!("overflow detected");
        }
        Verdict::Allow
    }
}

pub fn quick_sum(a: u64, b: u64) -> u64 {
    a + b
}

pub async fn process_stream<T>(items: Vec<Arc<T>>) -> usize
where
    T: fmt::Debug + Send + Sync,
{
    let mut count = 0usize;
    for item in items {
        let repr = format!("{:?}", item);
        if repr.is_empty() {
            continue;
        }
        if repr.len() > 1024 {
            continue;
        }
        count += 1;
    }
    count
}
`, "\n")

	numbered := addLineGutter(rsSrc, 1, "pipe")
	skel, ok := DistillCodeToSkeleton(numbered, "")
	if !ok {
		t.Fatalf("expected Rust skeletonization to succeed")
	}
	for _, want := range []string{
		"use ...; // 3 use imports",
		"#[derive(Debug, Clone)]",
		"pub struct LedgerEntry {",
		"pub enum Verdict {",
		"pub trait Evaluator {",
		"impl Evaluator for HashMap<String, u64> {",
		"fn evaluate<'a>(&self, entry: &'a LedgerEntry) -> Verdict {",
		"lines omitted] */",
		"TODO: emit metric for zero-token entry",
		`panic!("overflow detected")`,
		"pub fn quick_sum(a: u64, b: u64) -> u64 {",
		"a + b",
		"pub async fn process_stream<T>(items: Vec<Arc<T>>) -> usize",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("Rust skeleton missing %q:\n%s", want, skel)
		}
	}
	if skelAgain, ok2 := DistillCodeToSkeleton(skel, "lib.rs"); ok2 {
		t.Fatalf("expected Rust skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonFallbackOnSyntaxErrorAndShortSnippets(t *testing.T) {
	// 1) Invalid Go syntax fails cleanly without panicking.
	brokenGo := "package broken\nfunc a() {\n  if true {\n    x := 1\n" + strings.Repeat("  x++\n", 50)
	if _, ok := DistillCodeToSkeleton(brokenGo, "broken.go"); ok {
		t.Fatalf("expected invalid Go syntax to return ok=false")
	}
	// And distillToolResultCode gracefully falls back to head/tail + anchor logic.
	lines := strings.Split(brokenGo, "\n")
	out := DistillToolResultCode(lines, len(brokenGo))
	if !strings.Contains(out, "[Babel 历史工具输出蒸馏：保留首尾与结构签名，原 ") || !strings.Contains(out, "... [omitted ") {
		t.Fatalf("expected head/tail fallback on invalid Go syntax, got:\n%s", out)
	}

	// 2) Short valid Go file (< 45 lines) stays on standard distillToolResultCode path (no AST骨架).
	shortGo := buildSampleGoSource()
	shortLines := strings.Split(strings.TrimSuffix(shortGo, "\n"), "\n")
	if len(shortLines) >= 45 {
		shortLines = shortLines[:35]
	}
	shortOut := DistillToolResultCode(shortLines, len(strings.Join(shortLines, "\n")))
	if strings.Contains(shortOut, "AST骨架") {
		t.Fatalf("expected <45 line snippet not to invoke AST skeleton, got:\n%s", shortOut)
	}

	// 3) Large (>= 45 lines) valid Go file triggers AST skeleton inside DistillToolResultDeterministic
	// and satisfies epoch >=40% reduction + idempotency.
	var bigGo strings.Builder
	bigGo.WriteString("package engine\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"strings\"\n)\n\ntype Engine struct {\n\tName string\n}\n\n")
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&bigGo, "func (e *Engine) Step%02d(ctx context.Context, input string) (string, error) {\n", i)
		for j := 1; j <= 10; j++ {
			fmt.Fprintf(&bigGo, "\tval%d := fmt.Sprintf(\"engine=%%s step=%d line=%d payload=%%s\", e.Name, strings.TrimSpace(input))\n", j, i, j)
			fmt.Fprintf(&bigGo, "\t_ = val%d\n", j)
		}
		bigGo.WriteString("\treturn input, nil\n}\n\n")
	}
	rawBig := addLineGutter(bigGo.String(), 1, "arrow")
	distilled, origTok, compTok, changed := DistillToolResultDeterministic(rawBig, "epoch", nil)
	if !changed || compTok*100 > origTok*60 {
		t.Fatalf("expected AST skeleton to satisfy epoch >=40%% reduction: changed=%v %d->%d", changed, origTok, compTok)
	}
	if !strings.Contains(distilled, "[Babel 历史工具输出蒸馏：保留首尾与结构签名（AST骨架/Go）") {
		t.Fatalf("expected AST骨架/Go header in distilled output:\n%s", distilled)
	}
	for i := 1; i <= 8; i++ {
		sig := fmt.Sprintf("func (e *Engine) Step%02d(", i)
		if !strings.Contains(distilled, sig) {
			t.Fatalf("distilled AST skeleton missing signature %q:\n%s", sig, distilled)
		}
	}
	// Idempotent second pass.
	if out2, _, _, ch2 := DistillToolResultDeterministic(distilled, "epoch", nil); ch2 || out2 != distilled {
		t.Fatalf("expected DistillToolResultDeterministic idempotent on AST skeleton output")
	}

	// 4) Non-code plain text / JSON must return ok=false.
	if _, ok := DistillCodeToSkeleton(`{"a": 1, "b": 2}`+"\n"+strings.Repeat("plain text line\n", 60), ""); ok {
		t.Fatalf("expected plain/JSON text to return ok=false")
	}
}

func makeBenchGoSource(numFuncs int) string {
	var b strings.Builder
	b.WriteString("package benchpkg\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\t\"net/http\"\n\t\"strings\"\n)\n\ntype Server struct {\n\tAddr string\n\tTimeout int\n}\n\n")
	for i := 0; i < numFuncs; i++ {
		fmt.Fprintf(&b, "func (s *Server) Handle%03d(ctx context.Context, w http.ResponseWriter, r *http.Request) error {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "\tv%d := fmt.Sprintf(\"%%s:%%d:%d\", strings.TrimSpace(r.URL.Path), %d)\n", j, i, j)
		}
		b.WriteString("\t_ = v0\n\treturn nil\n}\n\n")
	}
	return addLineGutter(b.String(), 1, "arrow")
}

func makeBenchTSSource(numMethods int) string {
	var b strings.Builder
	b.WriteString("import { Request, Response } from 'express';\nimport { Logger } from './logger';\n\nexport interface HandlerConfig {\n  timeoutMs: number;\n}\n\nexport class ApiController {\n")
	for i := 0; i < numMethods; i++ {
		fmt.Fprintf(&b, "  async handle%03d(req: Request, res: Response): Promise<void> {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "    const v%d = `${req.path}:${%d}:${%d}`;\n", j, i, j)
		}
		b.WriteString("    res.json({ ok: true, v0 });\n  }\n\n")
	}
	b.WriteString("}\n")
	return addLineGutter(b.String(), 1, "colon")
}

func makeBenchPythonSource(numFuncs int) string {
	var b strings.Builder
	b.WriteString("import os\nimport json\nfrom typing import Dict, List\n\nclass Pipeline:\n    \"\"\"Main processing pipeline.\"\"\"\n\n")
	for i := 0; i < numFuncs; i++ {
		fmt.Fprintf(&b, "    def stage_%03d(self, items: List[Dict[str, str]]) -> int:\n        \"\"\"Run stage %d.\"\"\"\n", i, i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "        val_%d = len(items) + %d + %d\n", j, i, j)
		}
		b.WriteString("        return val_0\n\n")
	}
	return addLineGutter(b.String(), 1, "arrow")
}

func makeBenchRustSource(numFns int) string {
	var b strings.Builder
	b.WriteString("use std::collections::HashMap;\nuse std::io;\n\npub struct Engine {\n    pub name: String,\n}\n\nimpl Engine {\n")
	for i := 0; i < numFns; i++ {
		fmt.Fprintf(&b, "    pub fn step_%03d(&self, input: &str) -> io::Result<usize> {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "        let v%d = input.len() + %d + %d;\n", j, i, j)
		}
		b.WriteString("        Ok(v0)\n    }\n\n")
	}
	b.WriteString("}\n")
	return addLineGutter(b.String(), 1, "pipe")
}

func BenchmarkDistillCodeToSkeletonGo(b *testing.B) {
	src := makeBenchGoSource(12) // ~260 lines
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "server.go"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonTS(b *testing.B) {
	src := makeBenchTSSource(12) // ~260 lines
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "controller.ts"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonPython(b *testing.B) {
	src := makeBenchPythonSource(12) // ~260 lines
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "pipeline.py"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonRust(b *testing.B) {
	src := makeBenchRustSource(12) // ~260 lines
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "engine.rs"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func TestDistillCodeToSkeletonRedTeamP1Regressions(t *testing.T) {
	t.Run("TSJS_default_stmt_and_type_alias_never_swallow_following_decl", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			semi string
		}{
			{name: "with_semicolons", semi: ";"},
			{name: "semi_false", semi: ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var b strings.Builder
				b.WriteString("import express from 'express'" + tc.semi + "\n")
				b.WriteString("import helmet from 'helmet'" + tc.semi + "\n\n")
				b.WriteString("app.use(helmet())" + tc.semi + "\n")
				b.WriteString("export function authenticate(req: Request, res: Response): boolean {\n")
				b.WriteString("  const hdr = req.headers['authorization']" + tc.semi + "\n")
				b.WriteString("  if (!hdr) {\n")
				b.WriteString("    res.status(401).end()" + tc.semi + "\n")
				b.WriteString("    return false" + tc.semi + "\n")
				b.WriteString("  }\n")
				b.WriteString("  // TODO: enforce JWT audience validation before production\n")
				b.WriteString("  const parts = hdr.split(' ')" + tc.semi + "\n")
				b.WriteString("  return parts.length === 2" + tc.semi + "\n")
				b.WriteString("}\n\n")
				b.WriteString("type RequestID = string" + tc.semi + "\n")
				b.WriteString("export class BigService {\n")
				for m := 0; m < 6; m++ {
					fmt.Fprintf(&b, "  async handleStep%d(id: RequestID): Promise<number> {\n", m)
					for k := 0; k < 7; k++ {
						fmt.Fprintf(&b, "    const v%d = id.length + %d%s\n", k, k, tc.semi)
					}
					b.WriteString("    return v0" + tc.semi + "\n  }\n")
				}
				b.WriteString("}\n\n")
				b.WriteString("namespace AuthHelpers {\n")
				for k := 0; k < 6; k++ {
					fmt.Fprintf(&b, "  const c%d = %d%s\n", k, k, tc.semi)
				}
				b.WriteString("  // TODO: add clock skew edge case\n")
				b.WriteString("  void c0" + tc.semi + "\n")
				b.WriteString("}\n")

				skel, ok := DistillCodeToSkeleton(b.String(), "src/server.ts")
				if !ok {
					t.Fatalf("expected TS skeletonization to succeed")
				}
				for _, want := range []string{
					"export function authenticate(req: Request, res: Response): boolean {",
					"TODO: enforce JWT audience validation before production",
					"type RequestID = string",
					"export class BigService {",
					"async handleStep0(id: RequestID): Promise<number> {",
					"async handleStep5(id: RequestID): Promise<number> {",
					"namespace AuthHelpers {",
					"TODO: add clock skew edge case",
				} {
					if !strings.Contains(skel, want) {
						t.Fatalf("TS skeleton (%s) missing %q:\n%s", tc.name, want, skel)
					}
				}
				if strings.Contains(skel, "app.use(helmet())") {
					t.Fatalf("TS skeleton (%s) should not emit swallowed app.use(helmet()) block:\n%s", tc.name, skel)
				}
			})
		}
	})

	t.Run("Rust_mod_preserves_diag_lines", func(t *testing.T) {
		rs := strings.TrimLeft(`
use std::collections::HashMap;
use std::sync::Arc;

pub fn keep_me(x: usize) -> usize {
    let a = x + 1;
    let b = a + 2;
    let c = b + 3;
    let d = c + 4;
    let e = d + 5;
    e
}

mod tests {
    use super::*;
    fn helper_a() { let x = 1; let _ = x; }
    fn helper_b() { let x = 2; let _ = x; }
    fn helper_c() { let x = 3; let _ = x; }
    // TODO: cover concurrent eviction in mod tests
    fn helper_d() {
        panic!("unexpected invariant failure");
    }
    fn helper_e() { let x = 5; let _ = x; }
}
`, "\n")
		skel, ok := DistillCodeToSkeleton(rs, "src/lib.rs")
		if !ok {
			t.Fatalf("expected Rust skeletonization to succeed")
		}
		for _, want := range []string{
			"mod tests {",
			"TODO: cover concurrent eviction in mod tests",
			`panic!("unexpected invariant failure")`,
		} {
			if !strings.Contains(skel, want) {
				t.Fatalf("Rust mod skeleton missing %q:\n%s", want, skel)
			}
		}
	})

	t.Run("UTF8_rune_safe_truncation_diags_and_python_docstrings", func(t *testing.T) {
		cjkLong := strings.Repeat("中文语义校验", 25) // 150 runes, 450 bytes
		if got := truncateUTF8Runes(cjkLong, 100); !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
			t.Fatalf("truncateUTF8Runes produced invalid UTF-8 or missing ellipsis: valid=%v got=%q", utf8.ValidString(got), got)
		}

		// Go diag line with >120 runes of CJK characters.
		goSrc := "package demo\n\n// TODO: " + cjkLong + "\nfunc Work(x int) int {\n" +
			"\t// FIXME: " + cjkLong + "\n" +
			"\ta := x + 1\n\tb := a + 2\n\tc := b + 3\n\td := c + 4\n\te := d + 5\n\treturn e\n}\n"
		goSkel, ok := DistillCodeToSkeleton(goSrc, "demo.go")
		if !ok {
			t.Fatalf("expected Go skeletonization to succeed")
		}
		if !utf8.ValidString(goSkel) {
			t.Fatalf("Go skeleton contains invalid UTF-8 bytes after diag truncation:\n%q", goSkel)
		}
		if !strings.Contains(goSkel, "FIXME:") || !strings.Contains(goSkel, "...") {
			t.Fatalf("expected truncated CJK FIXME diag in Go skeleton:\n%s", goSkel)
		}

		// Python single-line and multi-line docstrings with >100 runes of CJK characters.
		pySrc := "import os\nimport sys\n\n" +
			"def alpha(x: int) -> int:\n" +
			"    \"\"\"" + cjkLong + "\"\"\"\n" +
			"    a = x + 1\n    b = a + 2\n    c = b + 3\n    d = c + 4\n    e = d + 5\n    return e\n\n" +
			"def beta(x: int) -> int:\n" +
			"    \"\"\"\n    " + cjkLong + "\n    second line\n    \"\"\"\n" +
			"    a = x + 1\n    b = a + 2\n    c = b + 3\n    d = c + 4\n    e = d + 5\n    return e\n"
		pySkel, ok := DistillCodeToSkeleton(pySrc, "demo.py")
		if !ok {
			t.Fatalf("expected Python skeletonization to succeed")
		}
		if !utf8.ValidString(pySkel) {
			t.Fatalf("Python skeleton contains invalid UTF-8 bytes after docstring truncation:\n%q", pySkel)
		}
		if strings.Count(pySkel, "...") < 2 {
			t.Fatalf("expected both CJK docstrings truncated safely with ellipsis:\n%s", pySkel)
		}
	})
}
