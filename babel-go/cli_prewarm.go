package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

const (
	prewarmDefaultMaxFiles = 16
	prewarmMaxFilesLimit   = 128
	prewarmMaxFileBytes    = 512 * 1024 // 512 KiB strict bound
)

var prewarmDefaultWorkspaceFiles = []string{
	"AGENTS.md",
	"CLAUDE.md",
	".cursorrules",
	".github/copilot-instructions.md",
	"GEMINI.md",
	"CODEX.md",
}

// parseDomainFlagList normalizes comma-separated domain names and ergonomic CLI/API aliases
// ("code" -> "coding-agent", "general" -> "common", "auto" -> "auto", "off"/"none" -> nil).
func parseDomainFlagList(raw string, defaultDomains []string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return append([]string(nil), defaultDomains...), nil
	}
	lower := strings.ToLower(trimmed)
	if lower == "off" || lower == "none" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "" {
			continue
		}
		switch tok {
		case "code", "coding":
			tok = "coding-agent"
		case "general", "default":
			tok = "common"
		case "auto":
			// valid special selector
		default:
			if !validDomainName(tok) {
				return nil, fmt.Errorf(cliText("无效的领域名称: %q", "invalid domain name: %q"), part)
			}
		}
		if !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	if len(out) > 16 {
		return nil, fmt.Errorf("%s", cliText("最多同时指定 16 个领域", "at most 16 domains may be specified"))
	}
	return out, nil
}

func isDisallowedSecretPromptPath(path string) bool {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(path)))
	if base == "" {
		return false
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	switch base {
	case "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		".netrc", ".npmrc", ".pypirc", ".git-credentials", ".pgpass",
		"credentials", "credentials.json", "credentials.yaml", "credentials.yml", "credentials.toml",
		"secrets.json", "secrets.yaml", "secrets.yml",
		".babel_config.json", "babel.config.json":
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

func isAllowedOSSymlinkPrefix(p string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	switch filepath.Clean(p) {
	case "/var", "/tmp", "/etc":
		return true
	default:
		return false
	}
}

func walkNoSymlinkComponents(base string, relParts []string, targetPath string, requireWithinRoot, allowOSPrefix bool) error {
	cur := base
	segs := make([]string, 0, len(relParts))
	for _, seg := range relParts {
		if seg == "" || seg == "." {
			continue
		}
		if requireWithinRoot && seg == ".." {
			return fmt.Errorf(cliText("路径不允许跳出当前工作区: %s", "path must not escape workspace root: %s"), targetPath)
		}
		segs = append(segs, seg)
	}
	for i, seg := range segs {
		cur = filepath.Join(cur, seg)
		linfo, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			if allowOSPrefix && i < len(segs)-1 && isAllowedOSSymlinkPrefix(cur) {
				continue
			}
			return fmt.Errorf(cliText("安全策略拒绝跟随符号链接: %s", "refusing to follow symlink: %s"), targetPath)
		}
	}
	return nil
}

// verifyRegularFileNoSymlink checks every component along relative and absolute paths
// via os.Lstat so symlinks are never followed, and optionally enforces workspace root containment.
func verifyRegularFileNoSymlink(rootDir, targetPath string, requireWithinRoot bool) (string, os.FileInfo, error) {
	cleaned := filepath.Clean(targetPath)
	if cleaned == "" || cleaned == "." {
		return "", nil, fmt.Errorf("%s", cliText("文件路径不能为空", "file path must not be empty"))
	}
	if isDisallowedSecretPromptPath(cleaned) {
		return "", nil, fmt.Errorf(cliText("安全策略拒绝读取疑似密钥/凭据文件: %s", "refusing to read potential secret/credential file: %s"), targetPath)
	}

	var checkPath string
	if filepath.IsAbs(cleaned) {
		if requireWithinRoot {
			return "", nil, fmt.Errorf(cliText("工作区自动发现仅允许相对路径: %s", "workspace discovery requires relative path: %s"), targetPath)
		}
		checkPath = cleaned
		checkedUnderRoot := false
		cleanRoot := filepath.Clean(rootDir)
		candidates := []string{cleanRoot}
		if resolvedRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil && resolvedRoot != "" && resolvedRoot != cleanRoot {
			candidates = append(candidates, filepath.Clean(resolvedRoot))
		}
		for _, base := range candidates {
			rel, err := filepath.Rel(base, cleaned)
			if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				if err := walkNoSymlinkComponents(base, strings.Split(filepath.ToSlash(rel), "/"), targetPath, false, false); err != nil {
					return "", nil, err
				}
				checkedUnderRoot = true
				break
			}
		}
		if !checkedUnderRoot {
			vol := filepath.VolumeName(cleaned)
			rest := strings.TrimPrefix(cleaned, vol)
			fsRoot := vol + string(filepath.Separator)
			if err := walkNoSymlinkComponents(fsRoot, strings.Split(filepath.ToSlash(rest), "/"), targetPath, false, true); err != nil {
				return "", nil, err
			}
		}
	} else {
		checkPath = filepath.Join(rootDir, cleaned)
		if err := walkNoSymlinkComponents(rootDir, strings.Split(filepath.ToSlash(cleaned), "/"), targetPath, requireWithinRoot, false); err != nil {
			return "", nil, err
		}
	}

	linfo, err := os.Lstat(checkPath)
	if err != nil {
		return "", nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf(cliText("安全策略拒绝跟随符号链接: %s", "refusing to follow symlink: %s"), targetPath)
	}
	if !linfo.Mode().IsRegular() {
		return "", nil, fmt.Errorf(cliText("仅允许读取常规文件: %s", "only regular files are allowed: %s"), targetPath)
	}
	if requireWithinRoot {
		resolvedRoot, err := filepath.EvalSymlinks(rootDir)
		if err != nil {
			resolvedRoot = filepath.Clean(rootDir)
		}
		resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(checkPath))
		if err != nil {
			return "", nil, err
		}
		if !isPathWithinDir(resolvedRoot, resolvedParent) {
			return "", nil, fmt.Errorf(cliText("路径解析后超出当前工作区范围: %s", "resolved path escapes workspace root: %s"), targetPath)
		}
	}
	if linfo.Size() > prewarmMaxFileBytes {
		return "", nil, fmt.Errorf(cliText("文件大小超过 %d 字节上限: %s", "file exceeds %d byte limit: %s"), prewarmMaxFileBytes, targetPath)
	}
	return checkPath, linfo, nil
}

