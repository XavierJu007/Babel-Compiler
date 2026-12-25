package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const starterBabelRulesJSON = `{
  "schema_version": "babel-rules-v1",
  "preserve_paths": [
    "docs/legal/**",
    "migrations/*.sql"
  ],
  "rules": [
    {
      "name": "preserve-specs",
      "match_path": "specs/**",
      "action": "preserve"
    },
    {
      "name": "skeleton-generated",
      "match_path": "**/generated/**",
      "action": "skeleton"
    },
    {
      "name": "aggressive-ci",
      "match_tool": "bash*",
      "action": "aggressive"
    }
  ]
}
`

const starterBabelIgnore = `# Babel project ignore rules (.babelignore)
# Matching paths are ALWAYS preserved verbatim (highest priority, never compressed).
# Syntax:
#   - One glob pattern per line; blank lines and lines starting with # are ignored.
#   - Supports *, **, ?, and leading / (workspace-root anchored).
#   - Patterns without / match the file basename at any depth (e.g. *.pem, LICENSE*).

# Secrets, keys, legal documents, and immutable migrations
.env
.env.*
*.pem
*.key
LICENSE*
docs/legal/**
`

type cliRulesInitResult struct {
	OK           bool     `json:"ok"`
	WorkspaceDir string   `json:"workspace_dir"`
	Created      []string `json:"created"`
	Overwritten  []string `json:"overwritten"`
}

type cliRulesTestResult struct {
	WorkspaceDir   string `json:"workspace_dir"`
	Path           string `json:"path,omitempty"`
	NormalizedPath string `json:"normalized_path,omitempty"`
	Tool           string `json:"tool,omitempty"`
	Role           string `json:"role,omitempty"`
	Matched        bool   `json:"matched"`
	Action         string `json:"action"`
	RuleName       string `json:"rule_name,omitempty"`
	Error          string `json:"error,omitempty"`
}

// runCLIRules implements `babel rules <show|init|test>` with injectable stdout/stderr
// streams for main.go and unit tests.
func runCLIRules(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runCLIRulesShow(nil, stdout, stderr)
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printRulesUsage(stdout)
		return 0
	case "show", "ls", "list", "status":
		return runCLIRulesShow(args[1:], stdout, stderr)
	case "init":
		return runCLIRulesInit(args[1:], stdout, stderr)
	case "test", "eval", "check":
		return runCLIRulesTest(args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCLIRulesShow(args, stdout, stderr)
		}
		fmt.Fprintf(stderr, "[Error] %s: %q (%s: show | init | test)\n",
			cliText("未知 rules 子命令", "unknown rules subcommand"),
			args[0],
			cliText("可用动作", "available"),
		)
		return 2
	}
}

func printRulesUsage(w io.Writer) {
	fmt.Fprintln(w, cliText(
		`用法: babel rules <show|init|test> [选项]

管理与测试工作区项目级压缩规则（.babelrules.json 与 .babelignore）。

子命令:
  show [--dir <path>] [--json]
      查看当前工作区（或 --dir 指定目录）已加载的 .babelrules.json 与 .babelignore 规则。

  init [--dir <path>] [--force] [--json]
      在当前工作区（或 --dir 指定目录）原子生成带注释的 .babelrules.json 与 .babelignore 模板。
      默认拒绝覆盖已存在文件（需显式 --force），且始终拒绝符号链接。

  test [--path <file>] [--tool <name>] [--role <role>] [--dir <path>] [--json]
      模拟匹配给定文件路径、工具名称或消息角色，输出命中规则与生效动作
      （preserve / skip_distill / skeleton / aggressive / default）。`,
		`Usage: babel rules <show|init|test> [options]

Inspect, initialize, and test workspace project-level compression rules (.babelrules.json & .babelignore).

Subcommands:
  show [--dir <path>] [--json]
      Show loaded .babelrules.json and .babelignore patterns and rules for the workspace (or --dir).

  init [--dir <path>] [--force] [--json]
      Atomically create starter .babelrules.json and .babelignore files in the workspace (or --dir).
      Refuses to overwrite existing files unless --force is set, and always refuses symlinks.

  test [--path <file>] [--tool <name>] [--role <role>] [--dir <path>] [--json]
      Evaluate which project rule matches the given path, tool, and/or role and print the effective action
      (preserve | skip_distill | skeleton | aggressive | default).`,
	))
}

