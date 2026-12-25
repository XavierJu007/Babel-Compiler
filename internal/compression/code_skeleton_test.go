package compression

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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

func TestDistillCodeToSkeletonJava(t *testing.T) {
	javaSrc := strings.TrimLeft(`
// Copyright 2026 Acme Payments
// Billing service orchestrator
package com.acme.billing;

import java.time.Instant;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.Optional;
import org.springframework.stereotype.Service;

public interface PaymentGateway {
    boolean charge(String accountId, long cents);
}

public enum Currency {
    USD,
    EUR,
    JPY
}

public record InvoiceSummary(String id, long totalCents) {}

@Service
public class BillingService implements PaymentGateway {
    private final String region;
    private final int maxRetries;

    public BillingService(String region, int maxRetries) {
        this.region = region;
        this.maxRetries = maxRetries;
    }

    @Override
    public boolean charge(String accountId, long cents) {
        String tpl = """
                { "fake": "brace }" }
                """;
        if (accountId == null || accountId.isEmpty()) {
            return false;
        }
        // SECURITY: validate non-negative charge amount before dispatch
        long normalized = cents;
        List<String> steps = new ArrayList<>();
        steps.add(region);
        steps.add(accountId);
        steps.add(Long.toString(normalized));
        steps.add(tpl);
        for (int i = 0; i < maxRetries; i++) {
            steps.add("attempt-" + i);
            if (normalized > 0) {
                steps.add("ok-" + i);
            }
        }
        return !steps.isEmpty();
    }

    public List<InvoiceSummary> reconcileBatch(List<String> ids, Map<String, Long> totals) {
        List<InvoiceSummary> out = new ArrayList<>();
        // TODO: stream large ledgers in chunks
        for (String id : ids) {
            Long amt = totals.getOrDefault(id, 0L);
            if (amt <= 0) {
                continue;
            }
            String cleanId = id.trim().toUpperCase();
            if (cleanId.isEmpty()) {
                continue;
            }
            out.add(new InvoiceSummary(cleanId, amt));
        }
        return out;
    }
}
`, "\n")

	numbered := addLineGutter(javaSrc, 10, "arrow")
	skel, ok := DistillCodeToSkeleton(numbered, "src/main/java/com/acme/billing/BillingService.java")
	if !ok {
		t.Fatalf("expected Java skeletonization to succeed")
	}
	if len(skel)*100 > len(numbered)*75 {
		t.Fatalf("expected >=25%% net reduction for Java: %d -> %d", len(numbered), len(skel))
	}
	for _, want := range []string{
		"// Copyright 2026 Acme Payments",
		"package com.acme.billing;",
		"import ...; // 6 imports",
		"public interface PaymentGateway {",
		"public enum Currency {",
		"public record InvoiceSummary(String id, long totalCents) {}",
		"@Service",
		"public class BillingService implements PaymentGateway {",
		"private final String region;",
		"@Override",
		"public boolean charge(String accountId, long cents) {",
		"lines omitted] */",
		"SECURITY: validate non-negative charge amount before dispatch",
		"public List<InvoiceSummary> reconcileBatch(List<String> ids, Map<String, Long> totals) {",
		"TODO: stream large ledgers in chunks",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("Java skeleton missing %q:\n%s", want, skel)
		}
	}
	// Content-only auto-detection without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(javaSrc, ""); !ok2 || !strings.Contains(skelNoHint, "public class BillingService") {
		t.Fatalf("expected Java auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotency.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "BillingService.java"); ok3 {
		t.Fatalf("expected Java skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonCCPP(t *testing.T) {
	cppSrc := strings.TrimLeft(`
// High-throughput ring buffer
// Zero-allocation packet parser
#pragma once
#include <cstdint>
#include <cstring>
#include <string>
#include <vector>
#include <memory>
#include <atomic>
#include <mutex>
#include "metrics.hpp"

#define MAX_RING_CAPACITY 1048576

namespace net {

enum class PacketKind {
    Data,
    Ack,
    Control
};

struct PacketHeader {
    uint32_t magic;
    uint32_t length;
};

template <typename T>
class RingQueue {
public:
    explicit RingQueue(size_t cap);

    bool push(const T& item) {
        int limit = 1'000'000;
        const char* raw = R"({ "unmatched": "{" })";
        // SECURITY: guard against integer overflow on tail index
        size_t next = (tail_ + 1) % cap_;
        if (next == head_) {
            return false;
        }
        buf_[tail_] = item;
        tail_ = next;
        count_++;
        (void)limit;
        (void)raw;
        return true;
    }

    size_t size() const {
        return count_;
    }

private:
    std::vector<T> buf_;
    size_t cap_;
    size_t head_;
    size_t tail_;
    size_t count_;
};

int parsePacketStream(const uint8_t* data, size_t len, std::vector<PacketHeader>& out) {
    // FIXME: support fragmented jumbo frames
    size_t pos = 0;
    int parsed = 0;
    while (pos + sizeof(PacketHeader) <= len) {
        PacketHeader hdr{};
        std::memcpy(&hdr, data + pos, sizeof(PacketHeader));
        if (hdr.magic != 0xCAFEBABE) {
            return -1;
        }
        pos += sizeof(PacketHeader);
        if (pos + hdr.length > len) {
            return -2;
        }
        pos += hdr.length;
        out.push_back(hdr);
        parsed++;
    }
    return parsed;
}

} // namespace net
`, "\n")

	numbered := addLineGutter(cppSrc, 1, "colon")
	skel, ok := DistillCodeToSkeleton(numbered, "include/ring_queue.hpp")
	if !ok {
		t.Fatalf("expected C/C++ skeletonization to succeed")
	}
	if len(skel)*100 > len(numbered)*75 {
		t.Fatalf("expected >=25%% net reduction for C/C++: %d -> %d", len(numbered), len(skel))
	}
	for _, want := range []string{
		"// High-throughput ring buffer",
		"#pragma once",
		"#include <cstdint>",
		"#define MAX_RING_CAPACITY 1048576",
		"namespace net {",
		"enum class PacketKind {",
		"struct PacketHeader {",
		"template <typename T>",
		"class RingQueue {",
		"bool push(const T& item) {",
		"SECURITY: guard against integer overflow on tail index",
		"int parsePacketStream(const uint8_t* data, size_t len, std::vector<PacketHeader>& out) {",
		"FIXME: support fragmented jumbo frames",
		"lines omitted] */",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("C/C++ skeleton missing %q:\n%s", want, skel)
		}
	}
	// Auto-detect without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(cppSrc, ""); !ok2 || !strings.Contains(skelNoHint, "class RingQueue") {
		t.Fatalf("expected C/C++ auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotency.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "ring_queue.hpp"); ok3 {
		t.Fatalf("expected C/C++ skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonCSharp(t *testing.T) {
	csSrc := strings.TrimLeft(`
// Acme Inventory API Controller
// Handles stock reservation workflow
using System;
using System.Collections.Generic;
using System.Linq;
using System.Threading;
using System.Threading.Tasks;
using Microsoft.AspNetCore.Mvc;

namespace Acme.Inventory.Controllers;

public enum StockState
{
    Available,
    Reserved,
    Depleted
}

public record ReserveRequest(string Sku, int Quantity);

public interface IInventoryStore
{
    Task<int> GetStockAsync(string sku, CancellationToken ct);
}

[ApiController]
[Route("api/v1/inventory")]
public sealed class InventoryController : ControllerBase
{
    private readonly IInventoryStore _store;

    public string Region { get; init; } = "us-east";

    public InventoryController(IInventoryStore store)
    {
        _store = store;
    }

    [HttpPost("reserve")]
    public async Task<IActionResult> ReserveAsync([FromBody] ReserveRequest req, CancellationToken ct)
    {
        var rawTemplate = @"
{ ""unclosed"": ""{"" }
";
        if (string.IsNullOrWhiteSpace(req.Sku) || req.Quantity <= 0)
        {
            return BadRequest("invalid request");
        }
        // SECURITY: verify tenant quota before decrementing inventory
        var available = await _store.GetStockAsync(req.Sku, ct);
        if (available < req.Quantity)
        {
            return Conflict(new { req.Sku, available });
        }
        var remaining = available - req.Quantity;
        var summary = $"{Region}:{req.Sku}:{remaining}:{rawTemplate.Length}";
        return Ok(new { status = "reserved", summary, remaining });
    }

    [HttpGet("audit")]
    public List<string> BuildAuditReport(IEnumerable<string> skus)
    {
        // TODO: paginate results above 1000 SKUs
        var report = new List<string>();
        foreach (var sku in skus)
        {
            var trimmed = sku?.Trim();
            if (string.IsNullOrEmpty(trimmed))
            {
                continue;
            }
            report.Add($"{Region}:{trimmed.ToUpperInvariant()}");
            if (report.Count >= 500)
            {
                break;
            }
        }
        return report;
    }
}
`, "\n")

	numbered := addLineGutter(csSrc, 1, "arrow")
	skel, ok := DistillCodeToSkeleton(numbered, "Controllers/InventoryController.cs")
	if !ok {
		t.Fatalf("expected C# skeletonization to succeed")
	}
	if len(skel)*100 > len(numbered)*75 {
		t.Fatalf("expected >=25%% net reduction for C#: %d -> %d", len(numbered), len(skel))
	}
	for _, want := range []string{
		"// Acme Inventory API Controller",
		"using ...; // 6 usings",
		"namespace Acme.Inventory.Controllers;",
		"public enum StockState",
		"public record ReserveRequest(string Sku, int Quantity);",
		"public interface IInventoryStore",
		"[ApiController]",
		"[Route(\"api/v1/inventory\")]",
		"public sealed class InventoryController : ControllerBase",
		"public string Region { get; init; } = \"us-east\";",
		"[HttpPost(\"reserve\")]",
		"public async Task<IActionResult> ReserveAsync(",
		"SECURITY: verify tenant quota before decrementing inventory",
		"TODO: paginate results above 1000 SKUs",
		"lines omitted] */",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("C# skeleton missing %q:\n%s", want, skel)
		}
	}
	// Auto-detect without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(csSrc, ""); !ok2 || !strings.Contains(skelNoHint, "InventoryController") {
		t.Fatalf("expected C# auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotency.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "InventoryController.cs"); ok3 {
		t.Fatalf("expected C# skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonSQL(t *testing.T) {
	var b strings.Builder
	b.WriteString("-- Schema migration 0042: ledger tables and seed rows\n")
	b.WriteString("-- Owner: platform-db\n")
	b.WriteString("CREATE TABLE ledger_entries (\n")
	b.WriteString("    id BIGSERIAL PRIMARY KEY,\n")
	b.WriteString("    tenant_id VARCHAR(64) NOT NULL,\n")
	b.WriteString("    amount_cents BIGINT NOT NULL,\n")
	b.WriteString("    created_at TIMESTAMP NOT NULL DEFAULT NOW()\n")
	b.WriteString(");\n\n")
	b.WriteString("CREATE UNIQUE INDEX idx_ledger_tenant_created ON ledger_entries (tenant_id, created_at);\n\n")
	b.WriteString("CREATE OR REPLACE FUNCTION audit_ledger_write() RETURNS TRIGGER AS $$\n")
	b.WriteString("DECLARE\n")
	b.WriteString("    v_total BIGINT := 0;\n")
	b.WriteString("BEGIN\n")
	b.WriteString("    -- SECURITY: prevent negative ledger balance corruption\n")
	b.WriteString("    SELECT COALESCE(SUM(amount_cents), 0) INTO v_total FROM ledger_entries WHERE tenant_id = NEW.tenant_id;\n")
	b.WriteString("    IF v_total + NEW.amount_cents < 0 THEN\n")
	b.WriteString("        RAISE EXCEPTION 'insufficient balance';\n")
	b.WriteString("    END IF;\n")
	b.WriteString("    INSERT INTO audit_log(tenant_id, delta) VALUES (NEW.tenant_id, NEW.amount_cents);\n")
	b.WriteString("    RETURN NEW;\n")
	b.WriteString("END;\n")
	b.WriteString("$$ LANGUAGE plpgsql;\n\n")
	b.WriteString("INSERT INTO ledger_entries (id, tenant_id, amount_cents) VALUES\n")
	for i := 1; i <= 25; i++ {
		sep := ","
		if i == 25 {
			sep = ";"
		}
		fmt.Fprintf(&b, "  (%d, 'tenant_%03d', %d)%s\n", i, i, i*100, sep)
	}
	sqlSrc := b.String()

	skel, ok := DistillCodeToSkeleton(sqlSrc, "migrations/0042_ledger.sql")
	if !ok {
		t.Fatalf("expected SQL skeletonization to succeed")
	}
	if len(skel)*100 > len(sqlSrc)*75 {
		t.Fatalf("expected >=25%% net reduction for SQL: %d -> %d", len(sqlSrc), len(skel))
	}
	for _, want := range []string{
		"-- Schema migration 0042: ledger tables and seed rows",
		"CREATE TABLE ledger_entries (",
		"tenant_id VARCHAR(64) NOT NULL,",
		"CREATE UNIQUE INDEX idx_ledger_tenant_created",
		"CREATE OR REPLACE FUNCTION audit_ledger_write() RETURNS TRIGGER AS $$",
		"SECURITY: prevent negative ledger balance corruption",
		"INSERT INTO ledger_entries (id, tenant_id, amount_cents) VALUES",
		"(1, 'tenant_001', 100),",
		"(2, 'tenant_002', 200),",
		"[... 22 rows folded ...]",
		"(25, 'tenant_025', 2500);",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("SQL skeleton missing %q:\n%s", want, skel)
		}
	}
	if strings.Contains(skel, "tenant_012") {
		t.Fatalf("expected middle bulk INSERT rows folded:\n%s", skel)
	}
	// Auto-detect without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(sqlSrc, ""); !ok2 || !strings.Contains(skelNoHint, "[... 22 rows folded ...]") {
		t.Fatalf("expected SQL auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotency.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "0042_ledger.sql"); ok3 {
		t.Fatalf("expected SQL skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonYAML(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Production deployment manifest\n")
	b.WriteString("# Region: us-west-2\n")
	b.WriteString("version: \"3.9\"\n")
	b.WriteString("x-common: &default_env\n")
	b.WriteString("  env: production\n")
	b.WriteString("services:\n")
	b.WriteString("  api:\n")
	b.WriteString("    <<: *default_env\n")
	b.WriteString("    name: billing-api\n")
	b.WriteString("    image: ghcr.io/acme/billing-api:v4.1.0\n")
	b.WriteString("    url: https://api.acme.internal\n")
	b.WriteString("    host: 0.0.0.0\n")
	b.WriteString("    ports:\n")
	b.WriteString("      - \"8080:8080\"\n")
	b.WriteString("    # SECURITY: enforce read-only root filesystem\n")
	b.WriteString("    labels:\n")
	for i := 1; i <= 18; i++ {
		fmt.Fprintf(&b, "      custom.label.key_%02d: \"verbose-metadata-annotation-value-%02d\"\n", i, i)
	}
	b.WriteString("    routes:\n")
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&b, "      - path_rule_%02d: \"/v1/internal/endpoint_%02d\"\n", i, i)
		fmt.Fprintf(&b, "        weight: %d\n", i*5)
	}
	yamlSrc := b.String()

	skel, ok := DistillCodeToSkeleton(yamlSrc, "deploy/docker-compose.yaml")
	if !ok {
		t.Fatalf("expected YAML skeletonization to succeed")
	}
	if len(skel)*100 > len(yamlSrc)*75 {
		t.Fatalf("expected >=25%% net reduction for YAML: %d -> %d", len(yamlSrc), len(skel))
	}
	for _, want := range []string{
		"# Production deployment manifest",
		`version: "3.9"`,
		"x-common: &default_env",
		"services:",
		"api:",
		"<<: *default_env",
		"name: billing-api",
		"image: ghcr.io/acme/billing-api:v4.1.0",
		"url: https://api.acme.internal",
		"host: 0.0.0.0",
		"ports:",
		"SECURITY: enforce read-only root filesystem",
		"items folded (20 total)",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("YAML skeleton missing %q:\n%s", want, skel)
		}
	}
	// Auto-detect without hintPath.
	if skelNoHint, ok2 := DistillCodeToSkeleton(yamlSrc, ""); !ok2 || !strings.Contains(skelNoHint, "items folded (20 total)") {
		t.Fatalf("expected YAML auto-detection without hintPath, ok=%v\n%s", ok2, skelNoHint)
	}
	// Idempotency.
	if skelAgain, ok3 := DistillCodeToSkeleton(skel, "docker-compose.yaml"); ok3 {
		t.Fatalf("expected YAML skeleton idempotent, got:\n%s", skelAgain)
	}
}

