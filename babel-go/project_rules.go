package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	projectRulesSchemaVersion   = "babel-rules-v1"
	projectRulesFileName        = ".babelrules.json"
	projectIgnoreFileName       = ".babelignore"
	projectRulesMaxFileBytes    = 64 * 1024 // 64 KiB
	projectIgnoreMaxFileBytes   = 32 * 1024 // 32 KiB
	projectRulesMaxRuleCount    = 64
	projectRulesMaxPatternCount = 128
	projectRulesMaxNameRunes    = 128
	projectRulesMaxPatternRunes = 256
	projectRulesMaxErrorRunes   = 240

	projectRuleActionPreserve    = "preserve"
	projectRuleActionSkipDistill = "skip_distill"
	projectRuleActionSkeleton    = "skeleton"
	projectRuleActionAggressive  = "aggressive"
)

// ProjectRule declares one workspace compression rule in .babelrules.json.
type ProjectRule struct {
	Name      string `json:"name"`
	MatchPath string `json:"match_path,omitempty"`
	MatchTool string `json:"match_tool,omitempty"`
	MatchRole string `json:"match_role,omitempty"`
	Action    string `json:"action"`
}

// ProjectRulesStatus is the read-only status snapshot returned by GET /api/rules
// and `babel rules show`. Slice fields are always non-nil in JSON.
type ProjectRulesStatus struct {
	WorkspaceDir   string        `json:"workspace_dir"`
	RulesFile      string        `json:"rules_file,omitempty"`
	RulesLoaded    bool          `json:"rules_loaded"`
	IgnoreFile     string        `json:"ignore_file,omitempty"`
	IgnoreLoaded   bool          `json:"ignore_loaded"`
	PreservePaths  []string      `json:"preserve_paths"`
	IgnorePatterns []string      `json:"ignore_patterns"`
	Rules          []ProjectRule `json:"rules"`
	Error          string        `json:"error,omitempty"`
}

type projectRulesFilePayload struct {
	SchemaVersion string        `json:"schema_version"`
	PreservePaths []string      `json:"preserve_paths"`
	Rules         []ProjectRule `json:"rules"`
}

type projectRulesFileStatSig struct {
	exists      bool
	isSymlink   bool
	isRegular   bool
	size        int64
	modTimeNano int64
	statErr     string
}

type compiledPathGlob struct {
	raw          string
	matchAny     bool
	basenameOnly bool
	singlePat    string
	segs         []string
}

type compiledProjectRule struct {
	name           string
	action         string
	hasPath        bool
	pathMatcher    compiledPathGlob
	hasTool        bool
	matchToolLower string
	hasRole        bool
	matchRoleLower string
}

type projectRulesSnapshot struct {
	envDir             string
	workspaceDirRaw    string
	workspacePrefixes  []string // slash-normalized prefixes without trailing "/" for stripping abs paths
	rulesSig           projectRulesFileStatSig
	ignoreSig          projectRulesFileStatSig
	status             ProjectRulesStatus
	ignoreMatchers     []compiledPathGlob
	preserveMatchers   []compiledPathGlob
	compiledRules      []compiledProjectRule
	hasAnyRules        bool
}

type projectRulesCache struct {
	mu                sync.Mutex
	snap              atomic.Pointer[projectRulesSnapshot]
	lastCheckUnixNano atomic.Int64
}

var (
	projectRulesGlobal         projectRulesCache
	projectRulesReloadInterval = 250 * time.Millisecond
	projectRulesNow            = time.Now
)

// resetProjectRulesCache clears the in-memory hot-reload cache (used by isolateProxyState and tests).
func resetProjectRulesCache() {
	projectRulesGlobal.mu.Lock()
	projectRulesGlobal.snap.Store(nil)
	projectRulesGlobal.lastCheckUnixNano.Store(0)
	projectRulesGlobal.mu.Unlock()
}

// evaluateProjectRuleForPath evaluates workspace .babelignore / .babelrules.json rules
// for a given (filePath, toolName, role).
// Priority: .babelignore and preserve_paths ALWAYS run first with action "preserve",
// followed by rules[] in declaration order.
func evaluateProjectRuleForPath(filePath, toolName, role string) (action, ruleName string, matched bool) {
	snap := getProjectRulesSnapshot()
	if snap == nil || !snap.hasAnyRules {
		return "", "", false
	}
	return snap.evaluate(filePath, toolName, role)
}

// snapshotProjectRulesStatus returns a defensive copy of the current workspace rules status.
func snapshotProjectRulesStatus() ProjectRulesStatus {
	snap := getProjectRulesSnapshot()
	if snap == nil {
		return emptyProjectRulesStatus("")
	}
	return cloneProjectRulesStatus(snap.status)
}

// handleAPIRules serves GET /api/rules (strictly read-only, auth-gated, no-store,
// never accepting arbitrary directory query parameters).
func handleAPIRules(w http.ResponseWriter, r *http.Request) {
	if !authorizeAPIAuthToken(r) {
		writeUnauthorizedAPI(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Vary", "Authorization, X-Babel-Auth-Token")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 GET"})
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(snapshotProjectRulesStatus())
}

func emptyProjectRulesStatus(displayDir string) ProjectRulesStatus {
	return ProjectRulesStatus{
		WorkspaceDir:   displayDir,
		PreservePaths:  make([]string, 0),
		IgnorePatterns: make([]string, 0),
		Rules:          make([]ProjectRule, 0),
	}
}