func runCLIRulesShow(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"dir": true,
	})
	fs := flag.NewFlagSet("rules show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	dirFlag := fs.String("dir", "", "workspace directory override")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printRulesUsage(stdout)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		msg := fmt.Sprintf("%s: %v", cliText("babel rules show 不接受位置参数", "babel rules show accepts no positional arguments"), fs.Args())
		return writeCLIRulesUsageError(stderr, stdout, *jsonOut, msg)
	}

	snap, err := loadProjectRulesFromDir(*dirFlag)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s",
			cliText("无法读取工作区目录", "failed to inspect workspace directory"),
			sanitizeProjectRulesError(err.Error(), ""),
		))
	}
	st := cloneProjectRulesStatus(snap.status)
	if *jsonOut {
		_ = writeCLIJSON(stdout, st)
		if st.Error != "" {
			return 1
		}
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	ui.Intro(fmt.Sprintf("%s [%s]", cliText("项目级压缩规则", "Project Compression Rules"), sanitizeCLIRulesDisplayCell(st.WorkspaceDir)))
	rulesState := cliText("未找到", "not found")
	if st.RulesLoaded {
		rulesState = fmt.Sprintf("%s (%s)", cliText("已加载", "loaded"), sanitizeCLIRulesDisplayCell(st.RulesFile))
	}
	ignoreState := cliText("未找到", "not found")
	if st.IgnoreLoaded {
		ignoreState = fmt.Sprintf("%s (%s)", cliText("已加载", "loaded"), sanitizeCLIRulesDisplayCell(st.IgnoreFile))
	}
	ui.Info(fmt.Sprintf(".babelrules.json: %s", rulesState))
	ui.Info(fmt.Sprintf(".babelignore:     %s", ignoreState))

	if st.Error != "" {
		ui.StepWarn(fmt.Sprintf("%s: %s", cliText("规则加载错误（已安全降级为无操作）", "Rule load error (safely fell back to no-op)"), sanitizeCLIRulesDisplayCell(st.Error)))
	}

	if len(st.IgnorePatterns) > 0 {
		ui.Info(fmt.Sprintf("%s (%d): %s",
			cliText(".babelignore 原文保留模式", ".babelignore preserve patterns"),
			len(st.IgnorePatterns),
			strings.Join(sanitizeCLIRulesDisplaySlice(st.IgnorePatterns), ", "),
		))
	}
	if len(st.PreservePaths) > 0 {
		ui.Info(fmt.Sprintf("%s (%d): %s",
			cliText("preserve_paths 原文保留模式", "preserve_paths patterns"),
			len(st.PreservePaths),
			strings.Join(sanitizeCLIRulesDisplaySlice(st.PreservePaths), ", "),
		))
	}
	if len(st.Rules) > 0 {
		ui.Info(fmt.Sprintf("%s (%d):", cliText("声明规则（按声明顺序匹配）", "Declared rules (first match wins)"), len(st.Rules)))
		for i, r := range st.Rules {
			var scope []string
			if r.MatchPath != "" {
				scope = append(scope, "path="+sanitizeCLIRulesDisplayCell(r.MatchPath))
			}
			if r.MatchTool != "" {
				scope = append(scope, "tool="+sanitizeCLIRulesDisplayCell(r.MatchTool))
			}
			if r.MatchRole != "" {
				scope = append(scope, "role="+sanitizeCLIRulesDisplayCell(r.MatchRole))
			}
			fmt.Fprintf(stdout, "  %2d. %-24s | action=%-12s | %s\n",
				i+1,
				sanitizeCLIRulesDisplayCell(r.Name),
				sanitizeCLIRulesDisplayCell(r.Action),
				strings.Join(scope, " & "))
		}
	}

	if !st.RulesLoaded && !st.IgnoreLoaded && st.Error == "" {
		ui.Info(cliText(
			"当前工作区未配置项目级压缩规则。运行 `babel rules init` 快速生成 .babelrules.json 与 .babelignore 模板。",
			"No project rules found in workspace. Run `babel rules init` to generate starter .babelrules.json and .babelignore files.",
		))
	}

	if st.Error != "" {
		return 1
	}
	return 0
}