func TestDistillCodeToSkeletonJSONSchemaAndOpenAPI(t *testing.T) {
	cjkProse := "用于校验用户支付订单请求的完整语义结构。" + strings.Repeat("这是一段非常冗长的多句中文接口文档说明内容用于验证安全截断逻辑。", 6) + " SECURITY: 禁止透传明文银行卡号。"
	openAPIDoc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Acme Payments API",
			"version":     "4.1.0",
			"description": "This API manages payments across regions. It includes verbose onboarding tutorials, billing workflows, migration guides, and lengthy operational background prose that repeats across every endpoint.",
		},
		"paths": map[string]any{
			"/v1/orders": map[string]any{
				"post": map[string]any{
					"operationId": "createOrder",
					"summary":     "Create a payment order with full validation and extensive retry semantics across multiple regional clusters and fallback gateways.",
					"description": "Creates a new payment order for the authenticated customer. Be sure to pass idempotency keys on every retry. SECURITY: Never log raw card tokens. Additional marketing prose explaining legacy v1 behavior in excessive detail.",
					"requestBody": map[string]any{
						"required": true,
						"content": map[string]any{
							"application/json": map[string]any{
								"schema": map[string]any{"$ref": "#/components/schemas/OrderRequest"},
								"examples": map[string]any{
									"full": map[string]any{
										"summary": "Large example",
										"value":   map[string]any{"order_id": "ord_12345", "amount": 9900, "currency": "USD", "notes": strings.Repeat("verbose example payload ", 15)},
									},
								},
							},
						},
					},
				},
			},
		},
		"components": map[string]any{
			"schemas": map[string]any{
				"OrderRequest": map[string]any{
					"type":     "object",
					"required": []any{"order_id", "currency", "items"},
					"properties": map[string]any{
						"order_id": map[string]any{
							"title":       "Order Id",
							"type":        "string",
							"format":      "uuid",
							"description": "Unique UUID identifying the order. This field is generated by the client before submission and stored verbatim in the primary ledger and audit warehouse tables.",
							"examples":    []any{"550e8400-e29b-41d4-a716-446655440000", "6ba7b810-9dad-11d1-80b4-00c04fd430c8"},
						},
						"currency": map[string]any{
							"title":       "Currency",
							"type":        "string",
							"enum":        []any{"USD", "EUR", "JPY"},
							"description": cjkProse,
						},
						"items": map[string]any{
							"title": "Items",
							"type":  "array",
							"items": map[string]any{"type": "string", "const": "sku"},
						},
					},
				},
			},
		},
	}

	prettyBytes, err := json.MarshalIndent(openAPIDoc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw := string(prettyBytes)

	skel, ok := DistillCodeToSkeleton(raw, "spec/openapi.json")
	if !ok {
		t.Fatalf("expected OpenAPI JSON skeletonization to succeed")
	}
	if !json.Valid([]byte(skel)) {
		t.Fatalf("OpenAPI skeleton is not valid JSON:\n%s", skel)
	}
	if !utf8.ValidString(skel) {
		t.Fatalf("OpenAPI skeleton contains invalid UTF-8")
	}
	if len(skel)*100 > len(raw)*75 {
		t.Fatalf("expected >=25%% net reduction for OpenAPI JSON: %d -> %d", len(raw), len(skel))
	}
	for _, want := range []string{
		`"openapi":"3.1.0"`,
		`"/v1/orders"`,
		`"post"`,
		`"$ref":"#/components/schemas/OrderRequest"`,
		`"required":["order_id","currency","items"]`,
		`"format":"uuid"`,
		`"enum":["USD","EUR","JPY"]`,
		`"const":"sku"`,
		"SECURITY:",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("OpenAPI skeleton missing structural key %q:\n%s", want, skel)
		}
	}
	if strings.Contains(skel, `"Order Id"`) || strings.Contains(skel, `"examples"`) {
		t.Fatalf("expected redundant title and verbose examples removed:\n%s", skel)
	}
	// Content-only auto-detection (including minified single-line JSON Schema!).
	minBytes, _ := json.Marshal(openAPIDoc)
	if minSkel, okMin := DistillCodeToSkeleton(string(minBytes), ""); !okMin || !json.Valid([]byte(minSkel)) {
		t.Fatalf("expected minified OpenAPI auto-detection to succeed, ok=%v", okMin)
	}
	// Idempotency.
	if skelAgain, ok2 := DistillCodeToSkeleton(skel, "openapi.json"); ok2 {
		t.Fatalf("expected OpenAPI skeleton idempotent, got:\n%s", skelAgain)
	}
	// Ordinary non-schema JSON data MUST return ok=false even with .json hint!
	plainData := `{"users": [{"id": 1, "name": "alice"}, {"id": 2, "name": "bob"}], "status": "ok"}` + "\n"
	if _, okPlain := DistillCodeToSkeleton(plainData, "users.json"); okPlain {
		t.Fatalf("expected ordinary non-schema JSON to return ok=false")
	}
}