func cloneProjectRulesStatus(in ProjectRulesStatus) ProjectRulesStatus {
	out := in
	out.PreservePaths = make([]string, len(in.PreservePaths))
	copy(out.PreservePaths, in.PreservePaths)
	out.IgnorePatterns = make([]string, len(in.IgnorePatterns))
	copy(out.IgnorePatterns, in.IgnorePatterns)
	out.Rules = make([]ProjectRule, len(in.Rules))
	copy(out.Rules, in.Rules)
	return out
}

func getProjectRulesSnapshot() *projectRulesSnapshot {
	nowNano := projectRulesNow().UnixNano()
	envDir := strings.TrimSpace(os.Getenv("BABEL_RULES_DIR"))
	intervalNano := int64(projectRulesReloadInterval)
	if snap := projectRulesGlobal.snap.Load(); snap != nil && snap.envDir == envDir {
		lastCheck := projectRulesGlobal.lastCheckUnixNano.Load()
		if lastCheck > 0 && nowNano-lastCheck < intervalNano {
			return snap
		}
	}

	projectRulesGlobal.mu.Lock()
	defer projectRulesGlobal.mu.Unlock()

	nowNano = projectRulesNow().UnixNano()
	envDir = strings.TrimSpace(os.Getenv("BABEL_RULES_DIR"))
	cur := projectRulesGlobal.snap.Load()
	if cur != nil && cur.envDir == envDir {
		lastCheck := projectRulesGlobal.lastCheckUnixNano.Load()
		if lastCheck > 0 && nowNano-lastCheck < intervalNano {
			return cur
		}
	}

	wsDir, wsErr := resolveProjectRulesWorkspaceDir(envDir)
	if wsErr != nil {
		errStatus := emptyProjectRulesStatus("")
		errStatus.Error = sanitizeProjectRulesError(wsErr.Error(), "")
		next := &projectRulesSnapshot{
			envDir: envDir,
			status: errStatus,
		}
		projectRulesGlobal.snap.Store(next)
		projectRulesGlobal.lastCheckUnixNano.Store(nowNano)
		return next
	}

	rulesPath := filepath.Join(wsDir, projectRulesFileName)
	ignorePath := filepath.Join(wsDir, projectIgnoreFileName)
	rulesSig := statProjectRulesFile(rulesPath)
	ignoreSig := statProjectRulesFile(ignorePath)

	if cur != nil &&
		cur.envDir == envDir &&
		cur.workspaceDirRaw == wsDir &&
		cur.rulesSig == rulesSig &&
		cur.ignoreSig == ignoreSig {
		projectRulesGlobal.lastCheckUnixNano.Store(nowNano)
		return cur
	}

	next := buildProjectRulesSnapshot(envDir, wsDir, rulesSig, ignoreSig)
	projectRulesGlobal.snap.Store(next)
	projectRulesGlobal.lastCheckUnixNano.Store(nowNano)
	return next
}

// loadProjectRulesFromDir loads rules freshly from a specific directory without touching
// the global hot-reload cache (used by CLI subcommands).
func loadProjectRulesFromDir(dir string) (*projectRulesSnapshot, error) {
	wsDir, err := resolveExplicitProjectRulesDir(dir)
	if err != nil {
		return nil, err
	}
	rulesSig := statProjectRulesFile(filepath.Join(wsDir, projectRulesFileName))
	ignoreSig := statProjectRulesFile(filepath.Join(wsDir, projectIgnoreFileName))
	return buildProjectRulesSnapshot("", wsDir, rulesSig, ignoreSig), nil
}

func resolveProjectRulesWorkspaceDir(envDir string) (string, error) {
	raw := strings.TrimSpace(envDir)
	if raw == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to resolve working directory: %w", err)
		}
		raw = wd
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("failed to resolve workspace directory: %w", err)
	}
	return filepath.Clean(abs), nil
}

func resolveExplicitProjectRulesDir(dir string) (string, error) {
	raw := strings.TrimSpace(dir)
	if raw == "" {
		wsDir, err := resolveProjectRulesWorkspaceDir(strings.TrimSpace(os.Getenv("BABEL_RULES_DIR")))
		if err != nil {
			return "", err
		}
		raw = wsDir
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("failed to resolve directory: %v", unwrapProjectRulesOSErr(err))
	}
	clean := filepath.Clean(abs)
	displayClean := redactProjectRulesPathForDisplay(clean)
	if err := verifyNoSymlinkAncestors(clean, displayClean); err != nil {
		return "", fmt.Errorf("%s", sanitizeProjectRulesError(err.Error(), ""))
	}
	linfo, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("%s: %v", displayClean, unwrapProjectRulesOSErr(err))
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		if !isAllowedOSSymlinkPrefix(clean) {
			return "", fmt.Errorf("%s: refusing to follow symlink directory", displayClean)
		}
		info, statErr := os.Stat(clean)
		if statErr != nil {
			return "", fmt.Errorf("%s: %v", displayClean, unwrapProjectRulesOSErr(statErr))
		}
		linfo = info
	}
	if !linfo.IsDir() {
		return "", fmt.Errorf("%s: path is not a directory", displayClean)
	}
	return clean, nil
}

func statProjectRulesFile(path string) projectRulesFileStatSig {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return projectRulesFileStatSig{exists: false}
		}
		return projectRulesFileStatSig{
			exists:  true,
			statErr: err.Error(),
		}
	}
	mode := info.Mode()
	return projectRulesFileStatSig{
		exists:      true,
		isSymlink:   mode&os.ModeSymlink != 0,
		isRegular:   mode.IsRegular(),
		size:        info.Size(),
		modTimeNano: info.ModTime().UnixNano(),
	}
}