func runCLIRulesInit(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"dir": true,
	})
	fs := flag.NewFlagSet("rules init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	dirFlag := fs.String("dir", "", "target workspace directory")
	forceFlag := fs.Bool("force", false, "overwrite existing regular rule files")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printRulesUsage(stdout)
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		msg := fmt.Sprintf("%s: %v", cliText("babel rules init 不接受位置参数", "babel rules init accepts no positional arguments"), fs.Args())
		return writeCLIRulesUsageError(stderr, stdout, *jsonOut, msg)
	}

	targetDir, err := resolveCLIRulesInitDir(*dirFlag)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, err.Error())
	}

	type initTarget struct {
		name    string
		path    string
		content []byte
		existed bool
	}
	targets := []initTarget{
		{
			name:    projectRulesFileName,
			path:    filepath.Join(targetDir, projectRulesFileName),
			content: []byte(starterBabelRulesJSON),
		},
		{
			name:    projectIgnoreFileName,
			path:    filepath.Join(targetDir, projectIgnoreFileName),
			content: []byte(starterBabelIgnore),
		},
	}

	// Pre-flight check all targets BEFORE writing anything so refused overwrites
	// or symlinks never leave half-initialized files behind.
	var existingNames []string
	for i := range targets {
		info, statErr := os.Lstat(targets[i].path)
		if statErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("安全策略拒绝写入符号链接: %s", "refusing to write symlink: %s"),
					targets[i].name,
				))
			}
			if !info.Mode().IsRegular() {
				return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
					cliText("安全策略拒绝覆盖非常规文件: %s", "refusing to overwrite non-regular file: %s"),
					targets[i].name,
				))
			}
			targets[i].existed = true
			if !*forceFlag {
				existingNames = append(existingNames, targets[i].name)
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s",
				cliText("检查目标文件失败", "failed to inspect target file"),
				sanitizeProjectRulesError(unwrapProjectRulesOSErr(statErr).Error(), targetDir),
			))
		}
	}
	if len(existingNames) > 0 {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(
			cliText("目标文件已存在，拒绝覆盖: %s（如需覆盖请显式添加 --force）", "refusing to overwrite existing file(s): %s (pass --force to overwrite)"),
			strings.Join(existingNames, ", "),
		))
	}

	created := make([]string, 0, len(targets))
	overwritten := make([]string, 0, len(targets))
	for _, t := range targets {
		if err := writeCLIRulesFileAtomic(t.path, t.name, t.content, 0644); err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s %s: %s",
				cliText("原子写入失败", "atomic write failed for"),
				t.name,
				sanitizeProjectRulesError(err.Error(), targetDir),
			))
		}
		if t.existed {
			overwritten = append(overwritten, t.name)
		} else {
			created = append(created, t.name)
		}
	}

	resetProjectRulesCache()

	displayDir := redactProjectRulesPathForDisplay(targetDir)
	if *jsonOut {
		_ = writeCLIJSON(stdout, cliRulesInitResult{
			OK:           true,
			WorkspaceDir: displayDir,
			Created:      created,
			Overwritten:  overwritten,
		})
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	if len(created) > 0 {
		ui.StepDone(fmt.Sprintf(
			cliText("已在 %s 生成项目规则模板: %s", "Initialized project rules in %s: %s"),
			displayDir, strings.Join(created, ", "),
		))
	}
	if len(overwritten) > 0 {
		ui.StepDone(fmt.Sprintf(
			cliText("已在 %s 覆盖更新项目规则模板: %s", "Overwrote project rules in %s: %s"),
			displayDir, strings.Join(overwritten, ", "),
		))
	}
	ui.Info(cliText(
		"可运行 `babel rules show` 查看加载状态，或 `babel rules test --path <file>` 验证匹配效果。",
		"Run `babel rules show` to inspect loaded rules or `babel rules test --path <file>` to verify matching.",
	))
	return 0
}

