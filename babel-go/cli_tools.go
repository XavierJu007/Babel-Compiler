package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func compileCLISingleRequestWithRecovery(compileReq CompileReq, quiet, jsonOut bool, stderr io.Writer) (CompileResp, error) {
	res, err := doCompile(compileReq)
	if err != nil && compileReq.StrictGate && !compileReq.NoCache && res.CacheHit {
		var validationErr *ValidationError
		if errors.As(err, &validationErr) && validationErr.Validation.Status == "failed" {
			if !quiet && !jsonOut {
				fmt.Fprintln(stderr, "[提示] 缓存候选未通过严格门禁，正在跳过旧缓存重新编译...")
			}
			retryReq := compileReq
			retryReq.NoCache = true
			res, err = doCompile(retryReq)
			if err == nil && res.Validation.Status == "passed" &&
				(res.Strategy == "llm_compile" || res.Strategy == "llm_parallel") &&
				strings.TrimSpace(res.Compiled) != "" {
				cfg := loadConfig()
				if resolvedProf, profErr := resolveCompileProfile(cfg, compileReq); profErr == nil {
					if key, keyErr := candidateCacheKey(compileReq, resolvedProf); keyErr == nil {
						now := time.Now()
						cacheMutex.Lock()
						setDiskCacheEntryLocked(key, CacheEntry{
							Compiled:   res.Compiled,
							Model:      resolvedProf.Model,
							Mode:       res.Dialect,
							CreatedAt:  now.Format(time.RFC3339),
							LastAccess: now.Unix(),
						})
						evictCacheIfNeededLocked()
						cacheMutex.Unlock()
						scheduleDiskCacheSave()
					}
				}
			}
		}
	}
	return res, err
}

func matchGlobSegments(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		for len(patSegs) > 1 && patSegs[1] == "**" {
			patSegs = patSegs[1:]
		}
		if len(patSegs) == 1 {
			return true
		}
		for i := 0; i <= len(pathSegs); i++ {
			if matchGlobSegments(patSegs[1:], pathSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := path.Match(patSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchGlobSegments(patSegs[1:], pathSegs[1:])
}

type globMatch struct {
	fullPath string
	relPath  string
}

func globBaseDir(pattern string) string {
	slash := filepath.ToSlash(strings.TrimSpace(pattern))
	segs := strings.Split(slash, "/")
	var base []string
	for _, seg := range segs {
		if strings.ContainsAny(seg, "*?[") {
			break
		}
		base = append(base, seg)
	}
	if len(base) == 0 {
		return "."
	}
	joined := strings.Join(base, "/")
	if strings.HasSuffix(joined, ":") {
		joined += "/"
	}
	return filepath.FromSlash(joined)
}

const (
	maxCLIGlobFiles     = 2000
	maxCLIGlobFileBytes = 8 * 1024 * 1024
)

func expandCLIGlob(pattern string) ([]globMatch, error) {
	slashPat := strings.TrimSpace(filepath.ToSlash(pattern))
	if slashPat == "" {
		return nil, fmt.Errorf("-glob 模式不能为空")
	}
	baseDir := globBaseDir(pattern)
	if info, err := os.Lstat(baseDir); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("-glob 不允许直接跟随符号链接路径: %s", baseDir)
	} else if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("-glob 仅允许读取常规文件: %s", baseDir)
		}
		return []globMatch{{fullPath: baseDir, relPath: filepath.Base(baseDir)}}, nil
	}

	baseSlash := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(baseDir)), "/")
	relPat := slashPat
	if baseSlash == "." {
		relPat = strings.TrimPrefix(relPat, "./")
	} else if strings.HasPrefix(relPat, baseSlash+"/") {
		relPat = strings.TrimPrefix(relPat, baseSlash+"/")
	}
	patSegs := strings.Split(strings.Trim(relPat, "/"), "/")

	var matches []globMatch
	err := filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(baseDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if matchGlobSegments(patSegs, strings.Split(relSlash, "/")) {
			if len(matches) >= maxCLIGlobFiles {
				return fmt.Errorf("-glob 匹配文件数超过上限 (%d)", maxCLIGlobFiles)
			}
			matches = append(matches, globMatch{fullPath: p, relPath: rel})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(matches, func(i, j int) bool {
		return filepath.ToSlash(matches[i].fullPath) < filepath.ToSlash(matches[j].fullPath)
	})
	return matches, nil
}

type cliBatchFileResult struct {
	Input          string `json:"input"`
	Output         string `json:"output"`
	Status         string `json:"status"`
	Strategy       string `json:"strategy,omitempty"`
	OriginalTokens int    `json:"original_tokens,omitempty"`
	CompiledTokens int    `json:"compiled_tokens,omitempty"`
	SavedTokens    int    `json:"saved_tokens,omitempty"`
	Error          string `json:"error,omitempty"`
}

func isPathWithinDir(root, candidate string) bool {
	relCheck, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	return relCheck != ".." && !strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) && !filepath.IsAbs(relCheck)
}

