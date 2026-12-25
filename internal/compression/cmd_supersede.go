package compression

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

const (
	// Strict read-only diagnostic command kinds eligible for cross-turn supersession.
	CmdKindTest      = "test"
	CmdKindGitStatus = "git_status"
	CmdKindGitDiff   = "git_diff"
	CmdKindSearch    = "search"
	CmdKindLint      = "lint"
	CmdKindDirList   = "dir_list"

	// MinCmdSupersedeBytes is the minimum raw byte length of an older command output
	// before it is eligible to be collapsed into a 1-line superseded stub.
	MinCmdSupersedeBytes = 240
	// MinCmdSupersedeSavingsBytes is the minimum byte reduction required to adopt a fold.
	MinCmdSupersedeSavingsBytes = 100
	// MinCmdSupersedeSavingsPct is the minimum percentage byte reduction required (30%).
	MinCmdSupersedeSavingsPct = 30

	maxCmdSupersedeRawLen      = 1024
	maxCmdSupersedeDisplayLen  = 120
	maxCmdSupersedeSummaryLen  = 160
	maxCmdSupersedeAnchors     = 3
	maxCmdSupersedeScanBytes   = 2 * 1024 * 1024
	maxCmdSupersedeAnchorRunes = 64
)

// CommandTarget identifies a strictly read-only diagnostic command or search tool
// invocation whose older output can safely be superseded by a newer identical run.
type CommandTarget struct {
	Kind          string // "test", "git_status", "git_diff", "search", "lint", "dir_list"
	Key           string // canonical normalized key for exact cross-turn matching
	RawCmd        string // sanitized compact display command for outcome stub
	Root          string // canonical normalized root (with cwd) for dir_list / plain repo scope for git_diff
	RootDisp      string // concise display root label for dir_list stubs
	Recursive     bool   // true for recursive directory listings (tree, find, ls -R, rg --files, fd)
	Truncated     bool   // true if output was piped through | head or | tail
	MaxDepth      int    // optional depth limit for dir_list (0 = unlimited for recursive, 1 = flat)
	TypeFilter    string // optional entry filter for find/fd/rg/tree ("", "f", "d")
	IncludeHidden bool   // true if dir_list includes hidden dotfiles (find, ls -a, tree -a, fd -H, rg --hidden)
	LongFormat    bool   // true if dir_list includes rich per-entry metadata (e.g. ls -l, find -ls)
	Staged        bool   // true for git diff --staged / --cached
}

// CommandTurn describes a single tool-result occurrence participating in cross-turn
// command/test/git/grep supersession.
type CommandTurn struct {
	Text            string
	Target          CommandTarget
	TurnIndex       int    // 1-based logical tool turn index
	SlotGroup       int    // distinct tool output slot group
	CallID          string // optional tool_call_id / tool_use_id
	ToolName        string // optional tool name
	Mutable         bool   // true iff outside cache_control prefix and outside keep_recent
	Epoch           int    // 0 if uncommitted / non-epoch; >=1 for committed epoch buckets
	Skip            bool   // true if already folded by whole-string / code-block / file-read-delta
	ProtectedAnchor bool   // true if already referenced as an anchor by an earlier lossless pass
}

// CommandSupersedeFold records a single superseded command-output fold.
type CommandSupersedeFold struct {
	TurnIdx       int
	AnchorTurnIdx int
	Target        CommandTarget
	Summary       string
	SavedBytes    int
	Rewritten     string
}

// CommandSupersedeResult captures rewritten command outputs and fold metadata.
type CommandSupersedeResult struct {
	Rewritten  map[int]string
	Folds      []CommandSupersedeFold
	FoldByTurn map[int]CommandSupersedeFold
}

type cmdSupersedeKey struct {
	kind string
	key  string
}

// ParseShellCommandTarget validates and classifies a shell command string against
// Babel's strict read-only diagnostic whitelist. Any shell mutation, chaining,
// redirection, or subshell operator (&&, ||, ;, |, >, <, $(, `) is REJECTED unless
// it is purely `2>&1` or a single trailing `| head` / `| tail` with numeric flags.
func ParseShellCommandTarget(rawCmd, cwd string) (CommandTarget, bool) {
	s := strings.TrimSpace(rawCmd)
	if s == "" || len(s) > maxCmdSupersedeRawLen {
		return CommandTarget{}, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' || s[i] == '\r' || s[i] == 0 {
			return CommandTarget{}, false
		}
	}

	tokens, pipeSuffix, ok := parseSafeShellTokens(s)
	if !ok || len(tokens) == 0 {
		return CommandTarget{}, false
	}
	return classifyWhitelistedCommandTokens(tokens, pipeSuffix, cwd)
}

// ParseShellCommandArgs validates and classifies an argv slice (e.g. OpenAI Responses
// `local_shell_call.action.command`), safely unwrapping single-command `sh/bash/zsh -c`
// or `-lc` wrappers and applying the exact same strict read-only whitelist.
func ParseShellCommandArgs(argv []string, cwd string) (CommandTarget, bool) {
	if len(argv) == 0 || len(argv) > 64 {
		return CommandTarget{}, false
	}
	totalLen := 0
	for _, a := range argv {
		totalLen += len(a) + 1
		if totalLen > maxCmdSupersedeRawLen {
			return CommandTarget{}, false
		}
		for i := 0; i < len(a); i++ {
			if a[i] == '\n' || a[i] == '\r' || a[i] == 0 {
				return CommandTarget{}, false
			}
		}
	}

	// Unwrap ["bash"|"sh"|"zsh", "-c"|"-lc", "<cmd>"] or ["/usr/bin/env", "bash", "-c"|"-lc", "<cmd>"].
	if len(argv) == 3 && isShellBinaryName(argv[0]) && (argv[1] == "-c" || argv[1] == "-lc") {
		return ParseShellCommandTarget(argv[2], cwd)
	}
	if len(argv) == 4 && path.Base(strings.ReplaceAll(argv[0], `\`, "/")) == "env" &&
		isShellBinaryName(argv[1]) && (argv[2] == "-c" || argv[2] == "-lc") {
		return ParseShellCommandTarget(argv[3], cwd)
	}
	if isShellBinaryName(argv[0]) {
		return CommandTarget{}, false
	}

	tokens := make([]string, 0, len(argv))
	for _, a := range argv {
		if a == "" {
			continue
		}
		tokens = append(tokens, a)
	}
	if len(tokens) == 0 {
		return CommandTarget{}, false
	}
	return classifyWhitelistedCommandTokens(tokens, "", cwd)
}

func isShellBinaryName(bin string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(bin), `\`, "/")))
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "cmd", "cmd.exe", "powershell", "pwsh":
		return true
	default:
		return false
	}
}

// parseSafeShellTokens splits a single-line shell command into tokens while strictly
// rejecting shell chaining, subshells, command substitution, redirections, and pipes,
// permitting ONLY standalone `2>&1` and a single trailing `| head` / `| tail`.
func parseSafeShellTokens(s string) (mainTokens []string, pipeSuffix string, ok bool) {
	var leftTokens []string
	var rightTokens []string
	sawPipe := false

	n := len(s)
	i := 0
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}

		// Handle unquoted shell operators explicitly.
		switch s[i] {
		case ';', '<', '`', '(', ')':
			return nil, "", false
		case '&':
			return nil, "", false
		case '>':
			return nil, "", false
		case '|':
			if i+1 < n && s[i+1] == '|' {
				return nil, "", false // || chaining forbidden
			}
			if sawPipe || len(leftTokens) == 0 {
				return nil, "", false // chained pipes or leading pipe forbidden
			}
			sawPipe = true
			i++
			continue
		case '$':
			if i+1 < n && (s[i+1] == '(' || s[i+1] == '{') {
				return nil, "", false
			}
		}

		// Check exact standalone `2>&1` redirection token.
		if !sawPipe && i+4 <= n && s[i:i+4] == "2>&1" && (i+4 == n || s[i+4] == ' ' || s[i+4] == '\t' || s[i+4] == '|') {
			i += 4
			continue
		}

		// Scan one shell word (may include single/double quoted segments).
		var tok strings.Builder
		tokQuoted := false
		for i < n {
			c := s[i]
			if c == ' ' || c == '\t' {
				break
			}
			if c == '\'' {
				tokQuoted = true
				i++
				closed := false
				for i < n {
					if s[i] == '\'' {
						i++
						closed = true
						break
					}
					tok.WriteByte(s[i])
					i++
				}
				if !closed {
					return nil, "", false
				}
				continue
			}
			if c == '"' {
				tokQuoted = true
				i++
				closed := false
				for i < n {
					ch := s[i]
					if ch == '\\' {
						if i+1 >= n {
							return nil, "", false
						}
						next := s[i+1]
						if next == '"' || next == '\\' || next == '$' || next == '`' {
							tok.WriteByte(next)
							i += 2
							continue
						}
						tok.WriteByte(ch)
						i++
						continue
					}
					if ch == '`' {
						return nil, "", false // backtick expansion inside double quotes
					}
					if ch == '$' && i+1 < n && (s[i+1] == '(' || s[i+1] == '{') {
						return nil, "", false // command/var substitution inside double quotes
					}
					if ch == '"' {
						i++
						closed = true
						break
					}
					tok.WriteByte(ch)
					i++
				}
				if !closed {
					return nil, "", false
				}
				continue
			}
			// Unquoted forbidden operators inside or adjacent to a word.
			switch c {
			case ';', '<', '>', '&', '`', '(', ')':
				return nil, "", false
			case '|':
				// Allow `2>&1|head` / `foo|head` boundary by terminating current word before single `|`.
				if i+1 < n && s[i+1] == '|' {
					return nil, "", false
				}
				goto endWord
			case '$':
				if i+1 < n && (s[i+1] == '(' || s[i+1] == '{') {
					return nil, "", false
				}
			case '\\':
				if i+1 >= n {
					return nil, "", false
				}
				tok.WriteByte(s[i+1])
				i += 2
				continue
			}
			tok.WriteByte(c)
			i++
		}
	endWord:
		word := tok.String()
		if !tokQuoted && word == "2>&1" && !sawPipe {
			continue
		}
		if sawPipe {
			rightTokens = append(rightTokens, word)
		} else {
			leftTokens = append(leftTokens, word)
		}
	}

	if len(leftTokens) == 0 {
		return nil, "", false
	}
	if sawPipe {
		normPipe, okPipe := normalizeSafeTrailingHeadTail(rightTokens)
		if !okPipe {
			return nil, "", false
		}
		return leftTokens, normPipe, true
	}
	return leftTokens, "", true
}

