---
name: Babel Compiler Web Console
description: Architectural semantic-routing instrument console for transparent prompt compression, verification gates, and token telemetry.
colors:
  night-canvas: "#070a18"
  night-surface: "#0d1228"
  night-surface-elevated: "#121836"
  night-surface-hover: "#182046"
  night-inset: "#050814"
  night-text-primary: "#eef2ff"
  night-text-secondary: "#b4bce0"
  night-text-muted: "#8b96c4"
  night-text-faint: "#7884ba"
  night-accent-primary: "#6c8cff"
  night-accent-hover: "#8ca6ff"
  night-accent-cyan: "#38d9f5"
  night-accent-ink: "#040714"
  dark-canvas: "#08090a"
  dark-surface: "#0f1011"
  dark-surface-elevated: "#15171a"
  dark-inset: "#050607"
  dark-accent-primary: "#4c56c8"
  light-canvas: "#faf9f5"
  light-surface: "#ffffff"
  light-surface-elevated: "#f4f2eb"
  light-inset: "#f2f0e8"
  light-text-primary: "#141413"
  light-text-muted: "#5a5851"
  light-text-faint: "#5e5c55"
  light-accent-primary: "#2f45c5"
  status-ok: "#34d399"
  status-warn: "#f59e0b"
  status-error: "#f87171"
  status-info: "#38bdf8"
  dark-status-info: "#8c96ff"
typography:
  display:
    fontFamily: "\"JetBrains Mono\", \"SFMono-Regular\", Menlo, monospace"
    fontSize: "1.5rem"
    fontWeight: 600
    lineHeight: 1.2
    letterSpacing: "-0.01em"
  headline:
    fontFamily: "-apple-system, BlinkMacSystemFont, \"Inter\", \"PingFang SC\", \"Noto Sans SC\", sans-serif"
    fontSize: "1.25rem"
    fontWeight: 600
    lineHeight: 1.3
    letterSpacing: "-0.01em"
  title:
    fontFamily: "-apple-system, BlinkMacSystemFont, \"Inter\", \"PingFang SC\", \"Noto Sans SC\", sans-serif"
    fontSize: "0.9375rem"
    fontWeight: 600
    lineHeight: 1.4
    letterSpacing: "0em"
  body:
    fontFamily: "-apple-system, BlinkMacSystemFont, \"Inter\", \"PingFang SC\", \"Noto Sans SC\", sans-serif"
    fontSize: "0.875rem"
    fontWeight: 400
    lineHeight: 1.5
    letterSpacing: "0em"
  label:
    fontFamily: "\"JetBrains Mono\", \"SFMono-Regular\", Menlo, monospace"
    fontSize: "0.75rem"
    fontWeight: 500
    lineHeight: 1.33
    letterSpacing: "0em"
rounded:
  xs: "4px"
  sm: "4px"
  md: "6px"
spacing:
  xs: "4px"
  sm: "8px"
  md: "12px"
  lg: "16px"
  xl: "20px"
components:
  button-primary:
    backgroundColor: "{colors.night-accent-primary}"
    textColor: "{colors.night-accent-ink}"
    typography: "{typography.body}"
    rounded: "{rounded.sm}"
    padding: "0 14px"
    height: "32px"
  button-primary-hover:
    backgroundColor: "{colors.night-accent-hover}"
  button-secondary:
    backgroundColor: "{colors.night-surface-elevated}"
    textColor: "{colors.night-text-primary}"
    typography: "{typography.body}"
    rounded: "{rounded.sm}"
    padding: "0 14px"
    height: "32px"
  button-danger:
    backgroundColor: "rgba(248, 113, 113, 0.13)"
    textColor: "{colors.status-error}"
    typography: "{typography.body}"
    rounded: "{rounded.sm}"
    padding: "0 10px"
    height: "28px"
  status-tag:
    backgroundColor: "{colors.night-surface-elevated}"
    textColor: "{colors.night-text-secondary}"
    typography: "{typography.label}"
    rounded: "{rounded.xs}"
    padding: "2px 8px"
  panel-surface:
    backgroundColor: "{colors.night-surface}"
    textColor: "{colors.night-text-primary}"
    rounded: "{rounded.md}"
    padding: "16px"
  input-field:
    backgroundColor: "{colors.night-inset}"
    textColor: "{colors.night-text-primary}"
    typography: "{typography.label}"
    rounded: "{rounded.sm}"
    padding: "0 10px"
    height: "32px"
  nav-tab:
    backgroundColor: "transparent"
    textColor: "{colors.night-text-muted}"
    typography: "{typography.body}"
    padding: "10px 12px"