func TestDistillCodeToSkeletonExtended25PctReductionGuard(t *testing.T) {
	// Tiny Java file where folding saves < 25% MUST NOT be adopted.
	tinyJava := strings.TrimLeft(`
package com.tiny;

public class Tiny {
    public int a(int x) {
        return x + 1;
    }
    public int b(int x) {
        int y = x + 1;
        int z = y + 2;
        int w = z + 3;
        return w;
    }
}
`, "\n")
	if skel, ok := DistillCodeToSkeleton(tinyJava, "Tiny.java"); ok && len(skel)*100 > len(tinyJava)*75 {
		t.Fatalf("expected >=25%% guardrail enforced, got %d -> %d:\n%s", len(tinyJava), len(skel), skel)
	}
}

func TestSplitSkeletonHeaderAndTrailerLinearAdversarial(t *testing.T) {
	// P0-3 adversarial 20k-line <system-reminder> + trailing non-XML line MUST execute in <5ms!
	adv := strings.Repeat("<system-reminder>\n", 20000) + "trailing non-xml line\n"
	rawLines := splitSkeletonLines(adv)
	start := time.Now()
	_, bodyLines, xmlTrailer, _ := splitSkeletonHeaderAndTrailer(rawLines, adv)
	elapsed := time.Since(start)
	if xmlTrailer != "" || len(bodyLines) != len(rawLines) {
		t.Fatalf("expected no XML trailer stripped on non-XML tail, got trailer=%q", xmlTrailer)
	}
	if elapsed > 5*time.Millisecond {
		t.Fatalf("P0-3 REGRESSION: splitSkeletonHeaderAndTrailer took %v on 20k lines (want <5ms)", elapsed)
	}
}