func buildProjectRulesSnapshot(envDir, wsDir string, rulesSig, ignoreSig projectRulesFileStatSig) *projectRulesSnapshot {
	displayDir := redactProjectRulesPathForDisplay(wsDir)
	status := emptyProjectRulesStatus(displayDir)
	snap := &projectRulesSnapshot{
		envDir:            envDir,
		workspaceDirRaw:   wsDir,
		workspacePrefixes: buildWorkspaceStripPrefixes(wsDir),
		rulesSig:          rulesSig,
		ignoreSig:         ignoreSig,
	}

	var errParts []string

	// 1. Load optional .babelignore (max 32KB).
	if ignoreSig.exists {
		ignorePath := filepath.Join(wsDir, projectIgnoreFileName)
		data, err := readProjectRulesRegularFile(ignorePath, projectIgnoreFileName, projectIgnoreMaxFileBytes)
		if err != nil {
			errParts = append(errParts, sanitizeProjectRulesError(err.Error(), wsDir))
		} else {
			patterns, matchers, parseErr := parseProjectIgnoreFile(data)
			if parseErr != nil {
				errParts = append(errParts, sanitizeProjectRulesError(parseErr.Error(), wsDir))
			} else {
				status.IgnoreFile = projectIgnoreFileName
				status.IgnoreLoaded = true
				status.IgnorePatterns = patterns
				snap.ignoreMatchers = matchers
			}
		}
	}

	// 2. Load optional .babelrules.json (max 64KB).
	if rulesSig.exists {
		rulesPath := filepath.Join(wsDir, projectRulesFileName)
		data, err := readProjectRulesRegularFile(rulesPath, projectRulesFileName, projectRulesMaxFileBytes)
		if err != nil {
			errParts = append(errParts, sanitizeProjectRulesError(err.Error(), wsDir))
		} else {
			preservePaths, preserveMatchers, rules, compiledRules, parseErr := parseProjectRulesJSON(data)
			if parseErr != nil {
				errParts = append(errParts, sanitizeProjectRulesError(parseErr.Error(), wsDir))
			} else {
				status.RulesFile = projectRulesFileName
				status.RulesLoaded = true
				status.PreservePaths = preservePaths
				status.Rules = rules
				snap.preserveMatchers = preserveMatchers
				snap.compiledRules = compiledRules
			}
		}
	}

	if len(errParts) > 0 {
		status.Error = sanitizeProjectRulesError(strings.Join(errParts, "; "), wsDir)
	}
	snap.status = status
	snap.hasAnyRules = len(snap.ignoreMatchers) > 0 || len(snap.preserveMatchers) > 0 || len(snap.compiledRules) > 0
	return snap
}

func unwrapProjectRulesOSErr(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err
	}
	return err
}

func readProjectRulesRegularFile(fullPath, displayName string, maxBytes int64) ([]byte, error) {
	linfo, err := os.Lstat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("%s: stat failed: %v", displayName, unwrapProjectRulesOSErr(err))
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s: refusing to follow symlink", displayName)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: only regular files are allowed", displayName)
	}
	if linfo.Size() > maxBytes {
		return nil, fmt.Errorf("%s: file exceeds %d byte limit", displayName, maxBytes)
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("%s: open failed: %v", displayName, unwrapProjectRulesOSErr(err))
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: stat failed: %v", displayName, unwrapProjectRulesOSErr(err))
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, fmt.Errorf("%s: file changed or is not a regular file", displayName)
	}
	if finfo.Size() > maxBytes {
		return nil, fmt.Errorf("%s: file exceeds %d byte limit", displayName, maxBytes)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read failed: %v", displayName, unwrapProjectRulesOSErr(err))
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s: file exceeds %d byte limit", displayName, maxBytes)
	}
	return data, nil
}

func parseProjectIgnoreFile(raw []byte) ([]string, []compiledPathGlob, error) {
	clean, _ := stripUTF8BOMBytes(raw)
	if !utf8.Valid(clean) {
		return nil, nil, fmt.Errorf("%s: file must be valid UTF-8", projectIgnoreFileName)
	}
	content := strings.ReplaceAll(string(clean), "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	lines := strings.Split(content, "\n")

	patterns := make([]string, 0, min(len(lines), 16))
	matchers := make([]compiledPathGlob, 0, min(len(lines), 16))
	for idx, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if containsControlChars(line) {
			return nil, nil, fmt.Errorf("%s: line %d contains illegal control characters", projectIgnoreFileName, idx+1)
		}
		if len([]rune(line)) > projectRulesMaxPatternRunes {
			return nil, nil, fmt.Errorf("%s: line %d exceeds %d character limit", projectIgnoreFileName, idx+1, projectRulesMaxPatternRunes)
		}
		compiled, err := compilePathGlob(line)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: line %d invalid pattern: %v", projectIgnoreFileName, idx+1, err)
		}
		if len(patterns) >= projectRulesMaxPatternCount {
			return nil, nil, fmt.Errorf("%s: exceeds maximum of %d ignore patterns", projectIgnoreFileName, projectRulesMaxPatternCount)
		}
		patterns = append(patterns, line)
		matchers = append(matchers, compiled)
	}
	return patterns, matchers, nil
}