---

# Design System: Babel Compiler Web Console

## Overview
**Creative North Star: "The Architectural Telemetry Console"**
Babel Compiler Web Console is a local-first operational instrument board for inspecting transparent prompt rewriting, semantic equivalence gates, and token savings across Anthropic, OpenAI, and Gemini traffic. Every surface treats prompt telemetry like precision laboratory hardware: dense 1px hairline partitions, sharp orthogonal geometry, high-contrast tabular numerals, and zero decorative pill clutter.

Three synchronized theme modes anchor the experience: `night` (default cosmic indigo-obsidian harmonized with the brand poster), `dark` (monochrome obsidian), and `light` (warm alabaster paper). All styling ships strictly self-contained with zero external font or CDN dependencies so the embedded Go binary satisfies strict local CSP headers.

**Key Characteristics:**
- Architectural 1px hairline panels (`6px` outer radius) and crisp `4px` controls with zero `9999px` pill badges and zero `radial-gradient` halos.
- Collapsible desktop workspace rail (`220px` / `56px`) paired with a `< 768px` mobile header and portaled drawer.
- Square `6px x 6px` (`1.5px` radius) status dots and underline tab rails (`Tabs.tsx`) instead of rounded capsules.
- Strict WCAG AA text contrast (`>= 4.5:1`) across primary, secondary, muted, and faint placeholder roles in all three themes (including light `--status-ok: #0f6b3d`).
- Tabular numerals (`font-variant-numeric: tabular-nums`) on every token counter, latency readout, ratio readout, and timestamp.
- Top-layer portals (`z-50` on `document.body`) for drawers, `ConfirmDialog`, `ToastProvider`, `ShortcutsModal`, and `CommandPalette`, with non-interactive (`pointer-events: none`) background 3D lattice rendering.

## Colors
The palette pairs deep low-glare instrument canvases with high-legibility cool indigo/cyan accents and unambiguous semantic state hues.

### Primary
- **Night Indigo Accent** (`#6c8cff` / hover `#8ca6ff`): Primary interactive actions, active underline indicators, and cumulative savings trend strokes in `night` mode (mapped to `#4c56c8` in `dark` and `#2f45c5` in `light`).
- **Telemetry Cyan** (`#38d9f5` in `night`, `#7a88ff` in `dark`, `#2f45c5` in `light`): Secondary highlight for adoption rate readouts, active compilation stage pulses, and focus rings.

### Neutral
- **Night Canvas & Inset** (`#070a18` canvas / `#050814` inset): Base viewport and recessed input/code wells in `night`, topped by a subtle linear top wash (`linear-gradient(180deg, rgba(108, 140, 255, 0.05) 0%, transparent 240px)`) with zero radial halos.
- **Night Panels** (`#0d1228` surface / `#121836` elevated / `#182046` hover): Layered tonal surfaces separated by `1px` translucent lilac hairlines (`rgba(185, 166, 255, 0.16)`).
- **Text Hierarchy** (`#eef2ff` primary / `#b4bce0` secondary / `#8b96c4` muted / `#7884ba` faint): Guarantees `>= 4.8:1` contrast even for placeholder text on recessed `#050814` inputs; `dark` uses `#7c818a` faint (`5.18:1` on `#050607`) and `light` uses `#5e5c55` faint on `#f2f0e8`.

### Semantic Status
- **Adopted Emerald** (`#34d399` night / `#2eb44d` dark / `#0f6b3d` light): Adopted rewrites, `<1ms` fast-path savings, and healthy `CLOSED` / `pass` states (exceeding `4.5:1` AA contrast across all three themes).
- **Dry-Run Amber** (`#f59e0b` night / `#e5a00d` dark / `#8f4b04` light): Dry-run observation telemetry, budget fallback notices, and `BABEL_AUTH_TOKEN` unlock banners.
- **Gate Failure Coral** (`#f87171` night / `#f46a6e` dark / `#b52020` light): Validation gate rejections, `OPEN` circuit states, and destructive action confirmations.
- **Info Sky** (`#38bdf8` night / `#8c96ff` dark / `#2f45c5` light): Active profile indicators and cache-hit tags (`dark` `--status-info: #8c96ff` with `--status-info-tint: rgba(94, 106, 210, 0.15)`).

**The Single-Accent Focus Rule.** Reserve high-chroma indigo and cyan strictly for primary CTAs, active tabs, and focus rings; never wash entire panel backgrounds in saturated gradients.