func resolveCLIRulesInitDir(dirFlag string) (string, error) {
	raw := strings.TrimSpace(dirFlag)
	if raw == "" {
		wsDir, err := resolveProjectRulesWorkspaceDir(strings.TrimSpace(os.Getenv("BABEL_RULES_DIR")))
		if err != nil {
			return "", fmt.Errorf("%s: %s", cliText("无法解析工作区目录", "failed to resolve workspace directory"), sanitizeProjectRulesError(err.Error(), ""))
		}
		raw = wsDir
	} else {
		abs, err := filepath.Abs(raw)
		if err != nil {
			return "", fmt.Errorf("%s: %s", cliText("无法解析目标目录", "failed to resolve target directory"), sanitizeProjectRulesError(err.Error(), ""))
		}
		raw = filepath.Clean(abs)
	}

	displayDir := redactProjectRulesPathForDisplay(raw)
	if err := verifyNoSymlinkAncestors(raw, displayDir); err != nil {
		return "", fmt.Errorf("%s", sanitizeProjectRulesError(err.Error(), raw))
	}

	linfo, err := os.Lstat(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %s", cliText("目标目录不可用", "target directory unavailable"), sanitizeProjectRulesError(unwrapProjectRulesOSErr(err).Error(), raw))
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s", cliText("安全策略拒绝在符号链接目录中初始化规则文件", "refusing to initialize rules inside a symlinked directory"))
	}
	if !linfo.IsDir() {
		return "", fmt.Errorf("%s", cliText("目标路径不是目录", "target path is not a directory"))
	}
	return raw, nil
}

// writeCLIRulesFileAtomic writes a rules file atomically while checking ancestor
// directories and re-Lstat'ing the target right before os.Rename to reject symlinks
// and special files without touching shared install helpers.
func writeCLIRulesFileAtomic(targetPath, displayName string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0644
	}
	dir := filepath.Dir(targetPath)
	if err := verifyNoSymlinkAncestors(dir, redactProjectRulesPathForDisplay(dir)); err != nil {
		return err
	}
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %s", cliText("安全策略拒绝写入符号链接", "refusing to write symlink"), displayName)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: %s", cliText("安全策略拒绝覆盖非常规文件", "refusing to overwrite non-regular file"), displayName)
		}
		perm = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	f, err := os.CreateTemp(dir, ".babel-rules-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	// Re-verify ancestor dirs and target Lstat right before rename to narrow TOCTOU window.
	if err := verifyNoSymlinkAncestors(dir, redactProjectRulesPathForDisplay(dir)); err != nil {
		return err
	}
	if err := verifyReportTargetNotSymlinkOrSpecial(targetPath, displayName); err != nil {
		return err
	}
	return os.Rename(tmp, targetPath)
}