type prewarmFileResult struct {
	Path           string  `json:"path"`
	Status         string  `json:"status"` // compiled | cache_hit | dry_run_cached | dry_run_miss | skipped | error
	CacheHit       bool    `json:"cache_hit"`
	OrigTokens     int     `json:"orig_tokens"`
	CompTokens     int     `json:"comp_tokens"`
	SavedTokens    int     `json:"saved_tokens"`
	SavedPct       float64 `json:"saved_pct"`
	Strategy       string  `json:"strategy,omitempty"`
	AdoptedChunks  int     `json:"adopted_chunks,omitempty"`
	FallbackChunks int     `json:"fallback_chunks,omitempty"`
	TotalChunks    int     `json:"total_chunks,omitempty"`
	ElapsedMs      int64   `json:"elapsed_ms,omitempty"`
	Error          string  `json:"error,omitempty"`
}

type prewarmSummary struct {
	DryRun             bool                `json:"dry_run"`
	Profile            string              `json:"profile"`
	Domains            []string            `json:"domains,omitempty"`
	CachePath          string              `json:"cache_path"`
	MaxFiles           int                 `json:"max_files"`
	AutoDiscovered     bool                `json:"auto_discovered"`
	Truncated          int                 `json:"truncated,omitempty"`
	TotalFiles         int                 `json:"total_files"`
	CompiledFiles      int                 `json:"compiled_files"`
	CacheHits          int                 `json:"cache_hits"`
	SkippedFiles       int                 `json:"skipped_files,omitempty"`
	FailedFiles        int                 `json:"failed_files"`
	TotalOrigTokens    int                 `json:"total_orig_tokens"`
	TotalCompTokens    int                 `json:"total_comp_tokens"`
	TotalSavedTokens   int                 `json:"total_saved_tokens"`
	TotalSavedPct      float64             `json:"total_saved_pct"`
	TotalAdoptedChunks int                 `json:"total_adopted_chunks,omitempty"`
	TotalChunks        int                 `json:"total_chunks,omitempty"`
	Files              []prewarmFileResult `json:"files"`
}