func parseProjectRulesJSON(raw []byte) ([]string, []compiledPathGlob, []ProjectRule, []compiledProjectRule, error) {
	clean, _ := stripUTF8BOMBytes(raw)
	if !utf8.Valid(clean) {
		return nil, nil, nil, nil, fmt.Errorf("%s: file must be valid UTF-8", projectRulesFileName)
	}
	trimmed := bytes.TrimSpace(clean)
	if len(trimmed) == 0 {
		return nil, nil, nil, nil, fmt.Errorf("%s: file is empty", projectRulesFileName)
	}
	if trimmed[0] != '{' {
		return nil, nil, nil, nil, fmt.Errorf("%s: root JSON value must be an object", projectRulesFileName)
	}

	var payload projectRulesFilePayload
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("%s: invalid JSON: %v", projectRulesFileName, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, nil, nil, nil, fmt.Errorf("%s: unexpected trailing JSON data", projectRulesFileName)
	}

	version := strings.TrimSpace(payload.SchemaVersion)
	if version != "" && version != projectRulesSchemaVersion {
		return nil, nil, nil, nil, fmt.Errorf("%s: unsupported schema_version %q (expected %q)", projectRulesFileName, version, projectRulesSchemaVersion)
	}

	if len(payload.PreservePaths) > projectRulesMaxPatternCount {
		return nil, nil, nil, nil, fmt.Errorf("%s: preserve_paths exceeds maximum of %d patterns", projectRulesFileName, projectRulesMaxPatternCount)
	}
	if len(payload.Rules) > projectRulesMaxRuleCount {
		return nil, nil, nil, nil, fmt.Errorf("%s: rules exceeds maximum of %d rules", projectRulesFileName, projectRulesMaxRuleCount)
	}

	preservePaths := make([]string, 0, len(payload.PreservePaths))
	preserveMatchers := make([]compiledPathGlob, 0, len(payload.PreservePaths))
	for idx, rawPat := range payload.PreservePaths {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			return nil, nil, nil, nil, fmt.Errorf("%s: preserve_paths[%d] must not be empty", projectRulesFileName, idx)
		}
		if containsControlChars(pat) {
			return nil, nil, nil, nil, fmt.Errorf("%s: preserve_paths[%d] contains illegal control characters", projectRulesFileName, idx)
		}
		if len([]rune(pat)) > projectRulesMaxPatternRunes {
			return nil, nil, nil, nil, fmt.Errorf("%s: preserve_paths[%d] exceeds %d character limit", projectRulesFileName, idx, projectRulesMaxPatternRunes)
		}
		compiled, err := compilePathGlob(pat)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("%s: preserve_paths[%d] invalid pattern: %v", projectRulesFileName, idx, err)
		}
		preservePaths = append(preservePaths, pat)
		preserveMatchers = append(preserveMatchers, compiled)
	}

	rules := make([]ProjectRule, 0, len(payload.Rules))
	compiledRules := make([]compiledProjectRule, 0, len(payload.Rules))
	for idx, rawRule := range payload.Rules {
		name := strings.TrimSpace(rawRule.Name)
		if name == "" {
			name = fmt.Sprintf("rule-%d", idx+1)
		}
		if containsControlChars(name) || len([]rune(name)) > projectRulesMaxNameRunes {
			return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d].name is invalid or exceeds %d characters", projectRulesFileName, idx, projectRulesMaxNameRunes)
		}

		action, ok := normalizeProjectRuleAction(rawRule.Action)
		if !ok {
			return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d] has unsupported action %q (allowed: preserve, skip_distill, skeleton, aggressive)", projectRulesFileName, idx, strings.TrimSpace(rawRule.Action))
		}

		matchPath := strings.TrimSpace(rawRule.MatchPath)
		matchTool := strings.TrimSpace(rawRule.MatchTool)
		matchRole := strings.TrimSpace(rawRule.MatchRole)
		if matchPath == "" && matchTool == "" && matchRole == "" {
			return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d] (%s) must specify at least one of match_path, match_tool, or match_role", projectRulesFileName, idx, name)
		}

		cr := compiledProjectRule{
			name:   name,
			action: action,
		}
		if matchPath != "" {
			if containsControlChars(matchPath) || len([]rune(matchPath)) > projectRulesMaxPatternRunes {
				return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d].match_path is invalid or exceeds %d characters", projectRulesFileName, idx, projectRulesMaxPatternRunes)
			}
			compiled, err := compilePathGlob(matchPath)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d].match_path invalid pattern: %v", projectRulesFileName, idx, err)
			}
			cr.hasPath = true
			cr.pathMatcher = compiled
		}
		if matchTool != "" {
			if containsControlChars(matchTool) || len([]rune(matchTool)) > projectRulesMaxPatternRunes {
				return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d].match_tool is invalid or exceeds %d characters", projectRulesFileName, idx, projectRulesMaxPatternRunes)
			}
			cr.hasTool = true
			cr.matchToolLower = strings.ToLower(matchTool)
		}
		if matchRole != "" {
			if containsControlChars(matchRole) || len([]rune(matchRole)) > projectRulesMaxPatternRunes {
				return nil, nil, nil, nil, fmt.Errorf("%s: rules[%d].match_role is invalid or exceeds %d characters", projectRulesFileName, idx, projectRulesMaxPatternRunes)
			}
			matchRole = strings.ToLower(matchRole)
			cr.hasRole = true
			cr.matchRoleLower = matchRole
		}

		rules = append(rules, ProjectRule{
			Name:      name,
			MatchPath: matchPath,
			MatchTool: matchTool,
			MatchRole: matchRole,
			Action:    action,
		})
		compiledRules = append(compiledRules, cr)
	}

	return preservePaths, preserveMatchers, rules, compiledRules, nil
}