func runCLIRulesTest(args []string, stdout, stderr io.Writer) int {
	reordered := reorderFlagsBeforePositionals(args, map[string]bool{
		"path": true,
		"tool": true,
		"role": true,
		"dir":  true,
	})
	fs := flag.NewFlagSet("rules test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	pathFlag := fs.String("path", "", "file path to test")
	toolFlag := fs.String("tool", "", "tool name to test")
	roleFlag := fs.String("role", "", "message role to test")
	dirFlag := fs.String("dir", "", "workspace directory override")
	jsonOut := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printRulesUsage(stdout)
			return 0
		}
		return 2
	}

	filePath := strings.TrimSpace(*pathFlag)
	toolName := strings.TrimSpace(*toolFlag)
	roleName := strings.TrimSpace(*roleFlag)
	if fs.NArg() > 0 {
		if filePath == "" && fs.NArg() == 1 {
			filePath = strings.TrimSpace(fs.Arg(0))
		} else {
			msg := fmt.Sprintf("%s: %v", cliText("babel rules test 包含多余位置参数", "babel rules test received unexpected positional arguments"), fs.Args())
			return writeCLIRulesUsageError(stderr, stdout, *jsonOut, msg)
		}
	}
	if filePath == "" && toolName == "" && roleName == "" {
		return writeCLIRulesUsageError(stderr, stdout, *jsonOut, cliText(
			"用法: babel rules test [--path <file>] [--tool <name>] [--role <role>] [--dir <path>] [--json]",
			"Usage: babel rules test [--path <file>] [--tool <name>] [--role <role>] [--dir <path>] [--json]",
		))
	}
	if containsControlChars(filePath) || containsControlChars(toolName) || containsControlChars(roleName) {
		return writeCLIRulesUsageError(stderr, stdout, *jsonOut, cliText(
			"测试参数包含非法控制字符",
			"test arguments contain illegal control characters",
		))
	}

	snap, err := loadProjectRulesFromDir(*dirFlag)
	if err != nil {
		return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf("%s: %s",
			cliText("无法读取工作区目录", "failed to inspect workspace directory"),
			sanitizeProjectRulesError(err.Error(), ""),
		))
	}

	action, ruleName, matched := snap.evaluate(filePath, toolName, roleName)
	effectiveAction := action
	if !matched {
		effectiveAction = "default"
	}

	normPathDisplay := ""
	if filePath != "" {
		norm := snap.normalizePath(filePath)
		if norm.valid {
			if norm.outsideWorkspace {
				normPathDisplay = redactProjectRulesPathForDisplay(norm.slashPath)
			} else {
				normPathDisplay = norm.slashPath
			}
		}
	}

	res := cliRulesTestResult{
		WorkspaceDir:   snap.status.WorkspaceDir,
		Path:           redactProjectRulesInputPathForDisplay(filePath, snap),
		NormalizedPath: normPathDisplay,
		Tool:           toolName,
		Role:           roleName,
		Matched:        matched,
		Action:         effectiveAction,
		RuleName:       ruleName,
		Error:          snap.status.Error,
	}

	if *jsonOut {
		_ = writeCLIJSON(stdout, res)
		if snap.status.Error != "" {
			return 1
		}
		return 0
	}

	ui := newCLIUI(stdout, stderr)
	if snap.status.Error != "" {
		ui.StepWarn(fmt.Sprintf("%s: %s", cliText("规则加载错误", "Rule load error"), snap.status.Error))
	}
	if matched {
		ui.StepDone(fmt.Sprintf(
			cliText("命中规则: %s -> 生效动作: %s", "Matched rule: %s -> effective action: %s"),
			ruleName, effectiveAction,
		))
	} else {
		ui.Info(fmt.Sprintf(
			cliText("未命中项目规则 -> 生效动作: %s", "No project rule matched -> effective action: %s"),
			effectiveAction,
		))
	}
	if normPathDisplay != "" {
		ui.Info(fmt.Sprintf("%s: %s", cliText("归一化路径", "Normalized path"), normPathDisplay))
	}
	if toolName != "" {
		ui.Info(fmt.Sprintf("%s: %s", cliText("工具名称", "Tool"), toolName))
	}
	if roleName != "" {
		ui.Info(fmt.Sprintf("%s: %s", cliText("消息角色", "Role"), roleName))
	}

	if snap.status.Error != "" {
		return 1
	}
	return 0
}

func redactProjectRulesInputPathForDisplay(raw string, snap *projectRulesSnapshot) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	norm := snap.normalizePath(trimmed)
	if norm.valid && !norm.outsideWorkspace {
		return norm.slashPath
	}
	return redactProjectRulesPathForDisplay(trimmed)
}

func sanitizeCLIRulesDisplayCell(s string) string {
	needsClean := false
	for _, r := range s {
		if isUnsafeCLIRulesDisplayRune(r) {
			needsClean = true
			break
		}
	}
	if !needsClean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029' {
			b.WriteByte(' ')
			continue
		}
		if isUnsafeCLIRulesDisplayRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeCLIRulesDisplaySlice(items []string) []string {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = sanitizeCLIRulesDisplayCell(s)
	}
	return out
}

func isUnsafeCLIRulesDisplayRune(r rune) bool {
	if unicode.IsControl(r) {
		return true
	}
	switch {
	case r == '\u200e' || r == '\u200f':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	case r == '\u2028' || r == '\u2029':
		return true
	default:
		return false
	}
}

func writeCLIRulesUsageError(stderr, stdout io.Writer, jsonOut bool, msg string) int {
	if jsonOut {
		_ = writeCLIJSON(stdout, map[string]any{"error": msg})
		return 2
	}
	fmt.Fprintf(stderr, "[Error] %s\n", msg)
	return 2
}