func runCLIPrewarm(args []string, stdout, stderr io.Writer) int {
	valueFlags := map[string]bool{
		"profile":   true,
		"domain":    true,
		"max-files": true,
	}
	reordered := reorderFlagsBeforePositionals(args, valueFlags)

	fs := flag.NewFlagSet("babel prewarm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	profileFlag := fs.String("profile", "", cliText("指定编译配置方案名称", "Compiler profile name"))
	domainFlag := fs.String("domain", "", cliText("领域（如 code、general、auto、coding-agent；默认 auto 与透明代理对齐）", "Domain(s): code, general, auto, coding-agent (default: auto)"))
	dryRunFlag := fs.Bool("dry-run", false, cliText("仅扫描文件、估算 Token 与检查缓存命中，不调用编译模型也不写缓存", "Discover files and inspect cache status without calling compiler LLM"))
	verifyFlag := fs.Bool("verify", false, cliText("预热时同时执行语义校验", "Run semantic validation during prewarm"))
	jsonOut := fs.Bool("json", false, cliText("输出结构化 JSON 摘要", "Output structured JSON summary"))
	maxFilesFlag := fs.Int("max-files", prewarmDefaultMaxFiles, cliText("最多处理的提示词文件数（默认 16，上限 128）", "Maximum number of prompt files to process (default 16, max 128)"))

	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("prewarm", stdout, stderr)
			return 0
		}
		return 2
	}

	writeUsageErr := func(msg string) int {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	if *maxFilesFlag <= 0 || *maxFilesFlag > prewarmMaxFilesLimit {
		return writeUsageErr(fmt.Sprintf(
			cliText("--max-files 须在 1 至 %d 之间，当前为 %d", "--max-files must be between 1 and %d, got %d"),
			prewarmMaxFilesLimit, *maxFilesFlag,
		))
	}

	initDiskCache()
	_, _ = reloadDomains()

	domains, domErr := parseDomainFlagList(*domainFlag, []string{"auto"})
	if domErr != nil {
		return writeUsageErr(domErr.Error())
	}

	cfg := loadConfig()
	prof, profErr := resolveCompileProfile(cfg, CompileReq{Profile: strings.TrimSpace(*profileFlag)})
	if profErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, profErr.Error())
	}

	cwd, cwdErr := os.Getwd()
	if cwdErr != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %v", cliText("获取当前目录失败", "failed to get working directory"), cwdErr))
	}

	summary := prewarmSummary{
		DryRun:    *dryRunFlag,
		Profile:   firstNonEmpty(prof.Name, "default"),
		Domains:   domains,
		CachePath: cacheFilePath(),
		MaxFiles:  *maxFilesFlag,
		Files:     []prewarmFileResult{},
	}

	type targetSpec struct {
		displayPath       string
		requireWithinRoot bool
	}
	var targets []targetSpec
	if fs.NArg() == 0 {
		summary.AutoDiscovered = true
		for _, rel := range prewarmDefaultWorkspaceFiles {
			if len(targets) >= *maxFilesFlag {
				break
			}
			full, _, err := verifyRegularFileNoSymlink(cwd, rel, true)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				summary.SkippedFiles++
				summary.Files = append(summary.Files, prewarmFileResult{
					Path:   rel,
					Status: "skipped",
					Error:  err.Error(),
				})
				continue
			}
			_ = full
			targets = append(targets, targetSpec{displayPath: rel, requireWithinRoot: true})
		}
	} else {
		rawArgs := fs.Args()
		if len(rawArgs) > *maxFilesFlag {
			summary.Truncated = len(rawArgs) - *maxFilesFlag
			rawArgs = rawArgs[:*maxFilesFlag]
		}
		for _, arg := range rawArgs {
			targets = append(targets, targetSpec{displayPath: arg, requireWithinRoot: false})
		}
	}

	cacheDirty := false
	for _, spec := range targets {
		started := time.Now()
		resolvedPath, _, secErr := verifyRegularFileNoSymlink(cwd, spec.displayPath, spec.requireWithinRoot)
		if secErr != nil {
			summary.FailedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:   spec.displayPath,
				Status: "error",
				Error:  secErr.Error(),
			})
			continue
		}
		data, readErr := readBoundedRegularFile(resolvedPath, prewarmMaxFileBytes)
		if readErr != nil {
			summary.FailedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:   spec.displayPath,
				Status: "error",
				Error:  readErr.Error(),
			})
			continue
		}
		if !utf8.Valid(data) {
			summary.FailedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:   spec.displayPath,
				Status: "error",
				Error:  cliText("文件不是有效 UTF-8 文本", "file is not valid UTF-8 text"),
			})
			continue
		}
		text := string(data)
		if strings.TrimSpace(text) == "" {
			summary.SkippedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:   spec.displayPath,
				Status: "skipped",
				Error:  cliText("文件内容为空", "file is empty"),
			})
			continue
		}

		origMeasure, mErr := measureTokens(text, prof.TokenEncoding)
		if mErr != nil {
			summary.FailedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:   spec.displayPath,
				Status: "error",
				Error:  mErr.Error(),
			})
			continue
		}

		compileReq := CompileReq{
			Profile:               prof.Name,
			Text:                  text,
			Domains:               domains,
			Strategy:              "deep",
			ParallelChunks:        true,
			AutoRepairLiterals:    true,
			SkipAuditIfNotShorter: true,
			Verify:                *verifyFlag,
		}

		if *dryRunFlag {
			hit, cachedText := lookupPrewarmCacheEntry(compileReq, prof)
			res := prewarmFileResult{
				Path:       spec.displayPath,
				CacheHit:   hit,
				OrigTokens: origMeasure.Tokens,
				CompTokens: origMeasure.Tokens,
				Status:     "dry_run_miss",
				ElapsedMs:  time.Since(started).Milliseconds(),
			}
			if hit && strings.TrimSpace(cachedText) != "" {
				res.Status = "dry_run_cached"
				if cm, cErr := measureTokens(cachedText, prof.TokenEncoding); cErr == nil {
					res.CompTokens = cm.Tokens
					if origMeasure.Tokens > cm.Tokens {
						res.SavedTokens = origMeasure.Tokens - cm.Tokens
						res.SavedPct = telemetry.RoundPct(float64(res.SavedTokens) / float64(origMeasure.Tokens) * 100)
					}
				}
				summary.CacheHits++
			}
			_, plan := newCompileChunkPlan(compileReq, true)
			if plan.shouldChunk {
				if ch := plan.selectChunks(); len(ch) >= 2 {
					res.TotalChunks = len(ch)
				}
			}
			summary.TotalOrigTokens += res.OrigTokens
			summary.TotalCompTokens += res.CompTokens
			summary.TotalSavedTokens += res.SavedTokens
			summary.TotalChunks += res.TotalChunks
			summary.Files = append(summary.Files, res)
			continue
		}

		out, err := doCompileContext(context.Background(), compileReq)
		if err != nil {
			summary.FailedFiles++
			summary.Files = append(summary.Files, prewarmFileResult{
				Path:       spec.displayPath,
				Status:     "error",
				OrigTokens: origMeasure.Tokens,
				ElapsedMs:  time.Since(started).Milliseconds(),
				Error:      redactSecrets(redactURLQuerySecret(err.Error())),
			})
			continue
		}
		origTok := out.Stats.OriginalTokens
		if origTok <= 0 {
			origTok = origMeasure.Tokens
		}
		compTok := out.Stats.CompiledTokens
		if compTok <= 0 {
			compTok = origTok
		}
		savedTok := 0
		savedPct := 0.0
		if origTok > compTok {
			savedTok = origTok - compTok
			savedPct = telemetry.RoundPct(float64(savedTok) / float64(origTok) * 100)
		}
		status := "compiled"
		if out.CacheHit {
			status = "cache_hit"
			summary.CacheHits++
		} else {
			summary.CompiledFiles++
			cacheDirty = true
		}
		fileRes := prewarmFileResult{
			Path:           spec.displayPath,
			Status:         status,
			CacheHit:       out.CacheHit,
			OrigTokens:     origTok,
			CompTokens:     compTok,
			SavedTokens:    savedTok,
			SavedPct:       savedPct,
			Strategy:       out.Strategy,
			AdoptedChunks:  out.AdoptedChunks,
			FallbackChunks: out.FallbackChunks,
			TotalChunks:    out.TotalChunks,
			ElapsedMs:      out.ElapsedMs,
		}
		summary.TotalOrigTokens += origTok
		summary.TotalCompTokens += compTok
		summary.TotalSavedTokens += savedTok
		summary.TotalAdoptedChunks += out.AdoptedChunks
		summary.TotalChunks += out.TotalChunks
		summary.Files = append(summary.Files, fileRes)
	}

	if cacheDirty {
		saveDiskCacheOnly()
	}

	summary.TotalFiles = len(summary.Files)
	if summary.TotalOrigTokens > 0 && summary.TotalSavedTokens > 0 {
		summary.TotalSavedPct = telemetry.RoundPct(float64(summary.TotalSavedTokens) / float64(summary.TotalOrigTokens) * 100)
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, summary)
		if summary.FailedFiles > 0 {
			return 1
		}
		return 0
	}

	renderCLIPrewarmTable(stdout, stderr, summary)
	if summary.FailedFiles > 0 {
		return 1
	}
	return 0
}