// normalizeSafeTrailingHeadTail validates that piped tokens are STRICTLY `head` or
// `tail` with optional numeric line/byte limit flags and ZERO file operands or extras.
func normalizeSafeTrailingHeadTail(tokens []string) (string, bool) {
	if len(tokens) == 0 {
		return "", false
	}
	cmd := path.Base(tokens[0])
	if cmd != "head" && cmd != "tail" {
		return "", false
	}
	if len(tokens) == 1 {
		return "|" + cmd + ":10", true
	}
	unit := "n"
	val := ""
	for i := 1; i < len(tokens); i++ {
		arg := tokens[i]
		switch {
		case arg == "-n" || arg == "-c" || arg == "--lines" || arg == "--bytes":
			if val != "" || i+1 >= len(tokens) {
				return "", false
			}
			if arg == "-c" || arg == "--bytes" {
				unit = "c"
			}
			i++
			if !isSafeHeadTailCount(tokens[i], cmd == "tail") {
				return "", false
			}
			val = tokens[i]
		case strings.HasPrefix(arg, "--lines="):
			if val != "" {
				return "", false
			}
			v := strings.TrimPrefix(arg, "--lines=")
			if !isSafeHeadTailCount(v, cmd == "tail") {
				return "", false
			}
			val = v
		case strings.HasPrefix(arg, "--bytes="):
			if val != "" {
				return "", false
			}
			v := strings.TrimPrefix(arg, "--bytes=")
			if !isSafeHeadTailCount(v, cmd == "tail") {
				return "", false
			}
			unit = "c"
			val = v
		case strings.HasPrefix(arg, "-n") && len(arg) > 2:
			if val != "" {
				return "", false
			}
			v := arg[2:]
			if !isSafeHeadTailCount(v, cmd == "tail") {
				return "", false
			}
			val = v
		case strings.HasPrefix(arg, "-c") && len(arg) > 2:
			if val != "" {
				return "", false
			}
			v := arg[2:]
			if !isSafeHeadTailCount(v, cmd == "tail") {
				return "", false
			}
			unit = "c"
			val = v
		case strings.HasPrefix(arg, "-") && len(arg) >= 2 && isAllASCIIDigits(arg[1:]):
			if val != "" {
				return "", false
			}
			val = arg[1:]
		default:
			return "", false
		}
	}
	if val == "" {
		val = "10"
	}
	if unit == "c" {
		return "|" + cmd + ":c" + val, true
	}
	return "|" + cmd + ":" + val, true
}

func isSafeHeadTailCount(s string, allowPlus bool) bool {
	if s == "" || len(s) > 8 {
		return false
	}
	if allowPlus && s[0] == '+' {
		s = s[1:]
	}
	return len(s) > 0 && isAllASCIIDigits(s)
}