func TestDistillCodeToSkeletonSQLRedTeamOnConflictLexerAndDefaultDiag(t *testing.T) {
	// 1) Bulk INSERT with ON CONFLICT (...) DO UPDATE ... RETURNING ...; + VALUES in column/comments + MySQL \' + $$...$$ + block comment!
	var b strings.Builder
	b.WriteString("-- Migration with upsert and ALTER TABLE diagnostics\n")
	b.WriteString("CREATE TABLE \"kv;store\" (\n    id BIGINT PRIMARY KEY,\n    \"values\" TEXT NOT NULL\n);\n\n")
	b.WriteString("ALTER TABLE \"kv;store\"\n")
	b.WriteString("    ADD COLUMN c1 TEXT,\n")
	b.WriteString("    ADD COLUMN c2 TEXT,\n")
	b.WriteString("    -- SECURITY: enforce tenant_id isolation check\n")
	b.WriteString("    ADD COLUMN c3 TEXT,\n")
	b.WriteString("    ADD COLUMN c4 TEXT,\n")
	b.WriteString("    ADD COLUMN c5 TEXT,\n")
	b.WriteString("    ADD COLUMN c6 TEXT,\n")
	b.WriteString("    -- TODO: backfill historical rows before NOT NULL\n")
	b.WriteString("    ADD COLUMN c7 TEXT;\n\n")
	b.WriteString("INSERT INTO \"kv;store\" (id, values) -- VALUES in comment\n")
	b.WriteString("/* VALUES in block comment */\n")
	b.WriteString("VALUES\n")
	b.WriteString("  (1, 'it\\'s row 1'),\n")
	b.WriteString("  (2, $$row 2), (not a tuple$$),\n")
	for i := 3; i <= 24; i++ {
		fmt.Fprintf(&b, "  (%d, 'bulk_payload_value_%03d_padding'),\n", i, i)
	}
	b.WriteString("  /* (999, 'commented fake tuple') */\n")
	b.WriteString("  (25, 'final_real_row_25')\n")
	b.WriteString("ON CONFLICT (id) DO UPDATE SET \"values\" = EXCLUDED.\"values\"\n")
	b.WriteString("RETURNING id;\n")

	skel, ok := DistillCodeToSkeleton(b.String(), "migrations/upsert.sql")
	if !ok {
		t.Fatalf("expected SQL upsert skeletonization to succeed")
	}
	for _, want := range []string{
		`CREATE TABLE "kv;store"`,
		"SECURITY: enforce tenant_id isolation check",
		"TODO: backfill historical rows before NOT NULL",
		`(1, 'it\'s row 1'),`,
		`(2, $$row 2), (not a tuple$$),`,
		"[... 22 rows folded ...]",
		`(25, 'final_real_row_25')`,
		`ON CONFLICT (id) DO UPDATE SET "values" = EXCLUDED."values"`,
		"RETURNING id;",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("SQL skeleton missing %q:\n%s", want, skel)
		}
	}
	if strings.Contains(skel, "999, 'commented fake tuple'") {
		t.Fatalf("commented fake tuple should not be emitted as a real row:\n%s", skel)
	}

	// 2) Fail closed on unclosed SQL quotes, comments, or dollar-quotes!
	unclosedCases := []string{
		"CREATE TABLE t (id INT);\nINSERT INTO t VALUES (1, 'unclosed\n" + strings.Repeat("  (2, 'x'),\n", 15),
		"CREATE TABLE t (id INT);\n/* unclosed block comment\n" + strings.Repeat("INSERT INTO t VALUES (1);\n", 15),
		"CREATE FUNCTION f() RETURNS void AS $$\nBEGIN\n" + strings.Repeat("  PERFORM 1;\n", 15),
		"CREATE TABLE \"unclosed_ident (id INT);\n" + strings.Repeat("INSERT INTO t VALUES (1);\n", 15),
		"CREATE TABLE `unclosed_bt (id INT);\n" + strings.Repeat("INSERT INTO t VALUES (1);\n", 15),
	}
	for idx, badSQL := range unclosedCases {
		if sk, okBad := DistillCodeToSkeleton(badSQL, "bad.sql"); okBad {
			t.Errorf("case %d: expected unclosed SQL to fail closed, got:\n%s", idx, sk)
		}
	}
}