func normalizeProjectRuleAction(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case projectRuleActionPreserve:
		return projectRuleActionPreserve, true
	case projectRuleActionSkipDistill:
		return projectRuleActionSkipDistill, true
	case projectRuleActionSkeleton:
		return projectRuleActionSkeleton, true
	case projectRuleActionAggressive:
		return projectRuleActionAggressive, true
	default:
		return "", false
	}
}

// ==================== Path Normalization & Glob Matching ====================

type normalizedProjectPath struct {
	valid            bool
	outsideWorkspace bool
	slashPath        string
	basename         string
	segs             []string
	inlineSegs       [16]string
}

func buildWorkspaceStripPrefixes(wsDir string) []string {
	clean := normalizeWorkspacePrefixSlash(wsDir)
	if clean == "" {
		return nil
	}
	prefixes := []string{clean}
	if resolved, err := filepath.EvalSymlinks(wsDir); err == nil && resolved != "" {
		resClean := normalizeWorkspacePrefixSlash(resolved)
		if resClean != "" && resClean != clean {
			prefixes = append(prefixes, resClean)
		}
	}
	// On macOS, also allow matching /private/var/... <-> /var/... if not already covered.
	if strings.HasPrefix(clean, "/private/") {
		alt := strings.TrimPrefix(clean, "/private")
		if alt != "" && !containsString(prefixes, alt) {
			prefixes = append(prefixes, alt)
		}
	} else if strings.HasPrefix(clean, "/var/") || strings.HasPrefix(clean, "/tmp/") {
		alt := "/private" + clean
		if !containsString(prefixes, alt) {
			prefixes = append(prefixes, alt)
		}
	}
	return prefixes
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func normalizeWorkspacePrefixSlash(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = collapseConsecutiveSlashes(s)
	// Keep root "/" or "C:/" cleanly; otherwise trim trailing "/".
	if len(s) > 1 && !(len(s) == 3 && isASCIILetter(s[0]) && s[1] == ':' && s[2] == '/') {
		s = strings.TrimRight(s, "/")
	}
	return s
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 2 && isASCIILetter(s[0]) && s[1] == ':'
}

func stripWorkspacePrefixFromSlash(slash string, prefixes []string) (string, bool) {
	if len(prefixes) == 0 {
		return slash, false
	}
	caseFold := runtime.GOOS == "windows"
	for _, pref := range prefixes {
		if pref == "" {
			continue
		}
		if pref == "/" {
			if strings.HasPrefix(slash, "/") {
				return strings.TrimLeft(slash, "/"), true
			}
			continue
		}
		if len(pref) == 3 && hasWindowsDrivePrefix(pref) && pref[2] == '/' {
			if len(slash) >= 3 && hasWindowsDrivePrefix(slash) && slash[2] == '/' &&
				strings.EqualFold(slash[:2], pref[:2]) {
				return strings.TrimLeft(slash[3:], "/"), true
			}
			continue
		}
		if len(slash) < len(pref) {
			continue
		}
		if len(slash) > len(pref) && slash[len(pref)] != '/' {
			continue
		}
		matched := false
		if caseFold {
			matched = strings.EqualFold(slash[:len(pref)], pref)
		} else if hasWindowsDrivePrefix(pref) && hasWindowsDrivePrefix(slash) {
			// Match drive letter case-insensitively even when testing Windows paths on Unix.
			matched = strings.EqualFold(slash[:2], pref[:2]) && slash[2:len(pref)] == pref[2:]
		} else {
			matched = slash[:len(pref)] == pref
		}
		if matched {
			if len(slash) == len(pref) {
				return "", true
			}
			return strings.TrimLeft(slash[len(pref)+1:], "/"), true
		}
	}
	return slash, false
}

func (s *projectRulesSnapshot) normalizePath(raw string) normalizedProjectPath {
	var out normalizedProjectPath
	s.normalizePathInto(raw, &out)
	return out
}

func (s *projectRulesSnapshot) normalizePathInto(raw string, out *normalizedProjectPath) {
	*out = normalizedProjectPath{}
	p := strings.TrimSpace(raw)
	if p == "" {
		return
	}

	// Fast path: clean relative ASCII/UTF-8 path with no backslashes, no leading '/',
	// no control chars, no drive colon, no "//", and no "." / ".." dot segments.
	if isAlreadyCleanRelativePath(p) {
		out.valid = true
		out.slashPath = p
		out.segs = splitSlashIntoBuf(p, &out.inlineSegs)
		if len(out.segs) > 0 {
			out.basename = out.segs[len(out.segs)-1]
		}
		return
	}

	// Strip control chars if any.
	if containsControlChars(p) {
		var b strings.Builder
		b.Grow(len(p))
		for _, r := range p {
			if unicode.IsControl(r) {
				continue
			}
			b.WriteRune(r)
		}
		p = strings.TrimSpace(b.String())
		if p == "" {
			return
		}
	}

	p = strings.ReplaceAll(p, "\\", "/")
	p = collapseConsecutiveSlashes(p)

	isAbs := strings.HasPrefix(p, "/") || hasWindowsDrivePrefix(p)
	if isAbs {
		// Clean absolute path first (resolving /a/b/../c) before workspace prefix comparison.
		p = cleanAbsSlashPath(p)
		if strings.HasPrefix(p, "/System/Volumes/Data/") {
			p = strings.TrimPrefix(p, "/System/Volumes/Data")
		}
		if stripped, ok := stripWorkspacePrefixFromSlash(p, s.workspacePrefixes); ok {
			p = stripped
			isAbs = false
		}
	}

	if isAbs {
		// Absolute path outside workspace: keep basename for basename-only patterns,
		// mark outsideWorkspace so workspace-relative patterns do not falsely match.
		out.outsideWorkspace = true
		p = strings.TrimRight(p, "/")
		if p == "" || (len(p) == 2 && hasWindowsDrivePrefix(p)) {
			return
		}
		out.valid = true
		out.slashPath = p
		trimForBase := p
		if hasWindowsDrivePrefix(trimForBase) {
			trimForBase = strings.TrimLeft(trimForBase[2:], "/")
		} else {
			trimForBase = strings.TrimLeft(trimForBase, "/")
		}
		if idx := strings.LastIndexByte(trimForBase, '/'); idx >= 0 {
			out.basename = trimForBase[idx+1:]
		} else {
			out.basename = trimForBase
		}
		return
	}

	// Clean relative path: resolve "." and "..", strip leading "./".
	rawSegs := splitSlashIntoBuf(p, &out.inlineSegs)
	cleaned := make([]string, 0, len(rawSegs))
	escaped := false
	for _, seg := range rawSegs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(cleaned) > 0 && cleaned[len(cleaned)-1] != ".." {
				cleaned = cleaned[:len(cleaned)-1]
			} else {
				escaped = true
				cleaned = append(cleaned, "..")
			}
			continue
		}
		cleaned = append(cleaned, seg)
	}
	if len(cleaned) == 0 {
		return
	}
	out.valid = true
	out.outsideWorkspace = escaped
	out.segs = cleaned
	out.slashPath = strings.Join(cleaned, "/")
	if last := cleaned[len(cleaned)-1]; last != ".." {
		out.basename = last
	}
}