func lookupPrewarmCacheEntry(req CompileReq, p Profile) (bool, string) {
	key, err := candidateCacheKey(req, p)
	if err != nil || key == "" {
		return false, ""
	}
	cacheMutex.RLock()
	entry, ok := diskCache[key]
	cacheMutex.RUnlock()
	if !ok || strings.TrimSpace(entry.Compiled) == "" {
		return false, ""
	}
	return true, entry.Compiled
}

func renderCLIPrewarmTable(stdout, stderr io.Writer, s prewarmSummary) {
	ui := newCLIUI(stdout, stderr)
	title := cliText("Babel 编译缓存预热", "Babel Compile Cache Prewarm")
	if s.DryRun {
		title = cliText("Babel 编译缓存预热（Dry-Run 预览）", "Babel Compile Cache Prewarm (Dry-Run)")
	}
	ui.Intro(title)
	domDesc := "off"
	if len(s.Domains) > 0 {
		domDesc = strings.Join(s.Domains, ",")
	}
	ui.Info(fmt.Sprintf("%s: %s | %s: %s | %s: %s",
		cliText("配置方案", "Profile"), s.Profile,
		cliText("领域", "Domains"), domDesc,
		cliText("缓存文件", "Cache"), s.CachePath,
	))

	if len(s.Files) == 0 {
		ui.Info(cliText(
			"当前目录未发现标准提示词文件（AGENTS.md / CLAUDE.md / .cursorrules / .github/copilot-instructions.md / GEMINI.md / CODEX.md），可显式传入文件路径：babel prewarm <file...>",
			"No standard workspace prompt files found (AGENTS.md / CLAUDE.md / .cursorrules / .github/copilot-instructions.md / GEMINI.md / CODEX.md). Pass explicit files: babel prewarm <file...>",
		))
		return
	}

	fmt.Fprintf(stdout, "\n%-34s  %-14s  %-15s  %-8s  %-8s  %s\n",
		"FILE", "STATUS", "TOKENS", "SAVED", "CHUNKS", "TIME")
	fmt.Fprintf(stdout, "%s\n", strings.Repeat("-", 92))
	for _, f := range s.Files {
		tokCol := "-"
		if f.OrigTokens > 0 {
			tokCol = fmt.Sprintf("%d->%d", f.OrigTokens, f.CompTokens)
		}
		savedCol := "-"
		if f.SavedTokens > 0 {
			savedCol = fmt.Sprintf("%.1f%%", f.SavedPct)
		} else if f.OrigTokens > 0 {
			savedCol = "0.0%"
		}
		chunkCol := "-"
		if f.TotalChunks >= 2 {
			chunkCol = fmt.Sprintf("%d/%d", f.AdoptedChunks, f.TotalChunks)
		}
		timeCol := fmt.Sprintf("%dms", f.ElapsedMs)
		displayPath := f.Path
		if len(displayPath) > 34 {
			displayPath = "..." + displayPath[len(displayPath)-31:]
		}
		fmt.Fprintf(stdout, "%-34s  %-14s  %-15s  %-8s  %-8s  %s\n",
			displayPath, f.Status, tokCol, savedCol, chunkCol, timeCol)
		if f.Error != "" {
			fmt.Fprintf(stdout, "    ! %s\n", f.Error)
		}
	}
	fmt.Fprintf(stdout, "%s\n", strings.Repeat("-", 92))
	fmt.Fprintf(stdout, "%s: %d->%d (%s %d, %.1f%%) | %s=%d %s=%d %s=%d\n",
		cliText("合计", "Total"),
		s.TotalOrigTokens, s.TotalCompTokens,
		cliText("省", "saved"), s.TotalSavedTokens, s.TotalSavedPct,
		cliText("新编译", "compiled"), s.CompiledFiles,
		cliText("命中缓存", "cached"), s.CacheHits,
		cliText("失败", "failed"), s.FailedFiles,
	)
	if s.Truncated > 0 {
		ui.Info(fmt.Sprintf(cliText("已按 --max-files=%d 截断，跳过其余 %d 个文件", "Truncated at --max-files=%d (%d additional files skipped)"), s.MaxFiles, s.Truncated))
	}
}