func TestDistillCodeToSkeletonJSONSchemaRedTeamBusinessAndDefsAndMarkers(t *testing.T) {
	// 1) Notion-like business JSON payload MUST NEVER be misclassified or modified!
	notionPage := map[string]any{
		"object": "page",
		"id":     "page-123",
		"properties": map[string]any{
			"Name":        map[string]any{"id": "title", "type": "title", "title": []any{map[string]any{"plain_text": "Roadmap"}}},
			"Status":      map[string]any{"id": "st", "type": "select", "select": map[string]any{"name": "In Progress"}},
			"Notes":       map[string]any{"id": "nt", "type": "rich_text", "description": strings.Repeat("Important business note content preserved verbatim. ", 6)},
			"example":     map[string]any{"id": "ex", "type": "rich_text", "payload": strings.Repeat("keep me ", 20)},
			"x-vendor":    map[string]any{"data": strings.Repeat("custom vendor payload ", 15)},
		},
		"example":  map[string]any{"keep": strings.Repeat("verbatim business example ", 10)},
		"x-custom": map[string]any{"blob": strings.Repeat("verbatim business extension ", 10)},
	}
	notionRaw, _ := json.MarshalIndent(notionPage, "", "  ")
	if sk, ok := DistillCodeToSkeleton(string(notionRaw), "notion_page.json"); ok {
		t.Fatalf("P1-4 REGRESSION: Notion business payload was mutated:\n%s", sk)
	}
	if _, _, ok := distillJSONSchemaOrOpenAPIDoc(notionPage, len(notionRaw)); ok {
		t.Fatalf("P1-4 REGRESSION: distillJSONSchemaOrOpenAPIDoc matched Notion business payload")
	}

	// 2) Business payload with `properties.field.type = "string"` but NO root schema hint MUST NOT match!
	noHintBiz := map[string]any{
		"record_id": "rec_99",
		"properties": map[string]any{
			"kind": map[string]any{"type": "string", "description": strings.Repeat("business prose ", 15)},
		},
		"example": map[string]any{"payload": strings.Repeat("keep me ", 20)},
	}
	noHintRaw, _ := json.MarshalIndent(noHintBiz, "", "  ")
	if _, ok := DistillCodeToSkeleton(string(noHintRaw), "record.json"); ok {
		t.Fatalf("P1-4 REGRESSION: rootless business payload with properties.type='string' should NOT match")
	}

	// 3) OpenAPI spec with schema named "example", header named "x-*", and single-sentence markers past rune 100!
	longSingleSentence := "This endpoint processes multi-region payment settlements across all tenant clusters and regional failover nodes without any period before the critical guardrail, SECURITY: MUST NOT log raw PAN tokens and WARNING: verify HMAC signature."
	openAPI := map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": "Payments", "version": "1.0.0"},
		"paths": map[string]any{
			"/v1/pay": map[string]any{
				"post": map[string]any{
					"description": longSingleSentence,
					"x-codeSamples": map[string]any{
						"curl": strings.Repeat("curl -X POST https://api.example.com/v1/pay ", 8),
					},
					"responses": map[string]any{
						"200": map[string]any{
							"description": "OK",
							"headers": map[string]any{
								"x-rate-limit-remaining": map[string]any{
									"description": "Remaining quota in current window for tenant client",
									"schema":      map[string]any{"type": "integer", "minimum": 0, "maximum": 100000, "format": "int64"},
								},
							},
						},
					},
				},
			},
		},
		"components": map[string]any{
			"schemas": map[string]any{
				"example": map[string]any{
					"type":       "object",
					"properties": map[string]any{"id": map[string]any{"type": "string", "description": strings.Repeat("Verbose field documentation sentence. ", 6)}},
				},
			},
			"headers": map[string]any{
				"x-trace-id": map[string]any{
					"description": "Distributed trace identifier header propagated across all internal microservices and gateway proxies.",
					"schema":      map[string]any{"type": "string", "format": "uuid", "pattern": "^[0-9a-f-]{36}$"},
				},
			},
			"parameters": map[string]any{
				"x-tenant-id": map[string]any{
					"name":        "x-tenant-id",
					"in":          "header",
					"description": "Tenant isolation header required for multi-tenant request routing and audit logging.",
					"schema":      map[string]any{"type": "string", "minLength": 4, "maxLength": 64},
				},
			},
		},
	}
	oaRaw, _ := json.MarshalIndent(openAPI, "", "  ")
	oaSkel, ok := DistillCodeToSkeleton(string(oaRaw), "openapi.json")
	if !ok {
		t.Fatalf("expected OpenAPI skeletonization to succeed")
	}
	for _, want := range []string{
		`"schemas":{"example":`,
		`"headers":{"x-trace-id":`,
		`"parameters":{"x-tenant-id":`,
		`"x-rate-limit-remaining":`,
		"SECURITY: MUST NOT log raw PAN tokens",
	} {
		if !strings.Contains(oaSkel, want) {
			t.Fatalf("P1-4 REGRESSION: OpenAPI skeleton dropped %q:\n%s", want, oaSkel)
		}
	}
	if strings.Contains(oaSkel, `"x-codeSamples"`) {
		t.Fatalf("expected large operation-level x-codeSamples still removed:\n%s", oaSkel)
	}
}