func normalizeCmdCwd(cwd string) string {
	s := strings.TrimSpace(cwd)
	if s == "" || len(s) > 512 {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, "/")
	cleaned := path.Clean(s)
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func buildCommandTarget(kind string, tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	if kind == "" || len(tokens) == 0 {
		return CommandTarget{}, false
	}
	rawDisp := strings.Join(tokens, " ")
	if pipeSuffix != "" {
		rawDisp += " " + pipeSuffix
	}
	key := rawDisp
	if normCwd := normalizeCmdCwd(cwd); normCwd != "" {
		key = "cwd=" + normCwd + "\x00" + key
	}
	rawDisp = sanitizeCmdDisplay(rawDisp)
	return CommandTarget{
		Kind:   kind,
		Key:    key,
		RawCmd: rawDisp,
	}, true
}

func sanitizeCmdDisplay(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	b.Grow(min(len(s), maxCmdSupersedeDisplayLen*3))
	prevSpace := false
	runes := 0
	for _, r := range s {
		if r == '[' || r == ']' || r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if r == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		b.WriteRune(r)
		runes++
		if runes > maxCmdSupersedeDisplayLen {
			break
		}
	}
	return truncateUTF8Runes(strings.TrimSpace(b.String()), maxCmdSupersedeDisplayLen)
}

func classifyWhitelistedCommandTokens(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	if len(tokens) == 0 {
		return CommandTarget{}, false
	}
	// Reject leading env assignments (e.g. LD_PRELOAD=... or FOO=bar) to stay strict.
	if strings.Contains(tokens[0], "=") {
		return CommandTarget{}, false
	}
	bin := strings.ToLower(path.Base(strings.ReplaceAll(tokens[0], `\`, "/")))

	switch bin {
	case "go":
		if len(tokens) < 2 {
			return CommandTarget{}, false
		}
		switch tokens[1] {
		case "test":
			if !validateGoTestFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		case "vet":
			if !validateGoVetFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		default:
			return CommandTarget{}, false
		}

	case "pytest", "py.test":
		if !validatePytestFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)

	case "python", "python3":
		// Support `python -m pytest ...` / `python3 -m pytest ...` and `python -m ruff check ...`
		if len(tokens) >= 3 && tokens[1] == "-m" {
			switch tokens[2] {
			case "pytest":
				if !validatePytestFlags(tokens[3:]) {
					return CommandTarget{}, false
				}
				return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
			case "ruff":
				if len(tokens) >= 4 && tokens[3] == "check" && validateRuffCheckFlags(tokens[4:]) {
					return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
				}
			}
		}
		return CommandTarget{}, false

	case "vitest", "jest":
		if !validateJSTestFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)

	case "npm":
		if len(tokens) >= 2 && (tokens[1] == "test" || tokens[1] == "t") {
			if !validateJSTestFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false

	case "pnpm":
		if len(tokens) < 2 {
			return CommandTarget{}, false
		}
		switch tokens[1] {
		case "test":
			if !validateJSTestFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		case "vitest", "jest":
			if !validateJSTestFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		case "eslint":
			if !validateESLintFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		case "tsc":
			if !validateTSCNoEmitFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		case "biome":
			if len(tokens) >= 3 && tokens[2] == "check" && validateBiomeCheckFlags(tokens[3:]) {
				return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
			}
		}
		return CommandTarget{}, false

	case "npx":
		// Only allow npx running local whitelisted read-only test/lint tools without --yes install.
		if len(tokens) < 2 {
			return CommandTarget{}, false
		}
		sub := strings.ToLower(tokens[1])
		switch sub {
		case "vitest", "jest":
			if !validateJSTestFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		case "eslint":
			if !validateESLintFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		case "tsc":
			if !validateTSCNoEmitFlags(tokens[2:]) {
				return CommandTarget{}, false
			}
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		case "biome":
			if len(tokens) >= 3 && tokens[2] == "check" && validateBiomeCheckFlags(tokens[3:]) {
				return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
			}
		}
		return CommandTarget{}, false

	case "cargo":
		if len(tokens) >= 2 && tokens[1] == "test" {
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false

	case "mvn", "mvnw":
		if validateMavenOrGradleTestOnly(tokens[1:]) {
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false

	case "gradle", "gradlew":
		if validateMavenOrGradleTestOnly(tokens[1:]) {
			return buildCommandTarget(CmdKindTest, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false

	case "git":
		return classifyGitCommand(tokens, pipeSuffix, cwd)

	case "rg":
		if !validateRGFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		if tgt, isDir := classifyRGFilesDirList(tokens, pipeSuffix, cwd); isDir {
			return tgt, true
		}
		return buildCommandTarget(CmdKindSearch, tokens, pipeSuffix, cwd)

	case "grep", "egrep", "fgrep":
		return buildCommandTarget(CmdKindSearch, tokens, pipeSuffix, cwd)

	case "find":
		if !validateReadOnlyFindFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		if tgt, isDir := classifyFindDirList(tokens, pipeSuffix, cwd); isDir {
			return tgt, true
		}
		return buildCommandTarget(CmdKindSearch, tokens, pipeSuffix, cwd)

	case "tree":
		return classifyTreeDirList(tokens, pipeSuffix, cwd)

	case "ls":
		return classifyLsDirList(tokens, pipeSuffix, cwd)

	case "fd", "fdfind":
		return classifyFDCommand(tokens, pipeSuffix, cwd)

	case "golangci-lint":
		if !validateGolangCILintFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)

	case "ruff":
		if len(tokens) >= 2 && tokens[1] == "check" && validateRuffCheckFlags(tokens[2:]) {
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false

	case "eslint":
		if !validateESLintFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)

	case "tsc":
		if !validateTSCNoEmitFlags(tokens[1:]) {
			return CommandTarget{}, false
		}
		return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)

	case "biome":
		if len(tokens) >= 2 && tokens[1] == "check" && validateBiomeCheckFlags(tokens[2:]) {
			return buildCommandTarget(CmdKindLint, tokens, pipeSuffix, cwd)
		}
		return CommandTarget{}, false
	}

	return CommandTarget{}, false
}

func composeGitDirPath(base, next string) string {
	n := strings.TrimSpace(strings.ReplaceAll(next, `\`, "/"))
	if n == "" || n == "." {
		return base
	}
	if strings.HasPrefix(n, "/") || base == "" || base == "." {
		return path.Clean(n)
	}
	return path.Clean(base + "/" + n)
}

func isBenignPlainGitDiffFlag(arg string) bool {
	switch arg {
	case "--staged", "--cached", "--no-color", "--color", "--color=always", "--color=never", "--color=auto",
		"--no-ext-diff", "-p", "--patch", "-u":
		return true
	default:
		return false
	}
}

// looksLikePlainDiffFilePath reports whether a positional argument passed to `git diff`
// without `--` unambiguously looks like a repository file path (rather than a revision,
// branch, tag, commit SHA, or range). Fail-closed: ambiguous tokens return false.
func looksLikePlainDiffFilePath(arg string) bool {
	if arg == "" || strings.Contains(arg, "..") || strings.ContainsAny(arg, "~^:@") {
		return false
	}
	switch arg {
	case "HEAD", "FETCH_HEAD", "ORIG_HEAD", "MERGE_HEAD", "CHERRY_PICK_HEAD", "main", "master":
		return false
	}
	if strings.HasPrefix(arg, "./") {
		return len(arg) > 2
	}
	low := strings.ToLower(arg)
	for _, refPfx := range []string{"origin/", "upstream/", "refs/", "heads/", "tags/", "remotes/"} {
		if strings.HasPrefix(low, refPfx) {
			return false
		}
	}
	base := path.Base(arg)
	dot := strings.LastIndexByte(base, '.')
	if dot <= 0 || dot == len(base)-1 {
		return false
	}
	ext := base[dot+1:]
	if len(ext) > 8 {
		return false
	}
	hasLetter := false
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			hasLetter = true
		} else if !(c >= '0' && c <= '9') {
			return false
		}
	}
	return hasLetter
}

func classifyGitCommand(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	// Walk safe read-only global git flags (`-C <dir>`, `--no-pager`) before subcommand.
	// Explicitly reject `-c` (arbitrary config can execute external commands/hooks).
	gitDir := ""
	i := 1
	for i < len(tokens) {
		arg := tokens[i]
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch {
		case arg == "-C":
			if i+1 >= len(tokens) {
				return CommandTarget{}, false
			}
			gitDir = composeGitDirPath(gitDir, tokens[i+1])
			i += 2
		case arg == "--no-pager":
			i++
		default:
			return CommandTarget{}, false
		}
	}
	if i >= len(tokens) {
		return CommandTarget{}, false
	}
	sub := tokens[i]
	rest := tokens[i+1:]
	switch sub {
	case "status":
		return buildCommandTarget(CmdKindGitStatus, tokens, pipeSuffix, cwd)
	case "diff":
		staged := false
		plainWorkingTree := true
		ddIdx := -1
		for idx, a := range rest {
			if a == "--" {
				ddIdx = idx
				break
			}
			if a == "--output" || strings.HasPrefix(a, "--output=") || a == "--ext-diff" {
				return CommandTarget{}, false
			}
		}
		preDD := rest
		if ddIdx >= 0 {
			preDD = rest[:ddIdx]
		}
		for _, a := range preDD {
			if a == "--staged" || a == "--cached" {
				staged = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				if !isBenignPlainGitDiffFlag(a) {
					plainWorkingTree = false
				}
				continue
			}
			// Any positional arg before `--` is a git rev/commit/range -> NOT a plain working-tree diff.
			if ddIdx >= 0 || !looksLikePlainDiffFilePath(a) {
				plainWorkingTree = false
			}
		}
		tgt, ok := buildCommandTarget(CmdKindGitDiff, tokens, pipeSuffix, cwd)
		if !ok {
			return CommandTarget{}, false
		}
		if plainWorkingTree {
			repoRoot, _ := normalizeDirListRoot(gitDir, cwd)
			tgt.Root = repoRoot
		}
		tgt.Truncated = pipeSuffix != ""
		tgt.Staged = staged
		return tgt, true
	default:
		return CommandTarget{}, false
	}
}

// parseGoFlag normalizes Go flag syntax (`-flag`, `--flag`, `-flag=val`, `--flag=val`)
// into its dash-stripped flag name and optional inline value.
func parseGoFlag(arg string) (name string, val string, hasVal bool, isFlag bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
		return "", "", false, false
	}
	s := strings.TrimPrefix(arg, "-")
	s = strings.TrimPrefix(s, "-")
	if s == "" || strings.HasPrefix(s, "-") {
		return "", "", false, false
	}
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		return s[:eq], s[eq+1:], true, true
	}
	return s, "", false, true
}

func validateGoTestFlags(args []string) bool {
	for i := 0; i < len(args); i++ {
		name, val, hasVal, isFlag := parseGoFlag(args[i])
		if !isFlag {
			continue
		}
		baseName := strings.TrimPrefix(name, "test.")
		switch baseName {
		case "c", "o", "cpuprofile", "memprofile", "blockprofile", "mutexprofile",
			"trace", "coverprofile", "outputdir", "exec", "toolexec":
			return false
		case "mod":
			modVal := val
			if !hasVal {
				if i+1 >= len(args) {
					return false
				}
				i++
				modVal = args[i]
			}
			if strings.TrimSpace(modVal) != "readonly" {
				return false
			}
		}
	}
	return true
}

func validateGoVetFlags(args []string) bool {
	for i := 0; i < len(args); i++ {
		name, val, hasVal, isFlag := parseGoFlag(args[i])
		if !isFlag {
			continue
		}
		switch name {
		case "vettool", "toolexec":
			return false
		case "mod":
			modVal := val
			if !hasVal {
				if i+1 >= len(args) {
					return false
				}
				i++
				modVal = args[i]
			}
			if strings.TrimSpace(modVal) != "readonly" {
				return false
			}
		}
	}
	return true
}

func validatePytestFlags(args []string) bool {
	for _, a := range args {
		low := strings.ToLower(a)
		if low == "--cache-clear" ||
			low == "--junitxml" || strings.HasPrefix(low, "--junitxml=") ||
			low == "--html" || strings.HasPrefix(low, "--html=") ||
			low == "--resultlog" || strings.HasPrefix(low, "--resultlog=") ||
			low == "--basetemp" || strings.HasPrefix(low, "--basetemp=") {
			return false
		}
	}
	return true
}

func validateJSTestFlags(args []string) bool {
	for _, a := range args {
		switch {
		case a == "-u", a == "--update", a == "--updateSnapshot",
			a == "--outputFile", strings.HasPrefix(a, "--outputFile="),
			a == "--watch", a == "-w":
			return false
		}
	}
	return true
}

func validateMavenOrGradleTestOnly(args []string) bool {
	sawTest := false
	skipNext := false
	for _, a := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if a == "-pl" || a == "-f" || a == "-P" || a == "-s" || a == "-p" || a == "--tests" || a == "--project-dir" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if a == "test" {
			sawTest = true
			continue
		}
		// Any other goal/task (e.g. clean, install, deploy, build, publish) is forbidden.
		return false
	}
	return sawTest
}

func validateRGFlags(args []string) bool {
	for _, a := range args {
		if a == "--pre" || strings.HasPrefix(a, "--pre=") || a == "--pre-glob" || strings.HasPrefix(a, "--pre-glob=") {
			return false
		}
	}
	return true
}

func validateReadOnlyFindFlags(args []string) bool {
	for _, a := range args {
		switch a {
		case "-delete", "-exec", "-execdir", "-ok", "-okdir",
			"-fls", "-fprint", "-fprint0", "-fprintf":
			return false
		}
	}
	return true
}

func validateGolangCILintFlags(args []string) bool {
	// Only allow `golangci-lint run ...` (or default no-subcommand flags) without `--fix`.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") && args[0] != "run" {
		return false
	}
	for _, a := range args {
		if a == "--fix" || strings.HasPrefix(a, "--fix=") {
			return false
		}
	}
	return true
}

func validateRuffCheckFlags(args []string) bool {
	for _, a := range args {
		if a == "--fix" || strings.HasPrefix(a, "--fix=") ||
			a == "--unsafe-fixes" || a == "--fix-only" || a == "--add-noqa" ||
			a == "-o" || a == "--output-file" || strings.HasPrefix(a, "--output-file=") {
			return false
		}
	}
	return true
}

func validateESLintFlags(args []string) bool {
	for _, a := range args {
		if a == "--fix" || strings.HasPrefix(a, "--fix=") ||
			a == "--fix-type" || strings.HasPrefix(a, "--fix-type=") ||
			a == "-o" || a == "--output-file" || strings.HasPrefix(a, "--output-file=") {
			return false
		}
	}
	return true
}

func validateTSCNoEmitFlags(args []string) bool {
	hasNoEmit := false
	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i])
		switch {
		case low == "--noemit":
			if i+1 < len(args) {
				nextLow := strings.ToLower(strings.TrimSpace(args[i+1]))
				if nextLow == "false" || nextLow == "0" {
					return false
				}
				if nextLow == "true" {
					i++
				}
			}
			hasNoEmit = true
		case strings.HasPrefix(low, "--noemit="):
			val := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(low, "--noemit=")))
			if val != "true" {
				return false
			}
			hasNoEmit = true
		case low == "-b", low == "--build", low == "--emitdeclarationonly", strings.HasPrefix(low, "--emitdeclarationonly="),
			low == "-w", low == "--watch", strings.HasPrefix(low, "--watch="):
			return false
		}
	}
	return hasNoEmit
}

func validateBiomeCheckFlags(args []string) bool {
	for _, a := range args {
		if a == "--write" || a == "--apply" || a == "--apply-unsafe" || a == "--unsafe" || a == "--fix" {
			return false
		}
	}
	return true
}

// ParseDedicatedSearchTarget normalizes dedicated search tool calls (Grep, grep,
// grep_search, Glob, glob, find_by_name, rg) into a canonical CommandTarget{Kind: "search"}.
func ParseDedicatedSearchTarget(toolName string, args map[string]any) (CommandTarget, bool) {
	normTool := normalizeDedicatedSearchToolName(toolName)
	if normTool == "" || len(args) == 0 {
		return CommandTarget{}, false
	}

	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	var queryVal, pathVal, globVal string
	hasMeaningfulArg := false

	for _, k := range keys {
		raw := args[k]
		if raw == nil {
			continue
		}
		valStr := formatCompactArgValue(raw)
		if valStr == "" {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		switch lk {
		case "pattern", "query", "regex", "search", "search_term":
			queryVal = valStr
			hasMeaningfulArg = true
		case "path", "searchpath", "searchdirectory", "search_directory", "directory", "dir", "cwd", "root":
			pathVal = normalizeCmdCwd(valStr)
			valStr = pathVal
			if valStr != "" {
				hasMeaningfulArg = true
			}
		case "glob", "include", "includes", "file_pattern", "filename":
			globVal = valStr
			hasMeaningfulArg = true
		}
		if valStr != "" {
			parts = append(parts, lk+"="+valStr)
		}
	}
	if !hasMeaningfulArg || len(parts) == 0 {
		return CommandTarget{}, false
	}

	key := normTool + ":" + strings.Join(parts, "\x00")
	var disp strings.Builder
	disp.WriteString(normTool)
	if queryVal != "" {
		fmt.Fprintf(&disp, " %q", queryVal)
	} else if globVal != "" {
		fmt.Fprintf(&disp, " %q", globVal)
	}
	if pathVal != "" {
		fmt.Fprintf(&disp, " in %s", pathVal)
	}
	return CommandTarget{
		Kind:   CmdKindSearch,
		Key:    key,
		RawCmd: sanitizeCmdDisplay(disp.String()),
	}, true
}

func normalizeDedicatedSearchToolName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return ""
	}
	// Strip MCP / namespace prefix (`mcp__server__grep_search` or `fs.find_by_name`).
	if idx := strings.LastIndex(lower, "__"); idx >= 0 {
		lower = lower[idx+2:]
	} else if idx := strings.LastIndexByte(lower, '.'); idx >= 0 {
		lower = lower[idx+1:]
	}
	switch lower {
	case "grep", "grep_search", "rg", "glob", "find_by_name":
		return lower
	default:
		return ""
	}
}

func formatCompactArgValue(raw any) string {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if len(s) > 256 {
			s = s[:256]
		}
		return s
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case []any:
		if len(v) == 0 {
			return ""
		}
		elems := make([]string, 0, len(v))
		for _, item := range v {
			if s := formatCompactArgValue(item); s != "" {
				elems = append(elems, s)
			}
		}
		return strings.Join(elems, ",")
	case []string:
		return strings.Join(v, ",")
	default:
		return ""
	}
}

// ---- Cross-Turn Supersession Resolution ----

func looksLikeCmdToolInvocationError(text, kind string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		// git diff, linters, and search tools legitimately produce empty output on clean/0-match runs.
		return kind != CmdKindGitDiff && kind != CmdKindLint && kind != CmdKindSearch
	}
	head := trimmed
	if len(head) > 256 {
		head = head[:256]
	}
	if hasASCIIPrefixFold(head, "<tool_use_error>") || strings.Contains(head, "<tool_use_error>") {
		return true
	}
	return false
}

func isCrossTurnCommand(a, b CommandTurn, idxA, idxB int) bool {
	if idxA == idxB {
		return false
	}
	if a.TurnIndex > 0 && b.TurnIndex > 0 {
		return a.TurnIndex != b.TurnIndex
	}
	if a.SlotGroup != 0 || b.SlotGroup != 0 {
		return a.SlotGroup != b.SlotGroup
	}
	return true
}

func formatCmdAnchorLoc(t CommandTurn) string {
	switch {
	case t.TurnIndex > 0:
		return fmt.Sprintf("turn=%d", t.TurnIndex)
	case t.CallID != "":
		return fmt.Sprintf("call_id=%s", t.CallID)
	default:
		return "较新调用"
	}
}

func formatIntWithCommas(n int) string {
	if n < 0 {
		return "-" + formatIntWithCommas(-n)
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + (len(s)-1)/3)
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// findRecognizedXMLTrailerOffset locates the earliest line-aligned byte offset >= minOffset
// from which text[cut:] consists solely of recognized XML trailer blocks
// (<system-reminder>...</system-reminder>, <environment_context>...</environment_context>,
// or [Babel deduplicated identical ...]). Strictly O(N) worst-case time and O(1) allocs.
func findRecognizedXMLTrailerOffset(text string, minOffset int) (int, bool) {
	trimmedEnd := len(text)
	for trimmedEnd > 0 && (text[trimmedEnd-1] == ' ' || text[trimmedEnd-1] == '\t' || text[trimmedEnd-1] == '\r' || text[trimmedEnd-1] == '\n') {
		trimmedEnd--
	}
	if trimmedEnd == 0 || trimmedEnd <= minOffset {
		return 0, false
	}
	// O(1) fast-reject unless the last non-empty line ends with a recognized closing marker.
	if !strings.HasSuffix(text[:trimmedEnd], "</system-reminder>") &&
		!strings.HasSuffix(text[:trimmedEnd], "</environment_context>") &&
		text[trimmedEnd-1] != ']' {
		return 0, false
	}

	pos := trimmedEnd
	bestCut := -1
	for pos > minOffset {
		end := pos
		for end > 0 && (text[end-1] == ' ' || text[end-1] == '\t' || text[end-1] == '\r' || text[end-1] == '\n') {
			end--
		}
		if end <= minOffset {
			break
		}
		var openTag, closeTag string
		switch {
		case strings.HasSuffix(text[:end], "</system-reminder>"):
			openTag = "<system-reminder>"
			closeTag = "</system-reminder>"
		case strings.HasSuffix(text[:end], "</environment_context>"):
			openTag = "<environment_context>"
			closeTag = "</environment_context>"
		case text[end-1] == ']':
			openTag = contextXMLBackrefPrefix
			closeTag = "]"
		default:
			goto done
		}

		contentEnd := end - len(closeTag)
		floor := 0
		if closeTag == "]" {
			if prev := strings.LastIndexByte(text[:contentEnd], ']'); prev >= 0 {
				floor = prev + 1
			}
		} else if prev := strings.LastIndex(text[:contentEnd], closeTag); prev >= 0 {
			floor = prev + len(closeTag)
		}

		foundLineStart := -1
		searchEnd := contentEnd
		for searchEnd > floor {
			idx := strings.LastIndex(text[floor:searchEnd], openTag)
			if idx < 0 {
				break
			}
			absIdx := floor + idx
			lineStart := strings.LastIndexByte(text[:absIdx], '\n') + 1
			onlyWS := true
			for k := lineStart; k < absIdx; k++ {
				if text[k] != ' ' && text[k] != '\t' && text[k] != '\r' {
					onlyWS = false
					break
				}
			}
			if onlyWS {
				foundLineStart = lineStart
				break
			}
			searchEnd = absIdx
		}
		if foundLineStart < minOffset {
			break
		}
		bestCut = foundLineStart
		pos = foundLineStart
	}

done:
	if bestCut < minOffset {
		return 0, false
	}
	if !isRecognizedXMLTrailer(text[bestCut:]) {
		return 0, false
	}
	return bestCut, true
}

func splitCmdXMLTrailer(text string) (body, trailer string) {
	firstNL := strings.IndexByte(text, '\n')
	if firstNL < 0 {
		return text, ""
	}
	cut, ok := findRecognizedXMLTrailerOffset(text, firstNL+1)
	if !ok {
		return text, ""
	}
	return strings.TrimRight(text[:cut], "\r\n"), strings.TrimSpace(text[cut:])
}

func sanitizeAnchorSnippet(s string) string {
	cleaned := cleanToolResultANSIAndCR(s)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(cleaned), maxCmdSupersedeAnchorRunes+8))
	prevSpace := false
	runes := 0
	for _, r := range cleaned {
		if r == '[' || r == ']' || r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		}
		if r == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		b.WriteRune(r)
		runes++
		if runes >= maxCmdSupersedeAnchorRunes {
			return strings.TrimSpace(b.String()) + "…"
		}
	}
	return strings.TrimSpace(b.String())
}

// extractCommandOutcomeAnchors extracts up to 3 brief critical FAIL/error/summary
// anchor tokens from an older command output to retain diagnostic traceability
// inside the 1-line superseded stub.
func extractCommandOutcomeAnchors(kind, text string) string {
	cleaned := cleanToolResultANSIAndCR(text)
	lines := strings.Split(cleaned, "\n")

	var failAnchors []string
	var summaryAnchors []string
	seen := make(map[string]bool, 8)
	addUnique := func(dst *[]string, raw string) {
		if len(*dst) >= maxCmdSupersedeAnchors {
			return
		}
		s := sanitizeAnchorSnippet(raw)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		*dst = append(*dst, s)
	}

	diffFiles := make([]string, 0, 3)
	diffFileSeen := make(map[string]bool)
	searchFiles := make([]string, 0, 3)
	searchFileSeen := make(map[string]bool)
	nonEmptyCount := 0
	firstNonEmpty := ""

	for _, rawLine := range lines {
		t := strings.TrimSpace(rawLine)
		if t == "" {
			continue
		}
		nonEmptyCount++
		if firstNonEmpty == "" {
			firstNonEmpty = t
		}

		// High-priority failure / error / panic anchors across all runners & linters.
		switch {
		case strings.HasPrefix(t, "--- FAIL:"):
			rest := strings.TrimSpace(strings.TrimPrefix(t, "--- FAIL:"))
			if sp := strings.IndexByte(rest, ' '); sp > 0 {
				rest = rest[:sp]
			}
			addUnique(&failAnchors, "FAIL "+rest)
			continue
		case strings.HasPrefix(t, "FAIL\t") || strings.HasPrefix(t, "FAIL "):
			addUnique(&failAnchors, t)
			continue
		case strings.HasPrefix(t, "FAILED ") || strings.HasPrefix(t, "E   "):
			addUnique(&failAnchors, t)
			continue
		case strings.HasPrefix(t, "panic:") || strings.HasPrefix(t, "FATAL") ||
			strings.HasPrefix(t, "fatal:") || strings.HasPrefix(t, "ERROR:") ||
			strings.HasPrefix(t, "error[") || strings.Contains(t, ": error TS") ||
			strings.Contains(t, "): error TS") || strings.HasPrefix(t, "× ") ||
			strings.HasPrefix(t, "✖ ") || strings.HasPrefix(t, "● "):
			addUnique(&failAnchors, t)
			continue
		case strings.Contains(t, " ... FAILED"):
			addUnique(&failAnchors, t)
			continue
		case strings.HasPrefix(t, "exit status ") || strings.HasPrefix(t, "exit code "):
			addUnique(&failAnchors, t)
			continue
		}
		if kind == CmdKindLint && (strings.Contains(t, " error ") || strings.Contains(t, ": error:") || strings.Contains(t, "Found ")) {
			addUnique(&failAnchors, t)
			continue
		}

		// Secondary summary anchors by command kind.
		switch kind {
		case CmdKindTest:
			low := strings.ToLower(t)
			if strings.HasPrefix(t, "ok\t") || t == "PASS" ||
				strings.Contains(low, " failed") || strings.Contains(low, " passed") ||
				strings.HasPrefix(low, "test result:") || strings.HasPrefix(low, "tests ") {
				addUnique(&summaryAnchors, t)
			}
		case CmdKindGitStatus:
			if strings.HasPrefix(t, "On branch ") || strings.HasPrefix(t, "## ") ||
				strings.Contains(t, "modified:") || strings.Contains(t, "nothing to commit") ||
				(len(t) >= 3 && (t[0] == 'M' || t[0] == 'A' || t[0] == 'D' || t[0] == '?' || t[1] == 'M') && t[2] == ' ') {
				addUnique(&summaryAnchors, t)
			}
		case CmdKindGitDiff:
			if strings.HasPrefix(t, "diff --git ") {
				fields := strings.Fields(t)
				if len(fields) >= 4 {
					fp := strings.TrimPrefix(fields[3], "b/")
					if !diffFileSeen[fp] && len(diffFiles) < 3 {
						diffFileSeen[fp] = true
						diffFiles = append(diffFiles, fp)
					}
				}
			} else if strings.Contains(t, " file changed") || strings.Contains(t, " files changed") {
				addUnique(&summaryAnchors, t)
			}
		case CmdKindSearch:
			if colon := strings.IndexByte(t, ':'); colon > 0 && colon < 96 && !strings.Contains(t[:colon], " ") {
				fp := t[:colon]
				if !searchFileSeen[fp] && len(searchFiles) < 2 {
					searchFileSeen[fp] = true
					searchFiles = append(searchFiles, fp)
				}
			} else if len(searchFiles) < 2 && !strings.Contains(t, " ") && strings.Contains(t, "/") {
				if !searchFileSeen[t] {
					searchFileSeen[t] = true
					searchFiles = append(searchFiles, t)
				}
			}
		case CmdKindLint:
			low := strings.ToLower(t)
			if strings.Contains(low, "error") || strings.Contains(low, "warning") || strings.Contains(low, "problem") || strings.Contains(low, "checked") {
				addUnique(&summaryAnchors, t)
			}
		}
	}

	if kind == CmdKindGitDiff && len(diffFiles) > 0 && len(summaryAnchors) < maxCmdSupersedeAnchors {
		addUnique(&summaryAnchors, "files: "+strings.Join(diffFiles, ", "))
	}
	if kind == CmdKindSearch && len(failAnchors) == 0 && len(summaryAnchors) == 0 {
		if len(searchFiles) > 0 {
			addUnique(&summaryAnchors, fmt.Sprintf("%d matches (%s)", nonEmptyCount, strings.Join(searchFiles, ", ")))
		} else if nonEmptyCount > 0 {
			addUnique(&summaryAnchors, fmt.Sprintf("%d matches", nonEmptyCount))
		}
	}

	// Merge fail anchors first, then fill up to 3 with summary anchors.
	anchors := make([]string, 0, maxCmdSupersedeAnchors)
	for _, a := range failAnchors {
		if len(anchors) >= maxCmdSupersedeAnchors {
			break
		}
		anchors = append(anchors, a)
	}
	for _, a := range summaryAnchors {
		if len(anchors) >= maxCmdSupersedeAnchors {
			break
		}
		anchors = append(anchors, a)
	}
	if len(anchors) == 0 && firstNonEmpty != "" {
		if s := sanitizeAnchorSnippet(firstNonEmpty); s != "" {
			anchors = append(anchors, s)
		}
	}

	joined := strings.Join(anchors, "；")
	if len([]rune(joined)) > maxCmdSupersedeSummaryLen {
		rs := []rune(joined)
		joined = string(rs[:maxCmdSupersedeSummaryLen]) + "…"
	}
	return joined
}

func formatSupersededCommandStub(older, newer CommandTurn) (string, string) {
	body, trailer := splitCmdXMLTrailer(older.Text)
	summary := extractCommandOutcomeAnchors(older.Target.Kind, body)
	loc := formatCmdAnchorLoc(newer)
	bytesStr := formatIntWithCommas(len(body))
	lineCount := strings.Count(body, "\n") + 1
	cmdDisp := older.Target.RawCmd
	if cmdDisp == "" {
		cmdDisp = older.Target.Kind
	}

	var stub string
	if summary != "" {
		stub = fmt.Sprintf("[Babel 过期命令输出已折叠：%s 已被较新 %s 重新执行（旧输出摘要：%s；原 %s 字节 / %d 行）]",
			cmdDisp, loc, summary, bytesStr, lineCount)
	} else {
		stub = fmt.Sprintf("[Babel 过期命令输出已折叠：%s 已被较新 %s 重新执行（原 %s 字节 / %d 行）]",
			cmdDisp, loc, bytesStr, lineCount)
	}
	if trailer != "" {
		stub = stub + "\n" + trailer
	}
	return stub, summary
}

func passesCmdSupersedeSavingsGate(origLen, compLen int) bool {
	if origLen < MinCmdSupersedeBytes {
		return false
	}
	saved := origLen - compLen
	if saved < MinCmdSupersedeSavingsBytes {
		return false
	}
	return saved*100 >= origLen*MinCmdSupersedeSavingsPct
}

func containsAlreadySupersededCmdMarker(text string) bool {
	return containsForbiddenBabelMarker(text) ||
		strings.Contains(text, "[superseded directory listing:") ||
		strings.Contains(text, "[superseded git diff for ")
}

// ---- Read-Only Directory Listing & Dedicated DirList / GitDiff Parsers ----

func normalizeDirListRoot(rawPath, cwd string) (canonicalRoot, displayRoot string) {
	p := strings.TrimSpace(rawPath)
	p = strings.ReplaceAll(p, `\`, "/")
	normCwd := normalizeCmdCwd(cwd)
	if p == "" || p == "." || p == "./" {
		if normCwd != "" {
			return normCwd, normCwd
		}
		return ".", "."
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		if normCwd != "" {
			return normCwd, normCwd
		}
		return ".", "."
	}
	disp := strings.TrimPrefix(cleaned, "./")
	if disp == "" {
		disp = "."
	}
	if strings.HasPrefix(cleaned, "/") || normCwd == "" {
		return cleaned, disp
	}
	joined := path.Clean(normCwd + "/" + cleaned)
	return joined, disp
}

func hasShellGlobChar(s string) bool {
	return strings.ContainsAny(s, "*?[")
}

func isDirRootAncestorOrSame(ancestor, target string) bool {
	if ancestor == "" || target == "" {
		return false
	}
	if ancestor == target {
		return true
	}
	if ancestor == "." {
		// Relative "." covers any relative path not escaping upward ("..").
		return !strings.HasPrefix(target, "/") && target != ".." && !strings.HasPrefix(target, "../")
	}
	if ancestor == "/" {
		return strings.HasPrefix(target, "/")
	}
	return strings.HasPrefix(target, ancestor+"/")
}

func classifyTreeDirList(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	maxDepth := 0
	typeFilter := ""
	includeHidden := false
	longFormat := false
	hasFilter := false
	var operands []string
	for i := 1; i < len(tokens); i++ {
		arg := tokens[i]
		if arg == "--" {
			operands = append(operands, tokens[i+1:]...)
			break
		}
		if arg == "--output" || strings.HasPrefix(arg, "--output=") {
			return CommandTarget{}, false // writes output file
		}
		if strings.HasPrefix(arg, "--") {
			switch {
			case arg == "--all":
				includeHidden = true
			case arg == "--du":
				longFormat = true
			case arg == "--filelimit" || strings.HasPrefix(arg, "--filelimit=") ||
				arg == "--fromfile" || strings.HasPrefix(arg, "--fromfile=") ||
				arg == "--gitignore" || arg == "--prune" || arg == "--matchdirs" ||
				arg == "--info" || arg == "--ignore-case":
				hasFilter = true
				if (arg == "--filelimit" || arg == "--fromfile") && i+1 < len(tokens) {
					i++
				}
			case arg == "--charset" || arg == "--timefmt":
				if i+1 < len(tokens) {
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			// Strictly reject `-o` anywhere in bundled/attached short options (e.g. `tree -ao out.txt`, `tree -oout.txt`).
			if strings.ContainsRune(arg[1:], 'o') {
				return CommandTarget{}, false
			}
			for k := 1; k < len(arg); k++ {
				ch := arg[k]
				switch ch {
				case 'a':
					includeHidden = true
				case 'd':
					typeFilter = "d"
				case 'p', 's', 'h', 'u', 'g', 'D':
					longFormat = true
				case 'L':
					var val string
					if k+1 < len(arg) {
						val = arg[k+1:]
					} else {
						if i+1 >= len(tokens) {
							return CommandTarget{}, false
						}
						i++
						val = tokens[i]
					}
					if d, err := strconv.Atoi(val); err == nil && d > 0 {
						maxDepth = d
					} else {
						hasFilter = true
					}
					k = len(arg) // consumed rest of short option token
				case 'I', 'P', 'H':
					hasFilter = true
					if k+1 == len(arg) && i+1 < len(tokens) {
						i++
					}
					k = len(arg)
				case 'J', 'X':
					hasFilter = true
				}
			}
			continue
		}
		operands = append(operands, arg)
	}
	tgt, ok := buildCommandTarget(CmdKindDirList, tokens, pipeSuffix, cwd)
	if !ok {
		return CommandTarget{}, false
	}
	tgt.Recursive = true
	tgt.MaxDepth = maxDepth
	tgt.TypeFilter = typeFilter
	tgt.IncludeHidden = includeHidden
	tgt.LongFormat = longFormat
	tgt.Truncated = pipeSuffix != ""
	if !hasFilter {
		if len(operands) == 0 {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(".", cwd)
		} else if len(operands) == 1 && !hasShellGlobChar(operands[0]) {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(operands[0], cwd)
		}
	}
	if tgt.RootDisp == "" {
		if len(operands) > 0 {
			tgt.RootDisp = sanitizeCmdDisplay(strings.Join(operands, " "))
		} else {
			tgt.RootDisp = "."
		}
	}
	return tgt, true
}

func classifyLsDirList(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	recursive := false
	includeHidden := false
	longFormat := false
	hasFilter := false
	var operands []string
	for i := 1; i < len(tokens); i++ {
		arg := tokens[i]
		if arg == "--" {
			operands = append(operands, tokens[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "--") {
			switch {
			case arg == "--recursive":
				recursive = true
			case arg == "--all" || arg == "--almost-all":
				includeHidden = true
			case arg == "--format=long" || arg == "--format=verbose":
				longFormat = true
			case arg == "--format":
				if i+1 < len(tokens) {
					i++
					if tokens[i] == "long" || tokens[i] == "verbose" {
						longFormat = true
					}
				}
			case arg == "--directory" || arg == "--ignore-backups" ||
				arg == "--ignore" || strings.HasPrefix(arg, "--ignore=") ||
				arg == "--hide" || strings.HasPrefix(arg, "--hide="):
				hasFilter = true
				if (arg == "--ignore" || arg == "--hide") && i+1 < len(tokens) {
					i++
				}
			case arg == "--block-size" || arg == "--color" || arg == "--indicator-style" ||
				arg == "--quoting-style" || arg == "--sort" || arg == "--time" || arg == "--time-style":
				if i+1 < len(tokens) {
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			for k := 1; k < len(arg); k++ {
				switch arg[k] {
				case 'R':
					recursive = true
				case 'a', 'A':
					includeHidden = true
				case 'l', 'g', 'o', 'n', 's', 'i':
					longFormat = true
				case 'd', 'B':
					hasFilter = true
				case 'I':
					hasFilter = true
					if k+1 == len(arg) && i+1 < len(tokens) {
						i++
					}
					k = len(arg)
				case 'T', 'w':
					if k+1 == len(arg) && i+1 < len(tokens) {
						i++
					}
					k = len(arg)
				}
			}
			continue
		}
		operands = append(operands, arg)
	}
	tgt, ok := buildCommandTarget(CmdKindDirList, tokens, pipeSuffix, cwd)
	if !ok {
		return CommandTarget{}, false
	}
	tgt.Recursive = recursive
	if !recursive {
		tgt.MaxDepth = 1
	}
	tgt.IncludeHidden = includeHidden
	tgt.LongFormat = longFormat
	tgt.Truncated = pipeSuffix != ""
	if !hasFilter {
		if len(operands) == 0 {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(".", cwd)
		} else if len(operands) == 1 && !hasShellGlobChar(operands[0]) {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(operands[0], cwd)
		}
	}
	if tgt.RootDisp == "" {
		if len(operands) > 0 {
			tgt.RootDisp = sanitizeCmdDisplay(strings.Join(operands, " "))
		} else {
			tgt.RootDisp = "."
		}
	}
	return tgt, true
}

func classifyFindDirList(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	// Collect leading root path operands (before first predicate `-...` / `!` / `(`).
	var roots []string
	i := 1
	for i < len(tokens) {
		a := tokens[i]
		if a == "-L" || a == "-P" || a == "-H" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") || a == "!" || a == "(" {
			break
		}
		roots = append(roots, a)
		i++
	}
	maxDepth := 0
	typeFilter := ""
	longFormat := false
	for ; i < len(tokens); i++ {
		a := tokens[i]
		switch a {
		case "-maxdepth":
			if i+1 >= len(tokens) {
				return CommandTarget{}, false
			}
			i++
			d, err := strconv.Atoi(tokens[i])
			if err != nil || d <= 0 {
				// Never treat maxdepth <= 0 as unlimited; keep exact-key search only.
				return CommandTarget{}, false
			}
			maxDepth = d
		case "-mindepth":
			// Non-trivial mindepth slice stays exact-key search.
			return CommandTarget{}, false
		case "-type":
			if i+1 >= len(tokens) {
				return CommandTarget{}, false
			}
			i++
			typeFilter = tokens[i]
		case "-ls":
			longFormat = true
		case "-print", "-print0", "-xdev", "-mount":
			// Pure listing display/traversal flags.
		default:
			// Filter predicates (-name, -iname, -path, -regex, -size, -mtime, etc.) stay CmdKindSearch!
			return CommandTarget{}, false
		}
	}
	tgt, ok := buildCommandTarget(CmdKindDirList, tokens, pipeSuffix, cwd)
	if !ok {
		return CommandTarget{}, false
	}
	tgt.Recursive = true
	tgt.MaxDepth = maxDepth
	tgt.TypeFilter = typeFilter
	tgt.IncludeHidden = true
	tgt.LongFormat = longFormat
	tgt.Truncated = pipeSuffix != ""
	if len(roots) == 0 {
		tgt.Root, tgt.RootDisp = normalizeDirListRoot(".", cwd)
	} else if len(roots) == 1 && !hasShellGlobChar(roots[0]) {
		tgt.Root, tgt.RootDisp = normalizeDirListRoot(roots[0], cwd)
	} else {
		tgt.RootDisp = sanitizeCmdDisplay(strings.Join(roots, " "))
	}
	return tgt, true
}

func classifyRGFilesDirList(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	hasFilesFlag := false
	hasFilter := false
	includeHidden := false
	maxDepth := 0
	var operands []string
	for i := 1; i < len(tokens); i++ {
		a := tokens[i]
		if a == "--" {
			operands = append(operands, tokens[i+1:]...)
			break
		}
		switch {
		case a == "--files":
			hasFilesFlag = true
		case a == "--hidden":
			includeHidden = true
		case a == "--max-depth":
			if i+1 >= len(tokens) {
				hasFilter = true
			} else {
				i++
				if d, err := strconv.Atoi(tokens[i]); err == nil && d > 0 {
					maxDepth = d
				} else {
					hasFilter = true
				}
			}
		case strings.HasPrefix(a, "--max-depth="):
			if d, err := strconv.Atoi(strings.TrimPrefix(a, "--max-depth=")); err == nil && d > 0 {
				maxDepth = d
			} else {
				hasFilter = true
			}
		case a == "-g" || a == "--glob" || strings.HasPrefix(a, "--glob=") ||
			a == "--iglob" || strings.HasPrefix(a, "--iglob=") ||
			a == "-t" || a == "--type" || strings.HasPrefix(a, "--type=") ||
			a == "-T" || a == "--type-not" || strings.HasPrefix(a, "--type-not=") ||
			a == "--ignore-file" || strings.HasPrefix(a, "--ignore-file=") ||
			a == "--max-filesize" || strings.HasPrefix(a, "--max-filesize="):
			hasFilter = true
			if !strings.Contains(a, "=") && i+1 < len(tokens) {
				i++
			}
		case strings.HasPrefix(a, "--"):
			if a == "--sort" || a == "--sortr" || a == "--color" {
				if i+1 < len(tokens) {
					i++
				}
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			uCount := 0
			for k := 1; k < len(a); k++ {
				switch a[k] {
				case '.':
					includeHidden = true
				case 'u':
					uCount++
				case 'g', 't', 'T':
					hasFilter = true
					if k+1 == len(a) && i+1 < len(tokens) {
						i++
					}
					k = len(a)
				}
			}
			if uCount >= 2 {
				includeHidden = true
			}
		default:
			operands = append(operands, a)
		}
	}
	if !hasFilesFlag {
		return CommandTarget{}, false
	}
	tgt, ok := buildCommandTarget(CmdKindDirList, tokens, pipeSuffix, cwd)
	if !ok {
		return CommandTarget{}, false
	}
	tgt.Recursive = true
	tgt.MaxDepth = maxDepth
	tgt.TypeFilter = "f"
	tgt.IncludeHidden = includeHidden
	tgt.Truncated = pipeSuffix != ""
	if !hasFilter {
		if len(operands) == 0 {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(".", cwd)
		} else if len(operands) == 1 && !hasShellGlobChar(operands[0]) {
			tgt.Root, tgt.RootDisp = normalizeDirListRoot(operands[0], cwd)
		}
	}
	if tgt.RootDisp == "" {
		if len(operands) > 0 {
			tgt.RootDisp = sanitizeCmdDisplay(strings.Join(operands, " "))
		} else {
			tgt.RootDisp = "."
		}
	}
	return tgt, true
}

func validateReadOnlyFDFlags(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--exec" || strings.HasPrefix(a, "--exec=") ||
			a == "--exec-batch" || strings.HasPrefix(a, "--exec-batch=") {
			return false
		}
		// Inspect every char in short/bundled options so `fd -Hx rm {}` and `fd -xrm` are strictly rejected.
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			if strings.ContainsAny(a[1:], "xX") {
				return false
			}
		}
	}
	return true
}

func classifyFDCommand(tokens []string, pipeSuffix, cwd string) (CommandTarget, bool) {
	if !validateReadOnlyFDFlags(tokens[1:]) {
		return CommandTarget{}, false
	}
	maxDepth := 0
	typeFilter := ""
	includeHidden := false
	longFormat := false
	hasExtOrFilter := false
	var operands []string
	for i := 1; i < len(tokens); i++ {
		a := tokens[i]
		if a == "--" {
			operands = append(operands, tokens[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "--") {
			switch {
			case a == "--hidden" || a == "--unrestricted":
				includeHidden = true
			case a == "--list-details":
				longFormat = true
			case a == "--max-depth":
				if i+1 >= len(tokens) {
					return CommandTarget{}, false
				}
				i++
				if d, err := strconv.Atoi(tokens[i]); err == nil && d > 0 {
					maxDepth = d
				} else {
					hasExtOrFilter = true
				}
			case strings.HasPrefix(a, "--max-depth="):
				if d, err := strconv.Atoi(strings.TrimPrefix(a, "--max-depth=")); err == nil && d > 0 {
					maxDepth = d
				} else {
					hasExtOrFilter = true
				}
			case a == "--type" || strings.HasPrefix(a, "--type="):
				var v string
				if strings.HasPrefix(a, "--type=") {
					v = strings.TrimPrefix(a, "--type=")
				} else {
					if i+1 >= len(tokens) {
						return CommandTarget{}, false
					}
					i++
					v = tokens[i]
				}
				if v == "f" || v == "file" {
					if typeFilter != "" && typeFilter != "f" {
						hasExtOrFilter = true
					}
					typeFilter = "f"
				} else if v == "d" || v == "directory" {
					if typeFilter != "" && typeFilter != "d" {
						hasExtOrFilter = true
					}
					typeFilter = "d"
				} else {
					hasExtOrFilter = true
				}
			case a == "--base-directory" || strings.HasPrefix(a, "--base-directory=") ||
				a == "--search-path" || strings.HasPrefix(a, "--search-path=") ||
				a == "--extension" || strings.HasPrefix(a, "--extension=") ||
				a == "--exclude" || strings.HasPrefix(a, "--exclude=") ||
				a == "--size" || strings.HasPrefix(a, "--size=") ||
				a == "--min-depth" || strings.HasPrefix(a, "--min-depth=") ||
				a == "--exact-depth" || strings.HasPrefix(a, "--exact-depth=") ||
				a == "--changed-within" || strings.HasPrefix(a, "--changed-within=") ||
				a == "--changed-before" || strings.HasPrefix(a, "--changed-before=") ||
				a == "--owner" || strings.HasPrefix(a, "--owner=") ||
				a == "--max-results" || strings.HasPrefix(a, "--max-results=") ||
				a == "--prune" || a == "--glob" || a == "--fixed-strings" || a == "--full-path":
				hasExtOrFilter = true
				if !strings.Contains(a, "=") && a != "--prune" && a != "--glob" && a != "--fixed-strings" && a != "--full-path" && i+1 < len(tokens) {
					i++
				}
			case a == "--color" || a == "--threads":
				if i+1 < len(tokens) {
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for k := 1; k < len(a); k++ {
				switch a[k] {
				case 'H', 'u':
					includeHidden = true
				case 'l':
					longFormat = true
				case 'd':
					var val string
					if k+1 < len(a) {
						val = a[k+1:]
					} else {
						if i+1 >= len(tokens) {
							return CommandTarget{}, false
						}
						i++
						val = tokens[i]
					}
					if d, err := strconv.Atoi(val); err == nil && d > 0 {
						maxDepth = d
					} else {
						hasExtOrFilter = true
					}
					k = len(a)
				case 't':
					var v string
					if k+1 < len(a) {
						v = a[k+1:]
					} else {
						if i+1 >= len(tokens) {
							return CommandTarget{}, false
						}
						i++
						v = tokens[i]
					}
					if v == "f" || v == "file" {
						if typeFilter != "" && typeFilter != "f" {
							hasExtOrFilter = true
						}
						typeFilter = "f"
					} else if v == "d" || v == "directory" {
						if typeFilter != "" && typeFilter != "d" {
							hasExtOrFilter = true
						}
						typeFilter = "d"
					} else {
						hasExtOrFilter = true
					}
					k = len(a)
				case 'e', 'E', 'S', 'o':
					hasExtOrFilter = true
					if k+1 == len(a) && i+1 < len(tokens) {
						i++
					}
					k = len(a)
				case 'c', 'j':
					if k+1 == len(a) && i+1 < len(tokens) {
						i++
					}
					k = len(a)
				case 'p', 'g', 'F', '1', 'q':
					hasExtOrFilter = true
				}
			}
			continue
		}
		operands = append(operands, a)
	}

	// `fd` (no args), `fd .`, `fd . <dir>`, or `fd "" <dir>` is a directory tree listing!
	isPureDirList := false
	rawRoot := "."
	switch len(operands) {
	case 0:
		isPureDirList = true
	case 1:
		if operands[0] == "." || operands[0] == "" {
			isPureDirList = true
		}
	case 2:
		if operands[0] == "." || operands[0] == "" {
			isPureDirList = true
			rawRoot = operands[1]
		}
	}
	if !isPureDirList {
		return buildCommandTarget(CmdKindSearch, tokens, pipeSuffix, cwd)
	}
	tgt, ok := buildCommandTarget(CmdKindDirList, tokens, pipeSuffix, cwd)
	if !ok {
		return CommandTarget{}, false
	}
	tgt.Recursive = true
	tgt.MaxDepth = maxDepth
	tgt.TypeFilter = typeFilter
	tgt.IncludeHidden = includeHidden
	tgt.LongFormat = longFormat
	tgt.Truncated = pipeSuffix != ""
	if !hasExtOrFilter && !hasShellGlobChar(rawRoot) {
		tgt.Root, tgt.RootDisp = normalizeDirListRoot(rawRoot, cwd)
	} else {
		tgt.RootDisp = sanitizeCmdDisplay(rawRoot)
	}
	return tgt, true
}

func normalizeDedicatedDirListToolName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return ""
	}
	if idx := strings.LastIndex(lower, "__"); idx >= 0 {
		lower = lower[idx+2:]
	} else if idx := strings.LastIndexByte(lower, '.'); idx >= 0 {
		lower = lower[idx+1:]
	}
	switch lower {
	case "list_dir", "list_directory", "directory_tree", "list_files", "ls":
		return lower
	default:
		return ""
	}
}

// ParseDedicatedDirListTarget normalizes dedicated/MCP directory listing tools
// (`list_dir`, `list_directory`, `directory_tree`, `list_files`, `ls`) into a
// canonical CommandTarget{Kind: CmdKindDirList}.
func ParseDedicatedDirListTarget(toolName string, args map[string]any) (CommandTarget, bool) {
	normTool := normalizeDedicatedDirListToolName(toolName)
	if normTool == "" {
		return CommandTarget{}, false
	}

	rawPath := "."
	cwdVal := ""
	recursive := normTool == "directory_tree"
	maxDepth := 0
	if !recursive {
		maxDepth = 1
	}
	hasExplicitDepth := false
	includeHidden := false
	longFormat := false
	hasFilter := false

	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	for _, k := range keys {
		raw := args[k]
		if raw == nil {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		valStr := formatCompactArgValue(raw)
		switch lk {
		case "path", "directory", "dir", "directory_path", "directorypath", "root", "target_directory", "absolutepath", "folder":
			if valStr != "" {
				rawPath = valStr
				if hasShellGlobChar(rawPath) {
					hasFilter = true
				}
			}
		case "cwd", "workdir", "working_directory":
			if valStr != "" {
				cwdVal = valStr
			}
		case "recursive":
			if b, ok := raw.(bool); ok {
				recursive = b
				if !hasExplicitDepth {
					if recursive {
						maxDepth = 0
					} else {
						maxDepth = 1
					}
				}
			} else if valStr != "" {
				hasFilter = true
			}
		case "max_depth", "maxdepth", "depth":
			if iv, err := strconv.Atoi(valStr); err == nil && iv > 0 {
				maxDepth = iv
				hasExplicitDepth = true
				if iv > 1 {
					recursive = true
				}
			} else if valStr != "" {
				hasFilter = true
			}
		case "include_hidden", "show_hidden", "hidden", "all", "dot", "dotfiles":
			if b, ok := raw.(bool); ok {
				includeHidden = b
			} else if valStr != "" {
				hasFilter = true
			}
		case "long", "long_format", "details", "with_metadata":
			if b, ok := raw.(bool); ok {
				longFormat = b
			} else if valStr != "" {
				hasFilter = true
			}
		default:
			// Any unrecognized filter/pagination/pattern argument restricts to exact-key matching.
			if valStr != "" {
				hasFilter = true
			}
		}
		if valStr != "" {
			parts = append(parts, lk+"="+valStr)
		}
	}

	root, disp := normalizeDirListRoot(rawPath, cwdVal)
	key := normTool + ":" + root
	if len(parts) > 0 {
		key = key + "\x00" + strings.Join(parts, "\x00")
	}
	overlapRoot := root
	if hasFilter {
		overlapRoot = ""
	}
	return CommandTarget{
		Kind:          CmdKindDirList,
		Key:           key,
		RawCmd:        sanitizeCmdDisplay(normTool + " " + disp),
		Root:          overlapRoot,
		RootDisp:      disp,
		Recursive:     recursive,
		MaxDepth:      maxDepth,
		IncludeHidden: includeHidden,
		LongFormat:    longFormat,
	}, true
}

func normalizeDedicatedGitDiffToolName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return ""
	}
	if idx := strings.LastIndex(lower, "__"); idx >= 0 {
		lower = lower[idx+2:]
	} else if idx := strings.LastIndexByte(lower, '.'); idx >= 0 {
		lower = lower[idx+1:]
	}
	if lower == "git_diff" {
		return lower
	}
	return ""
}

// ParseDedicatedGitDiffTarget normalizes MCP `git_diff` tool invocations into
// CommandTarget{Kind: CmdKindGitDiff}.
func ParseDedicatedGitDiffTarget(toolName string, args map[string]any) (CommandTarget, bool) {
	normTool := normalizeDedicatedGitDiffToolName(toolName)
	if normTool == "" {
		return CommandTarget{}, false
	}
	repoPath := ""
	staged := false
	plainWorkingTree := true
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		raw := args[k]
		if raw == nil {
			continue
		}
		lk := strings.ToLower(strings.TrimSpace(k))
		valStr := formatCompactArgValue(raw)
		switch lk {
		case "repo_path", "repopath", "cwd", "workdir", "working_directory", "repository":
			if valStr != "" {
				repoPath = valStr
			}
		case "staged", "cached":
			if b, ok := raw.(bool); ok {
				staged = b
			} else if valStr != "" {
				plainWorkingTree = false
			}
		case "path", "paths", "file", "files", "file_path", "filepath":
			// Path-scoped working-tree/staged diff remains eligible for plain partial hunk folding.
		default:
			// Rev/range/commit/base/head/ref/context args MUST NOT overlap plain working-tree diffs.
			if valStr != "" {
				plainWorkingTree = false
			}
		}
		if valStr != "" {
			parts = append(parts, lk+"="+valStr)
		}
	}
	root := ""
	if plainWorkingTree {
		root, _ = normalizeDirListRoot(repoPath, "")
	}
	key := "git diff"
	if len(parts) > 0 {
		key = normTool + ":" + strings.Join(parts, "\x00")
	}
	return CommandTarget{
		Kind:   CmdKindGitDiff,
		Key:    key,
		RawCmd: sanitizeCmdDisplay("git diff"),
		Root:   root,
		Staged: staged,
	}, true
}

// ---- Directory Listing Supersession Formatting & Overlap Matching ----

func canDirListSupersede(older, newer CommandTarget) bool {
	if older.Kind != CmdKindDirList || newer.Kind != CmdKindDirList {
		return false
	}
	if older.Key != "" && older.Key == newer.Key {
		return true
	}
	if newer.Truncated || older.Root == "" || newer.Root == "" {
		return false
	}
	if !isDirRootAncestorOrSame(newer.Root, older.Root) {
		return false
	}
	if newer.TypeFilter != "" && newer.TypeFilter != older.TypeFilter {
		return false
	}
	if older.IncludeHidden && !newer.IncludeHidden {
		return false
	}
	if older.LongFormat && !newer.LongFormat {
		return false
	}
	if newer.Root == older.Root {
		if newer.Recursive {
			if newer.MaxDepth == 0 {
				return true
			}
			if !older.Recursive {
				return true
			}
			return older.MaxDepth > 0 && newer.MaxDepth >= older.MaxDepth
		}
		return !older.Recursive
	}
	// Strict parent root must be unlimited recursive to safely supersede a subdirectory listing.
	return newer.Recursive && newer.MaxDepth == 0
}

func countDirListEntries(body string) int {
	lines := strings.Split(cleanToolResultANSIAndCR(body), "\n")
	count := 0
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if i == 0 && (t == "." || strings.HasPrefix(t, "total ")) {
			continue
		}
		if strings.HasPrefix(t, "total ") && len(t) > 6 && isAllASCIIDigits(strings.TrimSpace(t[6:])) {
			continue
		}
		if strings.Contains(t, " directories, ") && strings.HasSuffix(t, " files") {
			continue
		}
		if strings.Contains(t, " directory, ") && (strings.HasSuffix(t, " file") || strings.HasSuffix(t, " files")) {
			continue
		}
		count++
	}
	return count
}

func tryBuildDirListSupersedeFold(olderIdx int, older CommandTurn, newerIdx int, newer CommandTurn) (CommandSupersedeFold, bool) {
	if !isCrossTurnCommand(older, newer, olderIdx, newerIdx) {
		return CommandSupersedeFold{}, false
	}
	if !canDirListSupersede(older.Target, newer.Target) {
		return CommandSupersedeFold{}, false
	}
	if len(older.Text) < MinCmdSupersedeBytes || len(older.Text) > maxCmdSupersedeScanBytes {
		return CommandSupersedeFold{}, false
	}
	if containsAlreadySupersededCmdMarker(older.Text) || looksLikeCmdToolInvocationError(older.Text, older.Target.Kind) {
		return CommandSupersedeFold{}, false
	}
	if containsAlreadySupersededCmdMarker(newer.Text) || looksLikeCmdToolInvocationError(newer.Text, newer.Target.Kind) {
		return CommandSupersedeFold{}, false
	}
	body, trailer := splitCmdXMLTrailer(older.Text)
	entries := countDirListEntries(body)
	rootDisp := older.Target.RootDisp
	if rootDisp == "" {
		rootDisp = older.Target.Root
	}
	if rootDisp == "" {
		rootDisp = "."
	}
	stub := fmt.Sprintf("[superseded directory listing: %s, %d entries — see latest turn]", rootDisp, entries)
	if trailer != "" {
		stub = stub + "\n" + trailer
	}
	if !passesCmdSupersedeSavingsGate(len(older.Text), len(stub)) {
		return CommandSupersedeFold{}, false
	}
	return CommandSupersedeFold{
		TurnIdx:       olderIdx,
		AnchorTurnIdx: newerIdx,
		Target:        older.Target,
		Summary:       fmt.Sprintf("%s (%d entries)", rootDisp, entries),
		SavedBytes:    len(older.Text) - len(stub),
		Rewritten:     stub,
	}, true
}

// ---- Overlapping `git diff` Per-File Hunk Folding ----

type gitDiffFileSection struct {
	file  string
	hunks int
	lines int
	raw   string
}

func parseDiffGitHeaderFilePath(line string) string {
	if !strings.HasPrefix(line, "diff --git ") {
		return ""
	}
	rest := strings.TrimSpace(line[len("diff --git "):])
	if rest == "" {
		return ""
	}
	// Standard unquoted format: `a/<path> b/<path>`
	if strings.HasPrefix(rest, "a/") {
		if idx := strings.LastIndex(rest, " b/"); idx > 0 {
			return strings.TrimSpace(rest[idx+3:])
		}
	}
	// Quoted paths with spaces: `"a/foo bar.go" "b/foo bar.go"`
	if strings.HasPrefix(rest, `"a/`) {
		if idx := strings.LastIndex(rest, ` "b/`); idx > 0 {
			p := strings.TrimSuffix(strings.TrimSpace(rest[idx+4:]), `"`)
			if p != "" {
				return p
			}
		}
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		return strings.TrimPrefix(strings.Trim(fields[len(fields)-1], `"`), "b/")
	}
	return ""
}

func parseGitDiffFileSections(body string) (preamble string, sections []gitDiffFileSection, ok bool) {
	if !strings.Contains(body, "diff --git ") {
		return "", nil, false
	}
	lines := strings.Split(body, "\n")
	var preLines []string
	curStart := -1
	curFile := ""

	flushSection := func(end int) {
		if curStart < 0 || curFile == "" || end <= curStart {
			return
		}
		secLines := lines[curStart:end]
		hunks := 0
		for _, l := range secLines {
			if strings.HasPrefix(l, "@@ ") || l == "@@" {
				hunks++
			}
		}
		lineCount := len(secLines)
		for lineCount > 1 && secLines[lineCount-1] == "" {
			lineCount--
		}
		sections = append(sections, gitDiffFileSection{
			file:  curFile,
			hunks: hunks,
			lines: lineCount,
			raw:   strings.Join(secLines, "\n"),
		})
	}

	for i, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "diff --git ") {
			flushSection(i)
			curStart = i
			curFile = parseDiffGitHeaderFilePath(line)
			continue
		}
		if curStart < 0 {
			preLines = append(preLines, rawLine)
		}
	}
	flushSection(len(lines))
	if len(sections) == 0 {
		return "", nil, false
	}
	if len(preLines) > 0 {
		preamble = strings.Join(preLines, "\n")
	}
	return preamble, sections, true
}

func gitDiffScopeKey(tgt CommandTarget) string {
	stagedFlag := "0"
	if tgt.Staged {
		stagedFlag = "1"
	}
	return tgt.Root + "\x00staged=" + stagedFlag
}

func tryFoldOverlappingGitDiff(olderIdx int, older CommandTurn, newerFiles map[string]int, turns []CommandTurn) (CommandSupersedeFold, bool) {
	if len(older.Text) < MinCmdSupersedeBytes || len(older.Text) > maxCmdSupersedeScanBytes {
		return CommandSupersedeFold{}, false
	}
	if containsForbiddenBabelMarker(older.Text) || looksLikeCmdToolInvocationError(older.Text, older.Target.Kind) {
		return CommandSupersedeFold{}, false
	}
	body, trailer := splitCmdXMLTrailer(older.Text)
	preamble, sections, ok := parseGitDiffFileSections(body)
	if !ok || len(sections) == 0 {
		return CommandSupersedeFold{}, false
	}

	var outParts []string
	if preamble != "" {
		outParts = append(outParts, preamble)
	}
	foldedFiles := 0
	foldedOrigBytes := 0
	foldedNewBytes := 0
	anchorIdx := -1
	var foldedNames []string

	for _, sec := range sections {
		newerIdx, seen := newerFiles[sec.file]
		if seen && isCrossTurnCommand(older, turns[newerIdx], olderIdx, newerIdx) {
			stub := fmt.Sprintf("[superseded git diff for %s: %d hunks / %d lines — updated in later turn]", sec.file, sec.hunks, sec.lines)
			if len(stub) < len(sec.raw) {
				outParts = append(outParts, stub)
				foldedFiles++
				foldedOrigBytes += len(sec.raw)
				foldedNewBytes += len(stub)
				if anchorIdx < 0 || newerIdx > anchorIdx {
					anchorIdx = newerIdx
				}
				if len(foldedNames) < 3 {
					foldedNames = append(foldedNames, sec.file)
				}
				continue
			}
		}
		outParts = append(outParts, sec.raw)
	}

	if foldedFiles == 0 {
		return CommandSupersedeFold{}, false
	}
	rewritten := strings.Join(outParts, "\n")
	if trailer != "" {
		rewritten = rewritten + "\n" + trailer
	}
	saved := len(older.Text) - len(rewritten)
	foldedSaved := foldedOrigBytes - foldedNewBytes
	if saved <= 0 || foldedSaved < 80 || foldedSaved*100 < foldedOrigBytes*30 {
		return CommandSupersedeFold{}, false
	}
	return CommandSupersedeFold{
		TurnIdx:       olderIdx,
		AnchorTurnIdx: anchorIdx,
		Target:        older.Target,
		Summary:       "git diff folded: " + strings.Join(foldedNames, ", "),
		SavedBytes:    saved,
		Rewritten:     rewritten,
	}, true
}

func tryBuildCommandSupersedeFold(olderIdx int, older CommandTurn, newerIdx int, newer CommandTurn) (CommandSupersedeFold, bool) {
	if !isCrossTurnCommand(older, newer, olderIdx, newerIdx) {
		return CommandSupersedeFold{}, false
	}
	if older.Target.Kind == "" || older.Target.Key == "" ||
		older.Target.Kind != newer.Target.Kind || older.Target.Key != newer.Target.Key {
		return CommandSupersedeFold{}, false
	}
	if len(older.Text) < MinCmdSupersedeBytes || len(older.Text) > maxCmdSupersedeScanBytes {
		return CommandSupersedeFold{}, false
	}
	if containsAlreadySupersededCmdMarker(older.Text) || looksLikeCmdToolInvocationError(older.Text, older.Target.Kind) {
		return CommandSupersedeFold{}, false
	}
	if containsAlreadySupersededCmdMarker(newer.Text) || looksLikeCmdToolInvocationError(newer.Text, newer.Target.Kind) {
		return CommandSupersedeFold{}, false
	}
	stub, summary := formatSupersededCommandStub(older, newer)
	if !passesCmdSupersedeSavingsGate(len(older.Text), len(stub)) {
		return CommandSupersedeFold{}, false
	}
	return CommandSupersedeFold{
		TurnIdx:       olderIdx,
		AnchorTurnIdx: newerIdx,
		Target:        older.Target,
		Summary:       summary,
		SavedBytes:    len(older.Text) - len(stub),
		Rewritten:     stub,
	}, true
}

func resolveCommandSupersedeIndices(turns []CommandTurn, indices []int, skip, protectedAnchor []bool) CommandSupersedeResult {
	res := CommandSupersedeResult{
		Rewritten:  make(map[int]string),
		FoldByTurn: make(map[int]CommandSupersedeFold),
	}
	if len(indices) < 2 {
		return res
	}

	newestByKey := make(map[cmdSupersedeKey]int, len(indices))
	var newerDirListIndices []int
	newerDiffFilesByScope := make(map[string]map[string]int)

	for p := len(indices) - 1; p >= 0; p-- {
		idx := indices[p]
		turn := turns[idx]
		if turn.Target.Kind == "" || turn.Target.Key == "" {
			continue
		}
		if containsForbiddenBabelMarker(turn.Text) || looksLikeCmdToolInvocationError(turn.Text, turn.Target.Kind) {
			continue
		}

		isSkipped := turn.Skip || (idx < len(skip) && skip[idx])
		isProt := turn.ProtectedAnchor || (idx < len(protectedAnchor) && protectedAnchor[idx])
		canMutate := turn.Mutable && !isSkipped && !isProt

		// 1) Directory listing / tree supersession (exact key OR same/parent root overlap).
		if turn.Target.Kind == CmdKindDirList {
			if strings.Contains(turn.Text, "[superseded directory listing:") {
				continue
			}
			folded := false
			if canMutate {
				for _, newerIdx := range newerDirListIndices {
					if fold, ok := tryBuildDirListSupersedeFold(idx, turn, newerIdx, turns[newerIdx]); ok {
						res.Rewritten[idx] = fold.Rewritten
						res.Folds = append(res.Folds, fold)
						res.FoldByTurn[idx] = fold
						folded = true
						break
					}
				}
			}
			if !folded {
				newerDirListIndices = append(newerDirListIndices, idx)
			}
			continue
		}

		// 2) Overlapping `git diff` per-file hunk folding (plain working-tree/staged diffs only, preserving non-overlapping files verbatim!).
		if turn.Target.Kind == CmdKindGitDiff && turn.Target.Root != "" {
			scope := gitDiffScopeKey(turn.Target)
			foldedPartial := false
			if canMutate {
				if seenFiles := newerDiffFilesByScope[scope]; len(seenFiles) > 0 {
					if fold, ok := tryFoldOverlappingGitDiff(idx, turn, seenFiles, turns); ok {
						res.Rewritten[idx] = fold.Rewritten
						res.Folds = append(res.Folds, fold)
						res.FoldByTurn[idx] = fold
						foldedPartial = true
					}
				}
			}
			// Register non-truncated diff files so even older turns can fold against them.
			if !turn.Target.Truncated && strings.Contains(turn.Text, "diff --git ") {
				body, _ := splitCmdXMLTrailer(turn.Text)
				if _, secs, okSec := parseGitDiffFileSections(body); okSec {
					if newerDiffFilesByScope[scope] == nil {
						newerDiffFilesByScope[scope] = make(map[string]int, len(secs))
					}
					for _, sec := range secs {
						if _, exists := newerDiffFilesByScope[scope][sec.file]; !exists {
							newerDiffFilesByScope[scope][sec.file] = idx
						}
					}
				}
			}
			if foldedPartial {
				continue
			}
			// Fall through to exact-key supersession (e.g. newer empty clean `git diff` or `--stat` rerun).
		}

		// 3) Standard exact-key read-only command supersession.
		k := cmdSupersedeKey{kind: turn.Target.Kind, key: turn.Target.Key}
		if newerIdx, exists := newestByKey[k]; exists {
			if canMutate {
				if fold, ok := tryBuildCommandSupersedeFold(idx, turn, newerIdx, turns[newerIdx]); ok {
					res.Rewritten[idx] = fold.Rewritten
					res.Folds = append(res.Folds, fold)
					res.FoldByTurn[idx] = fold
				}
			}
			continue
		}
		newestByKey[k] = idx
	}

	sort.Slice(res.Folds, func(i, j int) bool {
		return res.Folds[i].TurnIdx < res.Folds[j].TurnIdx
	})
	return res
}

// CommandEpochSupersedeResolver resolves same-epoch command supersession strictly
// within each committed epoch ep so earlier committed epochs (< ep) and uncommitted /
// keep_recent turns are NEVER mutated or cross-referenced (100% prompt-cache safe).
type CommandEpochSupersedeResolver struct {
	turns            []CommandTurn
	committedByEpoch map[int][]int
	epochNums        []int
}

// NewCommandEpochSupersedeResolver constructs a per-epoch resolver over command turns.
func NewCommandEpochSupersedeResolver(turns []CommandTurn) *CommandEpochSupersedeResolver {
	r := &CommandEpochSupersedeResolver{
		turns:            turns,
		committedByEpoch: make(map[int][]int),
	}
	if len(turns) < 2 {
		return r
	}
	countsByEpoch := make(map[int]map[cmdSupersedeKey]int)
	dirListByEpoch := make(map[int]int)
	gitDiffByEpoch := make(map[int]int)
	for i, turn := range turns {
		if turn.Skip || turn.Epoch <= 0 || turn.Target.Kind == "" || turn.Target.Key == "" {
			continue
		}
		if _, exists := r.committedByEpoch[turn.Epoch]; !exists {
			r.epochNums = append(r.epochNums, turn.Epoch)
		}
		r.committedByEpoch[turn.Epoch] = append(r.committedByEpoch[turn.Epoch], i)
		if countsByEpoch[turn.Epoch] == nil {
			countsByEpoch[turn.Epoch] = make(map[cmdSupersedeKey]int)
		}
		countsByEpoch[turn.Epoch][cmdSupersedeKey{kind: turn.Target.Kind, key: turn.Target.Key}]++
		if turn.Target.Kind == CmdKindDirList {
			dirListByEpoch[turn.Epoch]++
		} else if turn.Target.Kind == CmdKindGitDiff {
			gitDiffByEpoch[turn.Epoch]++
		}
	}
	hasAnyPair := false
	for ep, m := range countsByEpoch {
		if dirListByEpoch[ep] >= 2 || gitDiffByEpoch[ep] >= 2 {
			hasAnyPair = true
			break
		}
		for _, c := range m {
			if c >= 2 {
				hasAnyPair = true
				break
			}
		}
		if hasAnyPair {
			break
		}
	}
	if !hasAnyPair {
		r.epochNums = nil
		r.committedByEpoch = nil
		return r
	}
	sort.Ints(r.epochNums)
	return r
}

// Epochs returns the sorted ascending list of committed epochs containing candidate runs.
func (r *CommandEpochSupersedeResolver) Epochs() []int {
	if r == nil {
		return nil
	}
	return r.epochNums
}

// UpdateTurnText updates a turn's text in place (e.g. when code-block dedup only
// folded a trailing XML tag without touching the command body).
func (r *CommandEpochSupersedeResolver) UpdateTurnText(turnIdx int, text string) {
	if r == nil || turnIdx < 0 || turnIdx >= len(r.turns) {
		return
	}
	r.turns[turnIdx].Text = text
}

// ResolveEpoch collapses older mutable command outputs within committed epoch ep
// that were re-executed later in the SAME epoch ep.
func (r *CommandEpochSupersedeResolver) ResolveEpoch(ep int, skip, protectedAnchor []bool) CommandSupersedeResult {
	if r == nil || len(r.committedByEpoch) == 0 {
		return CommandSupersedeResult{
			Rewritten:  make(map[int]string),
			FoldByTurn: make(map[int]CommandSupersedeFold),
		}
	}
	return resolveCommandSupersedeIndices(r.turns, r.committedByEpoch[ep], skip, protectedAnchor)
}

// ResolveCommandSupersedes runs cross-turn command/test/git/grep/dir-listing supersession in
// either prompt-cache-safe epoch mode (epochMode=true, strictly same-epoch only) or
// aggressive mode (epochMode=false, walking newest -> oldest across ALL turns
// including protected keep_recent anchors).
func ResolveCommandSupersedes(turns []CommandTurn, epochMode bool) CommandSupersedeResult {
	res := CommandSupersedeResult{
		Rewritten:  make(map[int]string),
		FoldByTurn: make(map[int]CommandSupersedeFold),
	}
	if len(turns) < 2 {
		return res
	}
	if epochMode {
		r := NewCommandEpochSupersedeResolver(turns)
		for _, ep := range r.Epochs() {
			epRes := r.ResolveEpoch(ep, nil, nil)
			for idx, rw := range epRes.Rewritten {
				res.Rewritten[idx] = rw
			}
			for _, f := range epRes.Folds {
				res.Folds = append(res.Folds, f)
				res.FoldByTurn[f.TurnIdx] = f
			}
		}
		return res
	}

	allIndices := make([]int, len(turns))
	for i := range turns {
		allIndices[i] = i
	}
	return resolveCommandSupersedeIndices(turns, allIndices, nil, nil)
}