func isAlreadyCleanRelativePath(p string) bool {
	if len(p) == 0 || p[0] == '/' || p[0] == '.' {
		return false
	}
	if hasWindowsDrivePrefix(p) {
		return false
	}
	prevSlash := false
	segStart := 0
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
		if c == 0xc2 && i+1 < len(p) && p[i+1] >= 0x80 && p[i+1] <= 0x9f {
			return false
		}
		if c == '/' {
			if prevSlash || i == len(p)-1 {
				return false
			}
			if isDotSegment(p[segStart:i]) {
				return false
			}
			prevSlash = true
			segStart = i + 1
		} else {
			prevSlash = false
		}
	}
	if isDotSegment(p[segStart:]) {
		return false
	}
	return true
}

func isDotSegment(seg string) bool {
	return seg == "." || seg == ".."
}

func cleanAbsSlashPath(p string) string {
	drive := ""
	rest := p
	if hasWindowsDrivePrefix(rest) {
		drive = rest[:2]
		rest = rest[2:]
	}
	rest = strings.TrimLeft(rest, "/")
	parts := strings.Split(rest, "/")
	stack := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		stack = append(stack, seg)
	}
	if drive != "" {
		return drive + "/" + strings.Join(stack, "/")
	}
	return "/" + strings.Join(stack, "/")
}

func splitSlashIntoBuf(p string, buf *[16]string) []string {
	n := 0
	start := 0
	var heapSegs []string
	for i := 0; i <= len(p); i++ {
		if i == len(p) || p[i] == '/' {
			if i > start {
				seg := p[start:i]
				if heapSegs != nil {
					heapSegs = append(heapSegs, seg)
				} else if n < len(buf) {
					buf[n] = seg
					n++
				} else {
					heapSegs = make([]string, n+1, n*2)
					copy(heapSegs, buf[:n])
					heapSegs[n] = seg
				}
			}
			start = i + 1
		}
	}
	if heapSegs != nil {
		return heapSegs
	}
	return buf[:n]
}

func compilePathGlob(raw string) (compiledPathGlob, error) {
	pat := strings.TrimSpace(raw)
	pat = strings.ReplaceAll(pat, "\\", "/")
	pat = collapseConsecutiveSlashes(pat)

	anchored := false
	if strings.HasPrefix(pat, "/") {
		anchored = true
		pat = strings.TrimLeft(pat, "/")
	}
	for strings.HasPrefix(pat, "./") {
		anchored = true
		pat = strings.TrimPrefix(pat, "./")
	}

	dirOnly := strings.HasSuffix(pat, "/")
	pat = strings.TrimRight(pat, "/")
	if pat == "" || pat == "." {
		return compiledPathGlob{}, fmt.Errorf("pattern must not be empty")
	}

	if pat == "**" {
		return compiledPathGlob{
			raw:      raw,
			matchAny: true,
		}, nil
	}

	hasSlash := strings.Contains(pat, "/")

	// Unanchored directory pattern without internal slash, e.g. "vendor/":
	// matches that directory anywhere in the workspace ("**/vendor/**").
	if dirOnly && !anchored && !hasSlash {
		return compiledPathGlob{
			raw:  raw,
			segs: []string{"**", pat, "**"},
		}, nil
	}

	// Unanchored basename-only pattern with no slash, e.g. "*.sql" or "LICENSE*":
	// matches the path's basename regardless of directory depth.
	if !anchored && !hasSlash && !dirOnly {
		return compiledPathGlob{
			raw:          raw,
			basenameOnly: true,
			singlePat:    pat,
		}, nil
	}

	rawSegs := strings.Split(pat, "/")
	segs := make([]string, 0, len(rawSegs)+1)
	for _, seg := range rawSegs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == "**" && len(segs) > 0 && segs[len(segs)-1] == "**" {
			continue
		}
		segs = append(segs, seg)
	}
	if dirOnly && (len(segs) == 0 || segs[len(segs)-1] != "**") {
		segs = append(segs, "**")
	}
	if len(segs) == 0 {
		return compiledPathGlob{}, fmt.Errorf("pattern must not be empty")
	}
	if len(segs) == 1 && segs[0] == "**" {
		return compiledPathGlob{raw: raw, matchAny: true}, nil
	}
	return compiledPathGlob{
		raw:  raw,
		segs: segs,
	}, nil
}