func TestDistillCodeToSkeletonCSharpAndCPPRedTeamStringLiterals(t *testing.T) {
	// C#: @$"..." verbatim interpolated string AND 4-quote """" ... """" raw string containing """ and unmatched '{'.
	csSrc := strings.TrimLeft(`
using System;
using System.Collections.Generic;
using System.Threading.Tasks;

namespace Acme.Strings;

public sealed class TemplateEngine
{
    public string RenderVerbatim(string tenant)
    {
        var tmpl = @$"
{ ""unclosed"": ""{"", ""tenant"": ""{tenant}"" }
";
        var a = tmpl.Length + 1;
        var b = a * 2;
        var c = b + 3;
        var d = c + 4;
        var e = d + 5;
        return $"{tmpl}:{e}";
    }

    public string RenderRawFourQuotes()
    {
        var raw = """"
        embedded """ triple quotes with { unmatched brace
        still inside four-quote raw literal { { {
        """";
        var x = raw.Length + 1;
        var y = x * 2;
        var z = y + 3;
        var w = z + 4;
        return $"{raw}:{w}";
    }
}
`, "\n")
	csSkel, okCS := DistillCodeToSkeleton(csSrc, "TemplateEngine.cs")
	if !okCS {
		t.Fatalf("P1-5 REGRESSION: C# @$\"...\" and 4-quote raw string failed to skeletonize")
	}
	for _, want := range []string{"RenderVerbatim(string tenant)", "RenderRawFourQuotes()"} {
		if !strings.Contains(csSkel, want) {
			t.Fatalf("C# skeleton missing %q:\n%s", want, csSkel)
		}
	}

	// C++: u8R"...", LR"...", uR"...", UR"..." raw strings containing unmatched '{' and '}'.
	cppSrc := strings.TrimLeft(`
#pragma once
#include <string>
#include <string_view>

namespace codec {

std::string buildPayloads() {
    const char* s1 = u8R"tok({ "unmatched": "{" )tok";
    const wchar_t* s2 = LR"({ "unmatched_wide": "{{{" )";
    const char16_t* s3 = uR"({ "unmatched_u16": "}" )";
    const char32_t* s4 = UR"delim({ "unmatched_u32": "{{" )delim";
    // SECURITY: validate raw literal encoding before transmission
    std::string out;
    out += s1;
    (void)s2;
    (void)s3;
    (void)s4;
    return out;
}

int helperCount(int n) {
    int sum = 0;
    for (int i = 0; i < n; ++i) {
        sum += i * 3;
        sum ^= (i << 1);
    }
    return sum;
}

} // namespace codec
`, "\n")
	cppSkel, okCPP := DistillCodeToSkeleton(cppSrc, "codec.cpp")
	if !okCPP {
		t.Fatalf("P1-5 REGRESSION: C++ u8R/LR/uR/UR raw strings failed to skeletonize")
	}
	for _, want := range []string{"std::string buildPayloads()", "SECURITY: validate raw literal encoding", "int helperCount(int n)"} {
		if !strings.Contains(cppSkel, want) {
			t.Fatalf("C++ skeleton missing %q:\n%s", want, cppSkel)
		}
	}
}