## Typography
**Display / Body / Label-Mono Fonts:** System sans stack (`-apple-system, BlinkMacSystemFont, "Inter", "PingFang SC", "Noto Sans SC", sans-serif`) for Chinese/English UI copy paired with monospace (`"JetBrains Mono", "SFMono-Regular", Menlo, monospace`) for token counts, URLs, timestamps, diffs, and Babel DSL output. Root `html` remains `16px` so `rem` utility scales preserve a `12px` functional floor everywhere.

### Hierarchy
- **Display** (`600`, `1.5rem` / `24px`, line-height `1.2`, tabular monospace): KPI hero counters across Proxy, Insights, and History telemetry strips.
- **Headline** (`600`, `1.25rem` / `20px`, line-height `1.3`, tracking `-0.01em`): View `<h1>` headers (`透明代理`, `节省看板`, `历史记录`, `提示词编译台`, `领域词典库`, `方案与上游设置`), giving a `>= 1.33:1` step above panel `<h2>` titles.
- **Title** (`600`, `0.9375rem` / `15px`, line-height `1.4`): Panel and modal `<h2>` section headings.
- **Body** (`400`, `0.875rem` / `14px`, line-height `1.5`): Base document copy, view subtitles (`13px`–`14px`), and primary tab/button labels.
- **Label** (`500`, `0.75rem` / `12px`, line-height `1.33`): Form field labels, compact buttons, table headers, status tags, and footer status readouts—maintaining a strict `12px` minimum across all interactive UI text.

**The 12px Floor Rule.** Never scale root `html` below `16px` or render interactive labels/metadata smaller than `12px` (`0.75rem`), ensuring crisp legibility on both `1440px` desktop monitors and `390px` mobile screens.

## Layout
- **Container & Grid:** Centered `1440px` max-width workspace (`16px` horizontal padding, `20px` vertical padding) alongside the collapsible left rail, using responsive CSS Grid (`grid-cols-1 sm:grid-cols-2 lg:grid-cols-5` for KPI strips; `md:grid-cols-3` for the Live 3-Step Proxy Pipeline strip; `lg:grid-cols-2` for Compiler IDE split panes and Insights breakdown tables).
- **Collapsible Desktop Left Rail (`>= 768px`, `220px` expanded / `56px` collapsed):** Sticky full-height `z-20` navigation rail (`[` toggles and persists `babel_sidebar_collapsed` in `localStorage`) housing the `BABEL COMPILER` brand bar, vertical `role="tablist"` workspace switcher (`↑`/`↓`/`Home`/`End`), `⌘K` Command Palette button, `?` Shortcuts button, About trigger, `Night`/`Dark`/`Light` theme switcher, and live runtime/breaker/profile strip.
- **Mobile Header & Drawer (`< 768px`):** `48px` sticky `z-30` top bar with drawer toggle, responsive wordmark (`BABEL` below `420px`, `BABEL COMPILER` at `>= 420px`), `⌘K`, and `?` quick actions; opens a `z-50` portaled `260px` (`max-w-[85vw]`) slide-out navigation drawer.
- **Telemetry Footer (`min-height: 28px`):** Flex-wrapped live status strip (`服务运行中`, active profile, request count, cumulative tokens saved, `熔断 CLOSED/OPEN`) so narrow `390px` viewports wrap cleanly without clipping.
- **Breakpoints:** `420px` (wordmark collapse), `640px` (`sm`), `768px` (`md`, mobile drawer vs collapsible desktop rail), `1024px` (`lg`, split panes and multi-column KPI strips).

## Elevation & Depth
Surfaces rely primarily on flat tonal layering (`--bg-inset` < `--bg-canvas` < `--bg-surface` < `--bg-surface-2` < `--bg-surface-3`) separated by `1px` hairlines rather than drop shadows.