func (g compiledPathGlob) match(p *normalizedProjectPath) bool {
	if !p.valid {
		return false
	}
	caseFold := runtime.GOOS == "windows"
	if g.matchAny {
		return true
	}
	if g.basenameOnly {
		if p.basename == "" {
			return false
		}
		return matchWildcardString(g.singlePat, p.basename, caseFold)
	}
	if p.outsideWorkspace || len(p.segs) == 0 {
		return false
	}
	return matchPathSegments(g.segs, p.segs, caseFold)
}

// matchPathSegments matches path segments against glob segments supporting "**", "*", and "?"
// via non-backtracking two-pointer scanning (zero regex, O(len(pat)*len(path)) worst case).
func matchPathSegments(patSegs, pathSegs []string, caseInsensitive bool) bool {
	pi, si := 0, 0
	starPatIdx := -1
	starPathIdx := 0
	for si < len(pathSegs) {
		if pi < len(patSegs) && patSegs[pi] == "**" {
			for pi+1 < len(patSegs) && patSegs[pi+1] == "**" {
				pi++
			}
			starPatIdx = pi
			starPathIdx = si
			pi++
		} else if pi < len(patSegs) && matchWildcardString(patSegs[pi], pathSegs[si], caseInsensitive) {
			pi++
			si++
		} else if starPatIdx != -1 {
			pi = starPatIdx + 1
			starPathIdx++
			si = starPathIdx
		} else {
			return false
		}
	}
	for pi < len(patSegs) && patSegs[pi] == "**" {
		pi++
	}
	return pi == len(patSegs)
}