func TestDistillCodeToSkeletonYAMLRedTeamIndicesFailureItemsAndDeepBlockScalar(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Red-team YAML fixture\n")
	b.WriteString("version: \"1.0\"\n")
	b.WriteString("script: |\n")
	b.WriteString("\n")
	b.WriteString("  # SECURITY: verify signature before deploy\n")
	b.WriteString("  echo starting deploy\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "  echo step_%02d running verbose command output\n", i)
	}
	b.WriteString("  # TODO: add rollback hook\n")
	b.WriteString("services:\n")
	b.WriteString("  worker:\n")
	b.WriteString("    image: acme/worker:v4.1\n")
	b.WriteString("    extra:\n")
	b.WriteString("      alpha: one\n")
	b.WriteString("      notes: |\n")
	b.WriteString("        - bullet inside deep block scalar 1\n")
	b.WriteString("        - bullet inside deep block scalar 2\n")
	b.WriteString("        - bullet inside deep block scalar 3\n")
	b.WriteString("      beta: two\n")
	b.WriteString("      gamma: three\n")
	b.WriteString("    checks:\n")
	// Item 0: huge single item with internal blank lines between skipped non-important lines (tests emitYAMLItemCompact index fix!).
	b.WriteString("      - name: check_00\n")
	b.WriteString("        detail:\n")
	b.WriteString("          skip_a: value_a\n")
	b.WriteString("\n")
	b.WriteString("          skip_b: value_b\n")
	b.WriteString("        port: 8080\n")
	b.WriteString("        extra_tail:\n")
	b.WriteString("          tail_a: value_tail_a\n")
	b.WriteString("\n")
	b.WriteString("          tail_b: value_tail_b\n")
	for i := 1; i <= 14; i++ {
		switch i {
		case 5:
			b.WriteString("      - target: shard_05\n        status: failed\n")
		case 7:
			b.WriteString("      - target: shard_07\n        severity: critical\n")
		case 9:
			b.WriteString("      - target: shard_09\n        level: fatal\n")
		case 11:
			b.WriteString("      - target: shard_11\n        reason: panic during boot\n")
		default:
			fmt.Fprintf(&b, "      - target: shard_%02d\n        weight: %d\n", i, i*10)
		}
	}

	skel, ok := DistillCodeToSkeleton(b.String(), "deploy.yaml")
	if !ok {
		t.Fatalf("expected YAML red-team fixture skeletonization to succeed")
	}
	// Block scalar leading blank must NOT duplicate the SECURITY line that was already emitted as head line 1!
	if c := strings.Count(skel, "SECURITY: verify signature before deploy"); c != 1 {
		t.Fatalf("expected block scalar SECURITY head emitted exactly once, got count=%d:\n%s", c, skel)
	}
	for _, want := range []string{
		"TODO: add rollback hook",
		"skip_a: value_a",
		"skip_b: value_b",
		"tail_a: value_tail_a",
		"tail_b: value_tail_b",
		"status: failed",
		"severity: critical",
		"level: fatal",
		"reason: panic during boot",
	} {
		if !strings.Contains(skel, want) {
			t.Fatalf("P1-6 REGRESSION: YAML skeleton missing %q:\n%s", want, skel)
		}
	}
	// Deep block scalar `- bullet` lines must NOT be broken out as top/nested YAML list items!
	if strings.Contains(skel, "- bullet inside deep block scalar") {
		t.Fatalf("P1-6 REGRESSION: deep block scalar leaked '- bullet' lines:\n%s", skel)
	}
}

func TestDistillCodeToSkeletonMemberCapOmissionMarkerAndDiags(t *testing.T) {
	// Java: >24 fields -> emits `// ... N more members omitted` + preserves diag line + idempotent!
	var jb strings.Builder
	jb.WriteString("package com.acme;\n\npublic class BigConfig {\n")
	for i := 1; i <= 40; i++ {
		if i == 35 {
			jb.WriteString("    private final String secretKey = \"x\"; // SECURITY: rotate quarterly\n")
		} else {
			fmt.Fprintf(&jb, "    private final String field_%02d = \"verbose_default_value_%02d\";\n", i, i)
		}
	}
	jb.WriteString("}\n")
	jSkel, okJ := DistillCodeToSkeleton(jb.String(), "BigConfig.java")
	if !okJ || !strings.Contains(jSkel, "// ... 16 more members omitted") || !strings.Contains(jSkel, "SECURITY: rotate quarterly") {
		t.Fatalf("Java member cap omission/diag failed: ok=%v\n%s", okJ, jSkel)
	}
	if _, okAgain := DistillCodeToSkeleton(jSkel, "BigConfig.java"); okAgain {
		t.Fatalf("Java member cap skeleton should be idempotent")
	}

	// C++: >28 members -> emits `// ... N more members omitted` + preserves diag line + idempotent!
	var cb strings.Builder
	cb.WriteString("#pragma once\n#include <cstdint>\n\nstruct BigState {\n")
	for i := 1; i <= 48; i++ {
		if i == 40 {
			cb.WriteString("    uint64_t guard_epoch; // SECURITY: monotonic fence\n")
		} else {
			fmt.Fprintf(&cb, "    uint64_t metric_counter_bucket_%02d;\n", i)
		}
	}
	cb.WriteString("};\n")
	cSkel, okC := DistillCodeToSkeleton(cb.String(), "big_state.hpp")
	if !okC || !strings.Contains(cSkel, "// ... 20 more members omitted") || !strings.Contains(cSkel, "SECURITY: monotonic fence") {
		t.Fatalf("C++ member cap omission/diag failed: ok=%v\n%s", okC, cSkel)
	}
	if _, okAgain := DistillCodeToSkeleton(cSkel, "big_state.hpp"); okAgain {
		t.Fatalf("C++ member cap skeleton should be idempotent")
	}

	// C#: >24 properties -> emits `// ... N more members omitted` + preserves diag line + idempotent!
	var csb strings.Builder
	csb.WriteString("using System;\nnamespace Acme;\n\npublic sealed class BigSettings\n{\n")
	for i := 1; i <= 40; i++ {
		if i == 35 {
			csb.WriteString("    public string Token { get; init; } = \"\"; // TODO: load from KeyVault\n")
		} else {
			fmt.Fprintf(&csb, "    public string SettingField%02d { get; init; } = \"default_value_%02d\";\n", i, i)
		}
	}
	csb.WriteString("}\n")
	csSkel, okCS := DistillCodeToSkeleton(csb.String(), "BigSettings.cs")
	if !okCS || !strings.Contains(csSkel, "// ... 16 more members omitted") || !strings.Contains(csSkel, "TODO: load from KeyVault") {
		t.Fatalf("C# member cap omission/diag failed: ok=%v\n%s", okCS, csSkel)
	}
	if _, okAgain := DistillCodeToSkeleton(csSkel, "BigSettings.cs"); okAgain {
		t.Fatalf("C# member cap skeleton should be idempotent")
	}
}