- **Layer 0 (Canvas & Lattice):** Fixed `z-0` architectural 3D lattice backdrop (`pointer-events: none` on wrapper and `<Canvas>`) behind the workspace, paired with the interactive `ProxyLatticeShowcase` inside `ProxyView` (`h-36` compact / `h-72` expanded, hover/drag orbit, raw Three.js `<lineSegments>` with zero `@react-three/drei` dependency, and automatic static SVG fallback under `prefers-reduced-motion`). Live telemetry drives both WebGL (`BabelLatticeScene.tsx`) and static SVG (`BabelLatticeCanvas.tsx`): request arrivals (`requestsTotal`) trigger decaying pulse bursts, output lanes weight emerald (lossless fast path) vs indigo (LLM rewrite) from `fastPathTotal`/`adoptedTotal`, and the center contraction waist shifts from telemetry cyan (`CLOSED`) to amber (`HALF-OPEN`) or coral (`OPEN`) when the circuit breaker degrades.
- **Layer 1 (Workspace & Sticky Chrome):** Main content stays un-z-indexed (`position: relative` without `z-10` trap) beneath `z-20` desktop rail / `AuthBanner` and `z-30` mobile sticky header.
- **Layer 2 (Overlays & Portals):** `HistoryDetailDrawer`, `CommandPalette`, `AboutPosterModal`, `ShortcutsModal`, `ConfirmDialog`, `ToastProvider`, and the mobile navigation drawer mount via `createPortal(..., document.body)` at `z-50` with `--shadow-popover` (`0 12px 32px rgba(2, 4, 14, 0.65)` in `night`) and backdrop scrims.

**The Flat-Container Rule.** Never nest a bordered, rounded card inside another bordered card; use top hairline dividers (`border-t`) and recessed `--bg-inset` bands for sub-regions such as onboarding command blocks or empty states inside panels.

## Shapes
- **Orthogonal Precision:** Outer workspace panels use `6px` corner radius (`--radius-md`); buttons, inputs, select boxes, status tags, and code wells use `4px` (`--radius-sm` / `--radius-xs`); progress bars and indicator dots use `1px`–`2px`.
- **Zero Pill Geometry:** `9999px` / `rounded-full` capsules are prohibited across buttons, tabs, tags, and inputs.