func resolveContainedOutputPath(outDir, relPath string) (string, error) {
	if filepath.IsAbs(relPath) {
		return "", fmt.Errorf("输出相对路径非法: %s", relPath)
	}
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(absOut, relPath)
	relCheck, err := filepath.Rel(absOut, dest)
	if err != nil {
		return "", err
	}
	if relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("输出路径超出目标目录范围: %s", relPath)
	}
	// Resolve symlinks top-down from outDir to dest's parent so symlinked
	// subdirectories inside outDir cannot escape outDir, while allowing outDir
	// and new subdirectories to be created on first write.
	if info, statErr := os.Lstat(absOut); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("输出根目录不允许符号链接: %s", absOut)
	}
	resolvedOut := absOut
	if evalOut, evalErr := filepath.EvalSymlinks(absOut); evalErr == nil {
		resolvedOut = evalOut
	}
	subDirRel := filepath.Dir(relCheck)
	if subDirRel != "." && subDirRel != "" {
		cur := absOut
		for _, seg := range strings.Split(filepath.ToSlash(subDirRel), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			info, statErr := os.Lstat(cur)
			if statErr != nil {
				if os.IsNotExist(statErr) {
					break
				}
				return "", statErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("输出父目录不允许符号链接: %s", cur)
			}
			if evalDir, evalErr := filepath.EvalSymlinks(cur); evalErr == nil && !isPathWithinDir(resolvedOut, evalDir) {
				return "", fmt.Errorf("输出目录解析后超出目标目录范围: %s", relPath)
			}
		}
	}
	if info, statErr := os.Lstat(dest); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("输出目标不允许覆盖符号链接: %s", relPath)
	}
	return dest, nil
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("仅允许读取常规文件: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("仅允许读取常规文件: %s", path)
	}
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", maxBytes, path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("输入文件超过单文件大小上限 (%d 字节): %s", maxBytes, path)
	}
	return data, nil
}