func makeBenchJavaSource(numMethods int) string {
	var b strings.Builder
	b.WriteString("package com.bench;\n\nimport java.util.List;\nimport java.util.Map;\nimport java.util.ArrayList;\n\npublic class BenchService {\n")
	for i := 0; i < numMethods; i++ {
		fmt.Fprintf(&b, "    public int compute%03d(String input, int seed) {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "        int v%d = input.length() + seed + %d + %d;\n", j, i, j)
		}
		b.WriteString("        return v0;\n    }\n\n")
	}
	b.WriteString("}\n")
	return addLineGutter(b.String(), 1, "arrow")
}

func makeBenchCCPPSource(numFuncs int) string {
	var b strings.Builder
	b.WriteString("#pragma once\n#include <cstdint>\n#include <string>\n#include <vector>\n\nnamespace bench {\n")
	for i := 0; i < numFuncs; i++ {
		fmt.Fprintf(&b, "int compute_%03d(const std::string& input, int seed) {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "    int v%d = static_cast<int>(input.size()) + seed + %d + %d;\n", j, i, j)
		}
		b.WriteString("    return v0;\n}\n\n")
	}
	b.WriteString("}\n")
	return addLineGutter(b.String(), 1, "colon")
}

func makeBenchCSharpSource(numMethods int) string {
	var b strings.Builder
	b.WriteString("using System;\nusing System.Collections.Generic;\n\nnamespace Bench;\n\npublic class BenchRunner\n{\n")
	for i := 0; i < numMethods; i++ {
		fmt.Fprintf(&b, "    public int Compute%03d(string input, int seed)\n    {\n", i)
		for j := 0; j < 18; j++ {
			fmt.Fprintf(&b, "        var v%d = input.Length + seed + %d + %d;\n", j, i, j)
		}
		b.WriteString("        return v0;\n    }\n\n")
	}
	b.WriteString("}\n")
	return addLineGutter(b.String(), 1, "arrow")
}

func makeBenchSQLSource(numRows int) string {
	var b strings.Builder
	b.WriteString("-- Bench migration\nCREATE TABLE events (id BIGINT PRIMARY KEY, name VARCHAR(64) NOT NULL, payload TEXT);\n\nINSERT INTO events (id, name, payload) VALUES\n")
	for i := 1; i <= numRows; i++ {
		sep := ","
		if i == numRows {
			sep = ";"
		}
		fmt.Fprintf(&b, "  (%d, 'evt_%04d', 'payload_value_for_benchmark_row_%04d')%s\n", i, i, i, sep)
	}
	return b.String()
}

func makeBenchYAMLSource(numItems int) string {
	var b strings.Builder
	b.WriteString("# Bench config\nversion: \"3.9\"\nservices:\n  api:\n    image: acme/api:latest\n    routes:\n")
	for i := 1; i <= numItems; i++ {
		fmt.Fprintf(&b, "      - target_%03d: \"/api/v1/resource/%03d\"\n        weight: %d\n", i, i, i)
	}
	return b.String()
}

func makeBenchJSONSchemaSource(numProps int) string {
	props := make(map[string]any, numProps)
	req := make([]any, 0, numProps)
	for i := 0; i < numProps; i++ {
		k := fmt.Sprintf("field_%03d", i)
		req = append(req, k)
		props[k] = map[string]any{
			"title":       fmt.Sprintf("Field %03d", i),
			"type":        "string",
			"description": fmt.Sprintf("First sentence for field %03d. Second verbose documentation sentence describing operational usage patterns and historical migration constraints in excessive detail.", i),
			"examples":    []any{fmt.Sprintf("example-value-%03d-alpha", i), fmt.Sprintf("example-value-%03d-beta", i)},
		}
	}
	doc := map[string]any{
		"$schema":    "https://json-schema.org/draft/2020-12/schema",
		"type":       "object",
		"required":   req,
		"properties": props,
	}
	raw, _ := json.MarshalIndent(doc, "", "  ")
	return string(raw)
}

func BenchmarkDistillCodeToSkeletonJava(b *testing.B) {
	src := makeBenchJavaSource(12)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "BenchService.java"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonCCPP(b *testing.B) {
	src := makeBenchCCPPSource(12)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "bench.cpp"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonCSharp(b *testing.B) {
	src := makeBenchCSharpSource(12)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "BenchRunner.cs"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonSQL(b *testing.B) {
	src := makeBenchSQLSource(200)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "seed.sql"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonYAML(b *testing.B) {
	src := makeBenchYAMLSource(120)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "config.yaml"); !ok {
			b.Fatal("expected ok")
		}
	}
}

func BenchmarkDistillCodeToSkeletonJSONSchema(b *testing.B) {
	src := makeBenchJSONSchemaSource(40)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := DistillCodeToSkeleton(src, "schema.json"); !ok {
			b.Fatal("expected ok")
		}
	}
}