## Components
- **Buttons (`Button.tsx`):** `sm` (`28px` height, `12px` label) and `md` (`32px` height, `13px` label) with `4px` radius in `primary`, `secondary`, `ghost`, and `danger` variants. Focus state applies a dual-ring `--focus-ring` (`2px` canvas gap + `2px` cyan/primary outline).
- **Status Tags (`StatusTag.tsx`):** Rectangular `4px` chips (`12px` font, `2px 8px` padding) pairing a `6px x 6px` square dot with semantic tint fills (`ok`, `warn`, `error`, `info`, `neutral`).
- **Underline Tabs (`Tabs.tsx`):** Horizontal `role="tablist"` (used in Client Onboarding, Insights range/chart modes, and Compiler/Domains sub-tabs) with keyboard arrow navigation and an animated `2px` bottom accent bar (`motion.span` with `layoutId`).
- **Telemetry KPI Cards (`SpotlightCard.tsx`):** Hairline-bordered `6px` cards with crisp hairline border elevation (`hover:border-[var(--border-strong)]`) and flat tonal hover tint (`hover:bg-[var(--bg-surface-2)]`)—zero `radial-gradient` halos—plus tabular `24px` `CountUp` numerals.
- **Live Proxy Pipeline, Reactive 3D Lattice & Client ETag Cache (`ProxyPipelineStrip.tsx`, `ProxyLatticeShowcase.tsx`, `web/src/api/client.ts`):** Three-stage live telemetry strip (`Client → Babel Proxy → Upstream`), collapsible/expandable telemetry-reactive 3D semantic lattice showcase (raw Three.js `<lineSegments>` + synchronized static SVG fallback reflecting `requestsTotal` arrival bursts, lossless emerald vs LLM indigo lane ratio, and `CLOSED`/`HALF-OPEN`/`OPEN` circuit waist states), and auth-safe weak ETag `304 Not Modified` client polling cache (`If-None-Match` / `Vary: Authorization`, LRU-bounded to 64 entries for `/api/logs`, `/api/history`, `/api/savings`, `/api/ledger`, and `/api/dry-run/lab`, cleared automatically on `BABEL_AUTH_TOKEN` changes).
- **Guided 3-Step Verification Stepper (`FirstRunOnboarding.tsx`):** Hairline-partitioned 3-step checklist (Step 1 Upstream connectivity → Step 2 Compiler probe → Step 3 Client setup & live traffic listener) using `24px x 24px` square `4px`-radius step badges (zero capsules), semantic status tags, and recessed `--bg-inset` inline probe feedback bands.
- **Request Inspector, Sibling-Block Switcher, Waterfall & Token-Role Delta Bar (`RequestInspectorDrawer.tsx`):** Includes an **In-Drawer Sibling-Block Switcher** (`4px`-radius rectangular block chips with `6px x 6px` semantic status dots and lazy per-block detail loading using a diff-only skeleton so request-level tabs never flash), evidence-driven horizontal waterfall timeline bars (`4px` radius, positioned by measured `start_offset_ms` and `duration_ms` across `local_fast` `--status-local`, `llm_compile` `--status-cache`, `validate_repair` `--status-ok`, and `upstream` `--accent-primary` categories, with semantic failure/fallback overrides), stacked proportional Token-Role Delta Bar (`4px` container; `system`/`tools`/`tool_result`/`history`/`user`/`other` aggregated from `orig_tokens`/`saved_tokens` with tabular numerals), and a secondary `在编译台模拟策略` ("Simulate Policy in Compiler") action that loads the request prompt straight into Policy Compare mode.
- **Side-by-Side Policy Compare & Ledger Export / Drill-Down (`PolicyComparePanel.tsx`, `InsightsPage.tsx`, `SavingsBreakdownPanel.tsx`, `HistoryPage.tsx`):** Two-column `6px`-radius parallel policy simulator (`local_fast`/`auto`/`rewrite`/`deep`) with A/B delta summary strip and unified/side-by-side diff tabs; `4px`-radius CSV/JSON Cost Ledger export controls (`redactDiagnosticText` + CSV formula-safe escaping) and clickable Breakdown → History drill-down rows (`client`, `model`, `protocol`, `role`) that open `HistoryPage` with a dismissible context banner.
- **Request-Grouped & Keyboard-Driven Request / History Lists (`requestGroups.ts`, `LiveRequestList.tsx`, `HistoryPage.tsx`, `ShortcutsModal.tsx`):** Both lists default to `按请求聚合` (with a `4px`-radius hairline `按请求聚合` | `按块展开` mode toggle), displaying 3-tier zero-double-counting request summaries (`metering` → `max(est_orig/real_prompt)`/`block_reasons` → per-block fallback; `max(elapsed_ms)` latency) and inline expandable child block sub-rows. Focusable rows support `↑`/`↓` row stepping, `←`/`→` expand/collapse in grouped mode, and `Enter` to open `RequestInspectorDrawer`—all documented in the `?` Shortcuts Modal alongside global navigation and compiler shortcuts.
- **Savings Trend & Bucket Inspector (`SavingsChart.tsx`):** Interactive SVG chart supporting `cumulative`, `detail`, and `ratio` (Compression Ratio Trend `%`) modes with click-to-pin bucket inspection and dismissible telemetry popover.
- **Word-Level Diff (`DiffViewer.tsx`):** `side-by-side` and `unified` prompt diff viewer combining line-level and word-level LCS (`computeTokenDiff`) with safe cell-limit fallbacks.
- **Dialogs, Toasts & Shortcuts (`ConfirmDialog.tsx`, `ToastProvider.tsx`, `ShortcutsModal.tsx`):** Full-viewport `z-50` body portals replacing native browser `confirm()`/`alert()` dialogs, delivering bottom-right operational status toasts, and presenting `?`-triggered keyboard shortcuts alongside `HistoryDetailDrawer`, `CommandPalette`, and `AboutPosterModal`.
- **Inputs & Selectors:** `28px`–`32px` height recessed `--bg-inset` controls (`4px` radius, `1px` hairline border) with WCAG AA `--text-faint` placeholders.

## Do's and Don'ts

### Do:
- **Do** keep `html` root font-size at `16px` and enforce `>= 12px` (`text-xs`) on all UI labels, table headers, status tags, and footer telemetry.
- **Do** render every drawer, modal, confirm dialog, toast container, and command palette through `createPortal(..., document.body)` at `z-50` and keep `<main>` free of stacking-context `z-index` traps.
- **Do** keep `pointer-events: none` on both the background 3D lattice wrapper and `<Canvas>` so background visuals never intercept clicks on `AuthBanner` or workspace controls.
- **Do** keep `<h1>` page titles immediately readable without scrambling `DecryptedText` animations.
- **Do** format negative currency deltas with leading sign (`-$0.0001`), never `$-0.0001`.
- **Do** keep transient smoke-test Bearer keys strictly in React component state—never in `localStorage`, `sessionStorage`, or URL parameters.

### Don't:
- **Don't** use `9999px` pill radii, floating multi-shadow SaaS cards, native `window.confirm()`/`window.alert()` dialogs, or boxed cards nested inside `babel-hairline-panel` containers.
- **Don't** apply `radial-gradient` halos to `body` or `SpotlightCard` hover states.
- **Don't** reference external CDNs, Google Fonts, or remote image URLs in CSS, HTML, or TSX.
- **Don't** truncate header brand controls or clip footer circuit badges on `390px` mobile viewports.