// matchWildcardString matches s against pattern supporting '*' (0+ chars) and '?' (1 char).
// Uses a zero-allocation ASCII fast path and falls back to rune scanning for non-ASCII UTF-8.
func matchWildcardString(pattern, s string, caseInsensitive bool) bool {
	if isASCIIString(pattern) && isASCIIString(s) {
		return matchWildcardASCII(pattern, s, caseInsensitive)
	}
	return matchWildcardRunes(pattern, s, caseInsensitive)
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func matchWildcardASCII(pat, str string, caseInsensitive bool) bool {
	pi, si := 0, 0
	starIdx := -1
	matchIdx := 0
	for si < len(str) {
		if pi < len(pat) && pat[pi] == '*' {
			for pi+1 < len(pat) && pat[pi+1] == '*' {
				pi++
			}
			starIdx = pi
			matchIdx = si
			pi++
		} else if pi < len(pat) && (pat[pi] == '?' || bytesEqualFold(pat[pi], str[si], caseInsensitive)) {
			pi++
			si++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func bytesEqualFold(a, b byte, caseInsensitive bool) bool {
	if a == b {
		return true
	}
	if !caseInsensitive {
		return false
	}
	return toLowerASCII(a) == toLowerASCII(b)
}

func matchWildcardRunes(pattern, s string, caseInsensitive bool) bool {
	if caseInsensitive {
		pattern = strings.ToLower(pattern)
		s = strings.ToLower(s)
	}
	pat := []rune(pattern)
	str := []rune(s)
	pi, si := 0, 0
	starIdx := -1
	matchIdx := 0
	for si < len(str) {
		if pi < len(pat) && pat[pi] == '*' {
			for pi+1 < len(pat) && pat[pi+1] == '*' {
				pi++
			}
			starIdx = pi
			matchIdx = si
			pi++
		} else if pi < len(pat) && (pat[pi] == '?' || pat[pi] == str[si]) {
			pi++
			si++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func (s *projectRulesSnapshot) evaluate(filePath, toolName, role string) (action, ruleName string, matched bool) {
	if !s.hasAnyRules {
		return "", "", false
	}

	var normPath normalizedProjectPath
	if strings.TrimSpace(filePath) != "" {
		s.normalizePathInto(filePath, &normPath)
	}

	// Priority 1: .babelignore always wins with action "preserve".
	if normPath.valid {
		for _, m := range s.ignoreMatchers {
			if m.match(&normPath) {
				return projectRuleActionPreserve, projectIgnoreFileName, true
			}
		}
		// Priority 2: preserve_paths in .babelrules.json always wins over rules[] with action "preserve".
		for _, m := range s.preserveMatchers {
			if m.match(&normPath) {
				return projectRuleActionPreserve, "preserve_paths", true
			}
		}
	}

	// Priority 3: rules[] evaluated in declaration order.
	if len(s.compiledRules) == 0 {
		return "", "", false
	}
	toolTrim := strings.TrimSpace(toolName)
	roleTrim := strings.TrimSpace(role)

	for i := range s.compiledRules {
		cr := &s.compiledRules[i]
		if cr.hasPath {
			if !normPath.valid || !cr.pathMatcher.match(&normPath) {
				continue
			}
		}
		if cr.hasTool {
			if toolTrim == "" || !matchWildcardString(cr.matchToolLower, toolTrim, true) {
				continue
			}
		}
		if cr.hasRole {
			if roleTrim == "" || !matchWildcardString(cr.matchRoleLower, roleTrim, true) {
				continue
			}
		}
		return cr.action, cr.name, true
	}

	return "", "", false
}

// ==================== Privacy / Host Username Redaction ====================

func redactProjectRulesPathForDisplay(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = collapseConsecutiveSlashes(s)
	if len(s) > 1 && !(len(s) == 3 && hasWindowsDrivePrefix(s) && s[2] == '/') {
		s = strings.TrimRight(s, "/")
	}

	// 1. Check current user home directory (and EvalSymlinks variant).
	homeCandidates := collectProjectRulesHomeDirs()
	isAbs := strings.HasPrefix(s, "/") || hasWindowsDrivePrefix(s)
	if isAbs {
		parts := stripOSMountPrefixes(canonicalizeXRayPathParts(s))
		replacedHome := false
		for _, hc := range homeCandidates {
			hParts := stripOSMountPrefixes(canonicalizeXRayPathParts(hc))
			if len(hParts) > 0 && hasPathPrefixPartsCaseAware(parts, hParts) {
				rest := parts[len(hParts):]
				if len(rest) == 0 {
					s = "~"
				} else {
					s = "~/" + strings.Join(rest, "/")
				}
				replacedHome = true
				break
			}
		}
		// 2. Strip generic OS home prefixes (/Users/<user>/..., /home/<user>/..., C:/Users/<user>/..., /root/...).
		if !replacedHome {
			if rest, ok := stripAnyUserHomePrefixParts(parts); ok {
				if len(rest) == 0 {
					s = "~"
				} else {
					s = "~/" + strings.Join(rest, "/")
				}
				replacedHome = true
			}
		}
	}

	// 3. Redact any remaining exact path segment equal to the host OS username.
	s = redactHostUsernameSegments(s)
	s = redactSecrets(s)
	return s
}

func collectProjectRulesHomeDirs() []string {
	var rawDirs []string
	if h := strings.TrimSpace(os.Getenv("HOME")); h != "" {
		rawDirs = append(rawDirs, h)
	}
	if h := strings.TrimSpace(os.Getenv("USERPROFILE")); h != "" {
		rawDirs = append(rawDirs, h)
	}
	if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
		rawDirs = append(rawDirs, strings.TrimSpace(h))
	}
	out := make([]string, 0, len(rawDirs)*2)
	add := func(dir string) {
		norm := normalizeWorkspacePrefixSlash(dir)
		if norm == "" || norm == "/" || containsString(out, norm) {
			return
		}
		out = append(out, norm)
	}
	for _, d := range rawDirs {
		add(d)
		if resolved, err := filepath.EvalSymlinks(d); err == nil && resolved != "" {
			add(resolved)
		}
	}
	return out
}

func hasPathPrefixPartsCaseAware(parts, prefix []string) bool {
	if len(prefix) == 0 || len(parts) < len(prefix) {
		return false
	}
	if runtime.GOOS != "windows" {
		return hasPathPrefixParts(parts, prefix)
	}
	for i := range prefix {
		if !strings.EqualFold(parts[i], prefix[i]) {
			return false
		}
	}
	return true
}

func redactHostUsernameSegments(slashPath string) string {
	var usernames []string
	for _, envName := range []string{"USER", "USERNAME", "LOGNAME"} {
		u := strings.TrimSpace(os.Getenv(envName))
		if len(u) >= 2 && !containsString(usernames, u) {
			usernames = append(usernames, u)
		}
	}
	if len(usernames) == 0 {
		return slashPath
	}
	segs := strings.Split(slashPath, "/")
	changed := false
	for i, seg := range segs {
		for _, u := range usernames {
			if (runtime.GOOS == "windows" && strings.EqualFold(seg, u)) || seg == u {
				segs[i] = "<user>"
				changed = true
				break
			}
		}
	}
	if !changed {
		return slashPath
	}
	return strings.Join(segs, "/")
}

func sanitizeProjectRulesError(msg, wsDir string) string {
	s := strings.TrimSpace(msg)
	if s == "" {
		return ""
	}
	// Replace raw workspace path and home directories before generic redaction.
	if wsDir != "" {
		cleanWS := filepath.Clean(wsDir)
		slashWS := strings.ReplaceAll(cleanWS, "\\", "/")
		s = strings.ReplaceAll(s, cleanWS+string(filepath.Separator), "")
		s = strings.ReplaceAll(s, cleanWS, "<workspace>")
		if slashWS != cleanWS {
			s = strings.ReplaceAll(s, slashWS+"/", "")
			s = strings.ReplaceAll(s, slashWS, "<workspace>")
		}
	}
	for _, hc := range collectProjectRulesHomeDirs() {
		nativeHC := filepath.FromSlash(hc)
		s = strings.ReplaceAll(s, nativeHC, "~")
		if hc != nativeHC {
			s = strings.ReplaceAll(s, hc, "~")
		}
	}
	for _, envName := range []string{"USER", "USERNAME", "LOGNAME"} {
		u := strings.TrimSpace(os.Getenv(envName))
		if len(u) >= 2 {
			s = strings.ReplaceAll(s, "/"+u+"/", "/<user>/")
			s = strings.ReplaceAll(s, "\\"+u+"\\", "\\<user>\\")
		}
	}
	s = redactSecrets(s)

	var b strings.Builder
	b.Grow(min(len(s), projectRulesMaxErrorRunes))
	runes := 0
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		} else if unicode.IsControl(r) {
			continue
		}
		if runes >= projectRulesMaxErrorRunes {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		runes++
	}
	return strings.TrimSpace(b.String())
}