func runCLIGlobBatch(pattern, outDir string, baseReq CompileReq, quiet, jsonOut bool, stdout, stderr io.Writer) int {
	outDir = strings.TrimSpace(outDir)
	if outDir == "" {
		return writeCLIError(stderr, stdout, jsonOut, "-glob 批量模式必须配合 -out-dir 指定输出目录")
	}
	matches, err := expandCLIGlob(pattern)
	if err != nil {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("解析 -glob 失败: %v", err))
	}
	if len(matches) == 0 {
		return writeCLIError(stderr, stdout, jsonOut, fmt.Sprintf("未匹配到任何文件: %s", pattern))
	}

	results := make([]cliBatchFileResult, 0, len(matches))
	succeeded, failed := 0, 0
	totalOrigTok, totalCompTok := 0, 0

	for _, m := range matches {
		dest, pathErr := resolveContainedOutputPath(outDir, m.relPath)
		if pathErr != nil {
			failed++
			results = append(results, cliBatchFileResult{Input: m.fullPath, Status: "error", Error: pathErr.Error()})
			continue
		}
		rawBytes, readErr := readBoundedRegularFile(m.fullPath, maxCLIGlobFileBytes)
		if readErr != nil {
			failed++
			results = append(results, cliBatchFileResult{Input: m.fullPath, Output: dest, Status: "error", Error: readErr.Error()})
			continue
		}
		req := baseReq
		req.Text = string(rawBytes)
		res, compErr := compileCLISingleRequestWithRecovery(req, quiet, jsonOut, stderr)
		if compErr != nil {
			failed++
			results = append(results, cliBatchFileResult{
				Input: m.fullPath, Output: dest, Status: "failed",
				Strategy: res.Strategy, OriginalTokens: res.Stats.OriginalTokens, CompiledTokens: res.Stats.CompiledTokens,
				Error: compErr.Error(),
			})
			continue
		}
		outBytes := []byte(res.Compiled)
		if writeErr := writeCLIOutputFile(dest, outBytes); writeErr != nil {
			failed++
			results = append(results, cliBatchFileResult{Input: m.fullPath, Output: dest, Status: "error", Error: writeErr.Error()})
			continue
		}
		succeeded++
		totalOrigTok += res.Stats.OriginalTokens
		totalCompTok += res.Stats.CompiledTokens
		saved := res.Stats.OriginalTokens - res.Stats.CompiledTokens
		results = append(results, cliBatchFileResult{
			Input: m.fullPath, Output: dest, Status: "ok", Strategy: res.Strategy,
			OriginalTokens: res.Stats.OriginalTokens, CompiledTokens: res.Stats.CompiledTokens, SavedTokens: saved,
		})
	}

	totalSaved := totalOrigTok - totalCompTok
	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{
			"total":           len(matches),
			"succeeded":       succeeded,
			"failed":          failed,
			"original_tokens": totalOrigTok,
			"compiled_tokens": totalCompTok,
			"saved_tokens":    totalSaved,
			"files":           results,
		})
	} else {
		for _, r := range results {
			if r.Status == "ok" {
				fmt.Fprintf(stdout, "[OK] %s -> %s (%d->%d tok, %+d)\n", r.Input, r.Output, r.OriginalTokens, r.CompiledTokens, -r.SavedTokens)
			} else {
				fmt.Fprintf(stderr, "[FAIL] %s: %s\n", r.Input, r.Error)
			}
		}
		if !quiet {
			fmt.Fprintf(stderr, "\n--- 批量完成: 成功 %d/%d | Token %d→%d (净省 %d) ---\n",
				succeeded, len(matches), totalOrigTok, totalCompTok, totalSaved)
		}
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// renderUnifiedLineDiff 面向 CLI stderr 生成紧凑可读的行级 diff 摘要，保留 stdout 纯净输出。
func renderUnifiedLineDiff(orig, comp string, stats CompileResp) string {
	const maxDiffLines = 200
	a := strings.Split(strings.ReplaceAll(orig, "\r\n", "\n"), "\n")
	b := strings.Split(strings.ReplaceAll(comp, "\r\n", "\n"), "\n")

	var buf bytes.Buffer
	pct := 0.0
	if stats.Stats.OriginalTokens > 0 {
		pct = float64(stats.Stats.OriginalTokens-stats.Stats.CompiledTokens) * 100.0 / float64(stats.Stats.OriginalTokens)
	}
	fmt.Fprintf(&buf, "--- original (%d tokens, %d lines)\n", stats.Stats.OriginalTokens, len(a))
	fmt.Fprintf(&buf, "+++ compiled (%d tokens, %d lines, -%.1f%%)\n", stats.Stats.CompiledTokens, len(b), pct)

	if len(a) > maxDiffLines || len(b) > maxDiffLines {
		limit := maxDiffLines / 2
		for i := 0; i < len(a) && i < limit; i++ {
			fmt.Fprintf(&buf, "- %s\n", a[i])
		}
		if len(a) > limit {
			fmt.Fprintf(&buf, "... (%d more original lines)\n", len(a)-limit)
		}
		for i := 0; i < len(b) && i < limit; i++ {
			fmt.Fprintf(&buf, "+ %s\n", b[i])
		}
		if len(b) > limit {
			fmt.Fprintf(&buf, "... (%d more compiled lines)\n", len(b)-limit)
		}
		return buf.String()
	}

	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	for i, j := 0, 0; i < m || j < n; {
		if i < m && j < n && a[i] == b[j] {
			fmt.Fprintf(&buf, "  %s\n", a[i])
			i++
			j++
		} else if j < n && (i == m || dp[i][j+1] >= dp[i+1][j]) {
			fmt.Fprintf(&buf, "+ %s\n", b[j])
			j++
		} else {
			fmt.Fprintf(&buf, "- %s\n", a[i])
			i++
		}
	}
	return buf.String()
}

func renderCLICompletion(shell string) (string, error) {
	subcommands := []struct {
		name string
		desc string
	}{
		{"init", "Interactive or --yes setup wizard for upstreams, preset, and compiler"},
		{"serve", "Start local transparent proxy and Web console"},
		{"status", "Show running proxy status, metrics, ROI, and update notice"},
		{"upgrade", "Self-update Babel binary to the latest release"},
		{"update", "Alias for upgrade"},
		{"install", "Wire Babel proxy or MCP server into coding agents"},
		{"uninstall", "Restore original coding agent configs and optionally remove Babel"},
		{"daemon", "List or stop running local Babel proxy daemons"},
		{"config", "Inspect or modify config, profiles, and domains"},
		{"cache", "Inspect or clear compile and validation caches"},
		{"wrap", "Launch interactive CLI behind Babel transparent proxy"},
		{"doctor", "Run read-only diagnostics on config, credentials, caches, and proxy"},
		{"analyze", "Inspect token composition, lossless headroom, strategy, and domain suggestions with zero LLM cost"},
		{"service", "Generate or install user-level background proxy service"},
		{"mcp", "Run stdio JSON-RPC 2.0 MCP server"},
		{"version", "Print version, commit, and build platform"},
		{"help", "Show help for Babel or a specific subcommand"},
		{"completion", "Generate shell completion script (bash, zsh, fish, powershell)"},
	}
	globalFlags := []string{
		"--color", "--no-color", "--lang", "--config", "--update", "--version", "--help",
	}
	legacyFlags := []string{
		"-version", "-serve", "-lan", "-app", "-profile", "-domains", "-list-domains",
		"-list-profiles", "-clear-cache", "-proxy-status", "-v", "-gate", "-no-cache",
		"-q", "-f", "-o", "-glob", "-out-dir", "-diff", "-api-key", "-base-url", "-model",
		"-strategy", "-parallel-chunks", "-disable-thinking", "-reasoning-effort",
		"-token-encoding", "-encoding", "-validation-mode", "-reader-profile", "-audit-profile",
		"-fallback-profile", "-upstream-url", "-upstream-openai", "-upstream-anthropic",
		"-upstream-gemini", "-dry-run", "-compile-budget", "-timeout", "-async-warmup", "-local-fast",
		"-skip-cache-control", "-compress-developer", "-compress-tool-results",
		"-proxy-domains", "-tool-result-keep",
		"-compiler-input-price", "-compiler-output-price", "-consumer-input-price",
		"-cache-read-discount", "-json", "-probe",
		"-validate-candidate", "-save-config", "-completion",
		"-os", "-bin", "-home",
	}
	allFlags := append(append([]string(nil), globalFlags...), legacyFlags...)
	flagList := strings.Join(allFlags, " ")
	cmdNames := make([]string, len(subcommands))
	for i, c := range subcommands {
		cmdNames[i] = c.name
	}
	cmdList := strings.Join(cmdNames, " ")

	subArgs := map[string]string{
		"completion": "bash zsh fish powershell",
		"config":     "show path set profiles domains",
		"cache":      "stats clear",
		"daemon":     "list stop",
		"daemons":    "list stop",
		"service":    "print install uninstall",
		"help":       cmdList,
		"serve":      "--addr --lan --open --app --dry-run --passthrough --profile --preset --quiet",
		"init":       "--yes --preset --serve --upstream-anthropic --upstream-openai --upstream-gemini --compiler-url --compiler-model --compiler-key --skip-probe --json",
		"install":    "--target --mcp --proxy-only --yes --print-config --refresh --serve --json",
		"uninstall":  "--target --yes --keep-cli --json",
		"upgrade":    "--check --force --no-refresh --json",
		"update":     "--check --force --no-refresh --json",
		"status":     "-serve --json",
		"doctor":     "-profile -serve -probe -json",
		"analyze":    "-f -glob -encoding -json",
		"mcp":        "-profile -strategy --stdio",
		"version":    "--json",
	}

	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash":
		return fmt.Sprintf(`# bash completion for babel
_babel_complete() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  local prev="${COMP_WORDS[COMP_CWORD-1]}"
  local cmd=""
  local i=1
  while [[ $i -lt $COMP_CWORD ]]; do
    case "${COMP_WORDS[$i]}" in
      --lang|--config)
        ((i+=2))
        continue
        ;;
      --color|--no-color|--update)
        ((i++))
        continue
        ;;
      -*)
        break
        ;;
      *)
        cmd="${COMP_WORDS[$i]}"
        break
        ;;
    esac
  done
  case "$prev" in
    --lang)
      COMPREPLY=( $(compgen -W "zh en" -- "$cur") )
      return
      ;;
    --config)
      COMPREPLY=( $(compgen -f -- "$cur") )
      return
      ;;
  esac
  if [[ -z "$cmd" ]]; then
    if [[ "$cur" == -* ]]; then
      COMPREPLY=( $(compgen -W "%s" -- "$cur") )
    else
      COMPREPLY=( $(compgen -W "%s %s" -- "$cur") )
    fi
    return
  fi
  case "$cmd" in
    completion) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    config) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    cache) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    daemon|daemons) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    service) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    help) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    serve) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    init) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    install) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    uninstall) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    upgrade|update) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    status) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    doctor) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    analyze) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    mcp) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
    version) COMPREPLY=( $(compgen -W "%s" -- "$cur") ); return ;;
  esac
  if [[ "$cur" == -* ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "$cur") )
    return
  fi
  COMPREPLY=( $(compgen -f -- "$cur") )
}
complete -F _babel_complete babel babel.exe
`, flagList, cmdList, flagList,
			subArgs["completion"], subArgs["config"], subArgs["cache"], subArgs["daemon"],
			subArgs["service"], subArgs["help"], subArgs["serve"], subArgs["init"],
			subArgs["install"], subArgs["uninstall"], subArgs["upgrade"], subArgs["status"],
			subArgs["doctor"], subArgs["analyze"], subArgs["mcp"], subArgs["version"],
			flagList), nil
	case "zsh":
		zshCmds := make([]string, len(subcommands))
		for i, c := range subcommands {
			zshCmds[i] = fmt.Sprintf("'%s:%s'", c.name, c.desc)
		}
		return fmt.Sprintf(`#compdef babel
_babel() {
  local -a cmds flags
  cmds=(%s)
  flags=(%s)
  if (( CURRENT == 2 )); then
    _describe 'subcommand' cmds
    _values 'flags' $flags
    return
  fi
  case "$words[2]" in
    completion) _values 'shell' bash zsh fish powershell; return ;;
    config) _values 'action' show path set profiles domains; return ;;
    cache) _values 'action' stats clear; return ;;
    daemon|daemons) _values 'action' list stop; return ;;
    service) _values 'action' print install uninstall; return ;;
    help) _describe 'subcommand' cmds; return ;;
    serve) _values 'flags' %s; return ;;
    init) _values 'flags' %s; return ;;
    install) _values 'flags' %s; return ;;
    uninstall) _values 'flags' %s; return ;;
    upgrade|update) _values 'flags' %s; return ;;
    status) _values 'flags' %s; return ;;
    doctor) _values 'flags' %s; return ;;
    analyze) _values 'flags' %s; return ;;
    mcp) _values 'flags' %s; return ;;
    version) _values 'flags' %s; return ;;
  esac
  _values 'flags' $flags
  _files
}
compdef _babel babel
`, strings.Join(zshCmds, " "), flagList,
			subArgs["serve"], subArgs["init"], subArgs["install"], subArgs["uninstall"],
			subArgs["upgrade"], subArgs["status"], subArgs["doctor"], subArgs["analyze"],
			subArgs["mcp"], subArgs["version"]), nil
	case "fish":
		var b strings.Builder
		b.WriteString("# fish completion for babel\n")
		for _, c := range subcommands {
			fmt.Fprintf(&b, "complete -c babel -n '__fish_use_subcommand' -a %s -d '%s'\n", c.name, c.desc)
		}
		for _, sub := range []string{"completion", "config", "cache", "daemon", "service", "help"} {
			fmt.Fprintf(&b, "complete -c babel -n '__fish_seen_subcommand_from %s' -a '%s'\n", sub, subArgs[sub])
		}
		for _, f := range allFlags {
			if strings.HasPrefix(f, "--") {
				fmt.Fprintf(&b, "complete -c babel -l %s\n", strings.TrimPrefix(f, "--"))
				continue
			}
			name := strings.TrimPrefix(f, "-")
			if len(name) == 1 {
				fmt.Fprintf(&b, "complete -c babel -s %s\n", name)
			} else {
				fmt.Fprintf(&b, "complete -c babel -o %s\n", name)
			}
		}
		return b.String(), nil
	case "powershell", "pwsh":
		quotedCmds := make([]string, len(cmdNames))
		for i, c := range cmdNames {
			quotedCmds[i] = "'" + c + "'"
		}
		quotedFlags := make([]string, len(allFlags))
		for i, f := range allFlags {
			quotedFlags[i] = "'" + f + "'"
		}
		return fmt.Sprintf(`# PowerShell completion for babel
Register-ArgumentCompleter -Native -CommandName @('babel', 'babel.exe') -ScriptBlock {
  param($wordToComplete, $commandAst, $cursorPosition)
  $tokens = @($commandAst.CommandElements | ForEach-Object { $_.Extent.Text })
  $subMap = @{
    'completion' = @('bash', 'zsh', 'fish', 'powershell')
    'config'     = @('show', 'path', 'set', 'profiles', 'domains')
    'cache'      = @('stats', 'clear')
    'daemon'     = @('list', 'stop')
    'daemons'    = @('list', 'stop')
    'service'    = @('print', 'install', 'uninstall')
    'serve'      = @('--addr', '--lan', '--open', '--app', '--dry-run', '--passthrough', '--profile', '--preset', '--quiet')
    'init'       = @('--yes', '--preset', '--serve', '--upstream-anthropic', '--upstream-openai', '--upstream-gemini', '--compiler-url', '--compiler-model', '--compiler-key', '--skip-probe', '--json')
    'install'    = @('--target', '--mcp', '--proxy-only', '--yes', '--print-config', '--refresh', '--serve', '--json')
    'uninstall'  = @('--target', '--yes', '--keep-cli', '--json')
    'upgrade'    = @('--check', '--force', '--no-refresh', '--json')
    'update'     = @('--check', '--force', '--no-refresh', '--json')
    'status'     = @('-serve', '--json')
    'doctor'     = @('-profile', '-serve', '-probe', '-json')
    'analyze'    = @('-f', '-glob', '-encoding', '-json')
    'mcp'        = @('-profile', '-strategy', '--stdio')
    'version'    = @('--json')
  }
  $candidates = @(%s, %s)
  if ($tokens.Count -ge 2 -and $subMap.ContainsKey($tokens[1])) {
    $candidates = $subMap[$tokens[1]] + @(%s)
  }
  $candidates | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
  }
}
`, strings.Join(quotedCmds, ", "), strings.Join(quotedFlags, ", "), strings.Join(quotedFlags, ", ")), nil
	default:
		return "", fmt.Errorf(cliText(
			"不支持的 shell 类型 %q；请使用 bash、zsh、fish 或 powershell",
			"unsupported shell %q; expected bash, zsh, fish, or powershell",
		), shell)
	}
}
