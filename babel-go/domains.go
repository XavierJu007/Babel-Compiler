package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	domainSchemaVersion      = 1
	maxDomainFileBytes       = 256 * 1024
	maxSelectedDomainEntries = 8
	maxDomainGuidanceRunes   = 6000
)

type DomainSymbol struct {
	Symbol  string `json:"symbol"`
	Meaning string `json:"meaning"`
}

type DomainExample struct {
	Input  string `json:"input"`
	Output string `json:"output"`
}

type DomainEntry struct {
	ID             string          `json:"id"`
	Canonical      string          `json:"canonical"`
	Aliases        []string        `json:"aliases,omitempty"`
	Triggers       []string        `json:"triggers,omitempty"`
	UseWhen        []string        `json:"use_when"`
	Preserve       []string        `json:"preserve,omitempty"`
	DoNotMergeWith []string        `json:"do_not_merge_with,omitempty"`
	Symbols        []DomainSymbol  `json:"symbols,omitempty"`
	Examples       []DomainExample `json:"examples,omitempty"`

	// normCanonical / normTerms / exactTerms / normSymbols / guidanceSnippet* 是加载期预计算快照，
	// 供 domainEntryScore 与 selectDomainGuidance 在热路径直接复用，避免重复序列化。
	normCanonical        string
	normTerms            []string
	exactTerms           []string
	normSymbols          []string
	guidanceSnippet      string
	guidanceRunes        int
	shortGuidanceSnippet string
	shortGuidanceRunes   int
	enGuidanceSnippet    string
	enGuidanceRunes      int
	enShortSnippet       string
	enShortRunes         int
}

type DomainPack struct {
	SchemaVersion int           `json:"schema_version"`
	Name          string        `json:"name"`
	Label         string        `json:"label"`
	Version       int           `json:"version"`
	Entries       []DomainEntry `json:"entries"`
	Source        string        `json:"source,omitempty"`
	FilePath      string        `json:"file_path,omitempty"`

	// fingerprint 是「去掉存储来源后」的规范 JSON，加载期算一次即可参与
	// composeDialect 的 PromptHash，无需每次请求重新序列化整包词典。
	fingerprint      string
	fingerprintBytes []byte
}

//go:embed domains_builtin.json
var builtinDomainsJSON []byte

var (
	domainsLifecycleMutex sync.Mutex // serialize file mutation, scanning and publication
	domainsMutex          sync.RWMutex
	loadedDomains         map[string]DomainPack
	domainFileErrors      map[string]error

	builtinDomainPacksOnce sync.Once
	builtinDomainPacksData map[string]DomainPack
)

func getBuiltinDomainPacks() map[string]DomainPack {
	builtinDomainPacksOnce.Do(func() {
		builtinDomainPacksData = mustLoadBuiltinDomains()
	})
	return builtinDomainPacksData
}

func globalDomainsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "domains"
	}
	return filepath.Join(home, ".babel_domains")
}

func workspaceDomainsDir() string { return "domains" }

func validDomainName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	switch name {
	case "auto", "con", "prn", "aux", "nul",
		"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		return false
	}
	return true
}

type domainValidationError struct {
	msg string
}

func (e domainValidationError) Error() string {
	return e.msg
}

func validateDomainDirLeaf(dir string, allowMissing bool) error {
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil {
		if allowMissing && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("领域目录不能为符号链接或非目录: %s", clean)
	}
	return nil
}

func validateDomainPack(p DomainPack) error {
	_, err := validateAndMarshalDomainPack(p)
	return err
}

func validateAndMarshalDomainPack(p DomainPack) ([]byte, error) {
	if p.SchemaVersion != domainSchemaVersion {
		return nil, domainValidationError{fmt.Sprintf("schema_version 必须为 %d", domainSchemaVersion)}
	}
	if !validDomainName(p.Name) {
		return nil, domainValidationError{"领域名称须以小写字母开头，仅含小写字母、数字、下划线或连字符，最长64字节"}
	}
	if strings.TrimSpace(p.Label) == "" || utf8.RuneCountInString(p.Label) > 120 {
		return nil, domainValidationError{"领域 label 不能为空且最长120字符"}
	}
	if p.Version < 1 {
		return nil, domainValidationError{"领域 version 必须为正整数"}
	}
	if len(p.Entries) == 0 || len(p.Entries) > 128 {
		return nil, domainValidationError{"领域须包含1至128个词条"}
	}
	seen := make(map[string]bool)
	for _, e := range p.Entries {
		if strings.TrimSpace(e.ID) == "" || len(e.ID) > 128 || seen[e.ID] {
			return nil, domainValidationError{fmt.Sprintf("词条 id 不能为空、重复或超过128字节: %q", e.ID)}
		}
		seen[e.ID] = true
		if strings.TrimSpace(e.Canonical) == "" || utf8.RuneCountInString(e.Canonical) > 240 {
			return nil, domainValidationError{fmt.Sprintf("词条 %s 的 canonical 不能为空且最长240字符", e.ID)}
		}
		if len(e.UseWhen) == 0 {
			return nil, domainValidationError{fmt.Sprintf("词条 %s 必须提供 use_when 适用条件", e.ID)}
		}
		for _, group := range [][]string{e.Aliases, e.Triggers, e.UseWhen, e.Preserve, e.DoNotMergeWith} {
			if len(group) > 32 {
				return nil, domainValidationError{fmt.Sprintf("词条 %s 的单个列表最多32项", e.ID)}
			}
			for _, item := range group {
				if strings.TrimSpace(item) == "" || utf8.RuneCountInString(item) > 600 {
					return nil, domainValidationError{fmt.Sprintf("词条 %s 的列表项不能为空且最长600字符", e.ID)}
				}
			}
		}
		if len(e.Symbols) > 16 || len(e.Examples) > 4 {
			return nil, domainValidationError{fmt.Sprintf("词条 %s 最多16个符号和4个示例", e.ID)}
		}
		for _, symbol := range e.Symbols {
			if strings.TrimSpace(symbol.Symbol) == "" || utf8.RuneCountInString(symbol.Symbol) > 24 ||
				strings.TrimSpace(symbol.Meaning) == "" || utf8.RuneCountInString(symbol.Meaning) > 600 {
				return nil, domainValidationError{fmt.Sprintf("词条 %s 的符号及含义无效", e.ID)}
			}
			if _, err := canonicalPublicSymbol(symbol); err != nil {
				return nil, domainValidationError{fmt.Sprintf("词条 %s: %v", e.ID, err)}
			}
		}
		for _, example := range e.Examples {
			if strings.TrimSpace(example.Input) == "" || strings.TrimSpace(example.Output) == "" ||
				utf8.RuneCountInString(example.Input) > 1600 || utf8.RuneCountInString(example.Output) > 1600 {
				return nil, domainValidationError{fmt.Sprintf("词条 %s 的示例输入/输出不能为空且最长1600字符", e.ID)}
			}
		}
	}
	p.Source, p.FilePath = "", ""
	p = normalizeDomainSymbols(p)
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if len(b) > maxDomainFileBytes {
		return nil, domainValidationError{fmt.Sprintf("领域文件超过 %d 字节", maxDomainFileBytes)}
	}
	return b, nil
}

func mustLoadBuiltinDomains() map[string]DomainPack {
	var packs []DomainPack
	if err := json.Unmarshal(builtinDomainsJSON, &packs); err != nil {
		panic("invalid builtin domains: " + err.Error())
	}
	out := make(map[string]DomainPack, len(packs))
	for _, p := range packs {
		if err := validateDomainPack(p); err != nil {
			panic("invalid builtin domain " + p.Name + ": " + err.Error())
		}
		if _, exists := out[p.Name]; exists {
			panic("duplicate builtin domain: " + p.Name)
		}
		p.Source = "builtin"
		p.FilePath = ""
		out[p.Name] = prepareDomainPack(p)
	}
	return out
}

// cloneDomainPack 显式复制所有切片，语义等价于原先的 JSON 往返，
// 但省掉序列化开销；测试仍靠它拿到可安全修改的独立副本。
func cloneDomainPack(p DomainPack) DomainPack {
	cloned := p
	cloned.fingerprint = ""
	cloned.fingerprintBytes = nil
	if p.Entries != nil {
		cloned.Entries = make([]DomainEntry, len(p.Entries))
		for i, entry := range p.Entries {
			entry.Aliases = append([]string(nil), entry.Aliases...)
			entry.Triggers = append([]string(nil), entry.Triggers...)
			entry.UseWhen = append([]string(nil), entry.UseWhen...)
			entry.Preserve = append([]string(nil), entry.Preserve...)
			entry.DoNotMergeWith = append([]string(nil), entry.DoNotMergeWith...)
			entry.Symbols = append([]DomainSymbol(nil), entry.Symbols...)
			entry.Examples = append([]DomainExample(nil), entry.Examples...)
			entry.normTerms = append([]string(nil), entry.normTerms...)
			entry.exactTerms = append([]string(nil), entry.exactTerms...)
			entry.normSymbols = append([]string(nil), entry.normSymbols...)
			// Cloned packs are mutable; drop precomputed guidance so in-memory edits
			// cannot serve stale snippets if prepareDomainPack is not re-run.
			entry.guidanceSnippet = ""
			entry.guidanceRunes = 0
			entry.shortGuidanceSnippet = ""
			entry.shortGuidanceRunes = 0
			entry.enGuidanceSnippet = ""
			entry.enGuidanceRunes = 0
			entry.enShortSnippet = ""
			entry.enShortRunes = 0
			cloned.Entries[i] = entry
		}
	}
	return cloned
}

func containsHanScript(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func filterNonHanStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	var out []string
	for _, item := range items {
		if !containsHanScript(item) {
			out = append(out, item)
		}
	}
	return out
}

func isCaseSensitiveUpperTerm(term string) bool {
	if len(term) < 2 {
		return false
	}
	hasUpper := false
	for i := 0; i < len(term); i++ {
		b := term[i]
		if b >= utf8.RuneSelf || (b >= 'a' && b <= 'z') {
			return false
		}
		if b >= 'A' && b <= 'Z' {
			hasUpper = true
			continue
		}
		if (b >= '0' && b <= '9') || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return hasUpper
}

func formatDomainEntryGuidance(e DomainEntry) (string, int) {
	return formatDomainEntryGuidanceOpts(e, true, false)
}

func marshalDomainGuidanceJSON(v any) (string, int) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	snippet := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
	return string(snippet), utf8.RuneCount(snippet) + 1
}

func formatDomainEntryGuidanceOpts(e DomainEntry, includeExamples, englishOnly bool) (string, int) {
	// Match-only metadata and internal IDs are not necessary in the prompt.
	if englishOnly {
		var symbols []DomainSymbol
		for _, sym := range e.Symbols {
			if !containsHanScript(sym.Symbol) && !containsHanScript(sym.Meaning) {
				symbols = append(symbols, sym)
			}
		}
		var examples []DomainExample
		if includeExamples {
			for _, ex := range e.Examples {
				if !containsHanScript(ex.Input) && !containsHanScript(ex.Output) {
					examples = append(examples, ex)
				}
			}
		}
		useWhen := filterNonHanStrings(e.UseWhen)
		preserve := filterNonHanStrings(e.Preserve)
		doNotMerge := filterNonHanStrings(e.DoNotMergeWith)
		canonical := e.Canonical
		if containsHanScript(canonical) {
			if id := strings.TrimSpace(e.ID); id != "" && !containsHanScript(id) {
				canonical = id
			} else {
				canonical = ""
			}
		}
		if canonical == "" && len(useWhen) == 0 && len(preserve) == 0 && len(doNotMerge) == 0 && len(symbols) == 0 && len(examples) == 0 {
			return "", 0
		}
		return marshalDomainGuidanceJSON(struct {
			Canonical      string          `json:"canonical,omitempty"`
			UseWhen        []string        `json:"use_when,omitempty"`
			Preserve       []string        `json:"preserve,omitempty"`
			DoNotMergeWith []string        `json:"do_not_merge,omitempty"`
			Symbols        []DomainSymbol  `json:"symbols,omitempty"`
			Examples       []DomainExample `json:"examples,omitempty"`
		}{
			Canonical:      canonical,
			UseWhen:        useWhen,
			Preserve:       preserve,
			DoNotMergeWith: doNotMerge,
			Symbols:        symbols,
			Examples:       examples,
		})
	}
	var examples []DomainExample
	if includeExamples {
		examples = e.Examples
	}
	return marshalDomainGuidanceJSON(struct {
		Canonical      string          `json:"公开表达"`
		UseWhen        []string        `json:"适用条件"`
		Preserve       []string        `json:"原文有则保留"`
		DoNotMergeWith []string        `json:"不可混淆"`
		Symbols        []DomainSymbol  `json:"公开符号,omitempty"`
		Examples       []DomainExample `json:"示例,omitempty"`
	}{e.Canonical, e.UseWhen, e.Preserve, e.DoNotMergeWith, e.Symbols, examples})
}

// prepareDomainPack 预计算只读快照：规范指纹 + 小写去重词表 + 指导文本 JSON 片段。
func prepareDomainPack(p DomainPack) DomainPack {
	canonical := p
	canonical.Source, canonical.FilePath = "", ""
	canonical.fingerprint = ""
	canonical.fingerprintBytes = nil
	raw, _ := json.Marshal(canonical)
	p.fingerprint = string(raw)
	p.fingerprintBytes = raw

	if p.Entries != nil {
		entries := make([]DomainEntry, len(p.Entries))
		for i, entry := range p.Entries {
			if hasSemanticTermChars(entry.Canonical) {
				entry.normCanonical = strings.ToLower(strings.TrimSpace(entry.Canonical))
			} else {
				entry.normCanonical = ""
			}
			seenNorm := make(map[string]bool, len(entry.Aliases)+len(entry.Triggers))
			seenExact := make(map[string]bool, 4)
			terms := make([]string, 0, len(entry.Aliases)+len(entry.Triggers))
			var exactTerms []string
			for _, term := range append(append([]string{}, entry.Aliases...), entry.Triggers...) {
				trimmed := strings.TrimSpace(term)
				if trimmed == "" || !hasSemanticTermChars(trimmed) {
					continue
				}
				if isCaseSensitiveUpperTerm(trimmed) {
					if !seenExact[trimmed] {
						seenExact[trimmed] = true
						exactTerms = append(exactTerms, trimmed)
					}
					continue
				}
				normalized := strings.ToLower(trimmed)
				if seenNorm[normalized] {
					continue
				}
				seenNorm[normalized] = true
				terms = append(terms, normalized)
			}
			entry.normTerms = terms
			entry.exactTerms = exactTerms
			entry.normSymbols = make([]string, 0, len(entry.Symbols))
			for _, symbol := range entry.Symbols {
				entry.normSymbols = append(entry.normSymbols, strings.ToLower(symbol.Symbol))
			}
			entry.guidanceSnippet, entry.guidanceRunes = formatDomainEntryGuidanceOpts(entry, true, false)
			entry.shortGuidanceSnippet, entry.shortGuidanceRunes = formatDomainEntryGuidanceOpts(entry, false, false)
			entry.enGuidanceSnippet, entry.enGuidanceRunes = formatDomainEntryGuidanceOpts(entry, true, true)
			entry.enShortSnippet, entry.enShortRunes = formatDomainEntryGuidanceOpts(entry, false, true)
			entries[i] = entry
		}
		p.Entries = entries
	}
	return p
}

func parseDomainJSON(b []byte) (DomainPack, error) {
	var p DomainPack
	if len(b) > maxDomainFileBytes {
		return p, fmt.Errorf("领域文件超过 %d 字节", maxDomainFileBytes)
	}
	if !utf8.Valid(b) {
		return p, fmt.Errorf("领域JSON必须为有效 UTF-8，未自动替换非法字节")
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return p, fmt.Errorf("领域JSON无效: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return p, fmt.Errorf("领域JSON只能包含一个对象")
	}
	if err := validateDomainPack(p); err != nil {
		return p, err
	}
	p.Source, p.FilePath = "", ""
	return normalizeDomainSymbols(p), nil
}

func scanDomainDir(dir, source string, target map[string]DomainPack, invalid map[string]error) []error {
	if err := validateDomainDirLeaf(dir, true); err != nil {
		return []error{fmt.Errorf("读取领域目录 %s: %w", dir, err)}
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return []error{fmt.Errorf("读取领域目录 %s: %w", dir, err)}
	}
	var problems []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".json")
		path := filepath.Join(dir, entry.Name())
		var p DomainPack
		var readErr error
		info, infoErr := entry.Info()
		switch {
		case !entry.Type().IsRegular():
			readErr = fmt.Errorf("领域文件必须是普通文件")
		case !validDomainName(name):
			readErr = fmt.Errorf("无效的领域文件名")
		case infoErr != nil:
			readErr = infoErr
		case info.Size() > maxDomainFileBytes:
			readErr = fmt.Errorf("领域文件超过 %d 字节", maxDomainFileBytes)
		default:
			b, err := readBoundedRegularFile(path, maxDomainFileBytes)
			if err != nil {
				readErr = err
			} else {
				p, readErr = parseDomainJSON(b)
			}
			if readErr == nil && p.Name != name {
				readErr = fmt.Errorf("文件名与领域 name 不一致")
			}
		}
		if readErr != nil {
			problem := fmt.Errorf("%s: %w", path, readErr)
			problems = append(problems, problem)
			if validDomainName(name) {
				invalid[name] = problem
			}
			continue
		}
		p.Source, p.FilePath = source, path
		target[name] = p
		delete(invalid, name)
	}
	return problems
}

// Valid packs remain available when another pack is broken. A selected broken
// override is rejected by composition instead of silently using its builtin.
func reloadDomains() (int, error) {
	return reloadDomainsFromDirs(globalDomainsDir(), workspaceDomainsDir())
}

func reloadDomainsFromDirs(globalDir, workspaceDir string) (int, error) {
	domainsLifecycleMutex.Lock()
	defer domainsLifecycleMutex.Unlock()
	return reloadDomainsFromDirsLocked(globalDir, workspaceDir)
}

// The lifecycle lock covers the entire snapshot, not just the final assignment:
// an earlier slow scan must not overwrite a newer completed reload/save.
func reloadDomainsFromDirsLocked(globalDir, workspaceDir string) (int, error) {
	next, err := reloadDomainsMapLocked(globalDir, workspaceDir)
	return len(next), err
}

func reloadDomainsMapLocked(globalDir, workspaceDir string) (map[string]DomainPack, error) {
	builtins := getBuiltinDomainPacks()
	next := make(map[string]DomainPack, len(builtins))
	for name, p := range builtins {
		// Builtin snapshots are already prepared and immutable on read paths.
		next[name] = p
	}
	invalid := make(map[string]error)
	problems := scanDomainDir(globalDir, "global", next, invalid)
	problems = append(problems, scanDomainDir(workspaceDir, "workspace", next, invalid)...)
	for name, p := range next {
		if p.Source != "builtin" {
			next[name] = prepareDomainPack(p)
		}
	}
	domainsMutex.Lock()
	loadedDomains, domainFileErrors = next, invalid
	domainsMutex.Unlock()
	return next, errors.Join(problems...)
}

func snapshotSortedDomainsFromMap(m map[string]DomainPack) []DomainPack {
	packs := make([]DomainPack, 0, len(m))
	for _, p := range m {
		packs = append(packs, cloneDomainPack(p))
	}
	sort.Slice(packs, func(i, j int) bool {
		if packs[i].Name == "common" {
			return true
		}
		if packs[j].Name == "common" {
			return false
		}
		return packs[i].Name < packs[j].Name
	})
	return packs
}

func reloadDomainsSnapshot() ([]DomainPack, error) {
	domainsLifecycleMutex.Lock()
	defer domainsLifecycleMutex.Unlock()
	next, err := reloadDomainsMapLocked(globalDomainsDir(), workspaceDomainsDir())
	return snapshotSortedDomainsFromMap(next), err
}

func ensureDomainsLoaded() {
	domainsMutex.RLock()
	empty := loadedDomains == nil
	domainsMutex.RUnlock()
	if empty {
		_, _ = reloadDomains()
	}
}

func listSortedDomains() []DomainPack {
	ensureDomainsLoaded()
	domainsMutex.RLock()
	packs := snapshotSortedDomainsFromMap(loadedDomains)
	domainsMutex.RUnlock()
	return packs
}

func domainScopeDir(scope string) (string, error) {
	switch scope {
	case "global":
		return globalDomainsDir(), nil
	case "workspace":
		return workspaceDomainsDir(), nil
	default:
		return "", fmt.Errorf("领域保存位置仅支持 global 或 workspace")
	}
}

func saveDomain(p DomainPack, scope string) error {
	_, _, err := saveDomainWithSnapshot(p, scope)
	return err
}

func saveDomainWithSnapshot(p DomainPack, scope string) ([]DomainPack, error, error) {
	b, err := validateAndMarshalDomainPack(p)
	if err != nil {
		return nil, nil, err
	}
	dir, err := domainScopeDir(scope)
	if err != nil {
		return nil, nil, domainValidationError{err.Error()}
	}
	domainsLifecycleMutex.Lock()
	defer domainsLifecycleMutex.Unlock()
	if err := validateDomainDirLeaf(dir, true); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp(dir, ".domain-*.tmp")
	if err != nil {
		return nil, nil, err
	}
	tempName := f.Name()
	defer os.Remove(tempName)
	if err := f.Chmod(0644); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if err := f.Close(); err != nil {
		return nil, nil, err
	}
	targetName := p.Name + ".json"
	targetPath := filepath.Join(dir, targetName)
	// On case-insensitive filesystems (macOS APFS / Windows NTFS), os.Rename over an
	// existing differently-cased file (e.g. Finance.json) retains the stale casing.
	// Remove any differently-cased colliding file first so the canonical lowercase name sticks.
	if entries, readErr := os.ReadDir(dir); readErr == nil {
		for _, entry := range entries {
			entryName := entry.Name()
			if entryName != targetName && strings.EqualFold(entryName, targetName) {
				if entry.IsDir() {
					return nil, nil, fmt.Errorf("领域目标路径与目录冲突: %s", entryName)
				}
				if rmErr := os.Remove(filepath.Join(dir, entryName)); rmErr != nil && !os.IsNotExist(rmErr) {
					return nil, nil, rmErr
				}
			}
		}
	}
	if err := os.Rename(tempName, targetPath); err != nil {
		return nil, nil, err
	}
	// Unrelated invalid files remain visible through the API reload warning.
	// They do not turn a successful write into a misleading save failure.
	next, warnErr := reloadDomainsMapLocked(globalDomainsDir(), workspaceDomainsDir())
	return snapshotSortedDomainsFromMap(next), warnErr, nil
}

func deleteDomain(name, scope string) error {
	_, _, err := deleteDomainWithSnapshot(name, scope)
	return err
}

func deleteDomainWithSnapshot(name, scope string) ([]DomainPack, error, error) {
	if !validDomainName(name) {
		return nil, nil, fmt.Errorf("无效的领域名称")
	}
	dir, err := domainScopeDir(scope)
	if err != nil {
		return nil, nil, err
	}
	domainsLifecycleMutex.Lock()
	defer domainsLifecycleMutex.Unlock()
	if err := validateDomainDirLeaf(dir, true); err != nil {
		return nil, nil, err
	}
	err = os.Remove(filepath.Join(dir, name+".json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	next, warnErr := reloadDomainsMapLocked(globalDomainsDir(), workspaceDomainsDir())
	return snapshotSortedDomainsFromMap(next), warnErr, nil
}

func resolveDomainPacks(mode string, names []string) ([]DomainPack, error) {
	if len(names) > 16 {
		return nil, fmt.Errorf("每次最多选择16个领域")
	}
	ensureDomainsLoaded()
	if (len(names) == 0 && mode != "code-audit") || (len(names) == 1 && strings.TrimSpace(names[0]) == "common") {
		domainsMutex.RLock()
		err := domainFileErrors["common"]
		p, ok := loadedDomains["common"]
		domainsMutex.RUnlock()
		if err != nil {
			return nil, fmt.Errorf("领域 common 加载失败: %w", err)
		}
		if !ok {
			return nil, fmt.Errorf("领域不存在: common")
		}
		p.Source, p.FilePath = "", ""
		return []DomainPack{p}, nil
	}
	selected := map[string]bool{"common": true}
	if len(names) == 0 && mode == "code-audit" {
		selected["application-security"] = true
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !validDomainName(name) {
			return nil, fmt.Errorf("无效的领域名称: %q", name)
		}
		selected[name] = true
	}
	ordered := make([]string, 0, len(selected))
	for name := range selected {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	domainsMutex.RLock()
	defer domainsMutex.RUnlock()
	packs := make([]DomainPack, 0, len(ordered))
	for _, name := range ordered {
		if err := domainFileErrors[name]; err != nil {
			return nil, fmt.Errorf("领域 %s 加载失败: %w", name, err)
		}
		p, ok := loadedDomains[name]
		if !ok {
			return nil, fmt.Errorf("领域不存在: %s", name)
		}
		// 只读路径不再深拷贝：p 是值拷贝，切片由加载期快照共享且从不修改。
		// Storage location and UI metadata do not affect compilation identity.
		p.Source, p.FilePath = "", ""
		packs = append(packs, p)
	}
	return packs, nil
}

// ASCII word edges need boundaries, including phrases and terms with punctuation
// ("read-only" must not match "thread-only"). Chinese and symbol edges still
// match directly, so ordinary mixed-language text does not require added spaces.
func domainTermMatches(text, term string) bool {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return false
	}
	return domainNormalizedTermMatches(text, term)
}

func isDomainWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func domainNormalizedTermMatches(text, term string) bool {
	if term == "" {
		return false
	}
	needsStartBoundary := isDomainWordByte(term[0])
	needsEndBoundary := isDomainWordByte(term[len(term)-1])
	if !needsStartBoundary && !needsEndBoundary {
		return strings.Contains(text, term)
	}
	for start := 0; start < len(text); {
		index := strings.Index(text[start:], term)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(term)
		if (!needsStartBoundary || index == 0 || !isDomainWordByte(text[index-1])) &&
			(!needsEndBoundary || end == len(text) || !isDomainWordByte(text[end])) {
			return true
		}
		start = index + 1
	}
	return false
}

func toLowerDomainText(s string) string {
	hasUpperASCII := false
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b >= 'A' && b <= 'Z' {
				hasUpperASCII = true
			}
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if unicode.ToLower(r) != r {
			return strings.ToLower(s)
		}
		i += w
	}
	if !hasUpperASCII {
		return s
	}
	buf := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		buf[i] = b
	}
	return string(buf)
}

func hasSemanticTermChars(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func domainEntryScore(e DomainEntry, text string) int {
	return domainEntryScoreCase(e, text, toLowerDomainText(text))
}

func domainEntryScoreCase(e DomainEntry, origText, lowerText string) int {
	score := 0
	if e.normTerms != nil || e.exactTerms != nil {
		if e.normCanonical != "" && domainNormalizedTermMatches(lowerText, e.normCanonical) {
			score += 6
		}
		for _, normalized := range e.normTerms {
			if domainNormalizedTermMatches(lowerText, normalized) {
				score += 2
			}
		}
		for _, exact := range e.exactTerms {
			if domainNormalizedTermMatches(origText, exact) {
				score += 2
			}
		}
	} else {
		if hasSemanticTermChars(e.Canonical) && domainTermMatches(lowerText, e.Canonical) {
			score += 6
		}
		// 未经加载期快照的条目（测试或临时构造）现场去重。
		seenNorm := make(map[string]bool)
		seenExact := make(map[string]bool)
		var terms []string
		var exactTerms []string
		for _, term := range append(append([]string{}, e.Aliases...), e.Triggers...) {
			trimmed := strings.TrimSpace(term)
			if trimmed == "" || !hasSemanticTermChars(trimmed) {
				continue
			}
			if isCaseSensitiveUpperTerm(trimmed) {
				if !seenExact[trimmed] {
					seenExact[trimmed] = true
					exactTerms = append(exactTerms, trimmed)
				}
				continue
			}
			normalized := strings.ToLower(trimmed)
			if seenNorm[normalized] {
				continue
			}
			seenNorm[normalized] = true
			terms = append(terms, normalized)
		}
		for _, normalized := range terms {
			if domainNormalizedTermMatches(lowerText, normalized) {
				score += 2
			}
		}
		for _, exact := range exactTerms {
			if domainNormalizedTermMatches(origText, exact) {
				score += 2
			}
		}
	}
	// Common symbols (e.g. `→`, `∧`) only act as a secondary tie-breaker when
	// at least one canonical term, alias, or trigger matched; never trigger a
	// domain entry or auto-domain suggestion on symbols alone.
	if score == 0 {
		return 0
	}
	symbols := e.normSymbols
	if symbols == nil {
		for _, symbol := range e.Symbols {
			symbols = append(symbols, strings.ToLower(symbol.Symbol))
		}
	}
	for _, symbol := range symbols {
		if symbol != "" && strings.Contains(lowerText, symbol) {
			score++
		}
	}
	return score
}

func cachedDomainEntryGuidance(e DomainEntry, includeExamples, englishOnly bool) (string, int) {
	switch {
	case englishOnly && includeExamples:
		if e.enGuidanceSnippet != "" {
			return e.enGuidanceSnippet, e.enGuidanceRunes
		}
	case englishOnly && !includeExamples:
		if e.enShortSnippet != "" {
			return e.enShortSnippet, e.enShortRunes
		}
	case !englishOnly && includeExamples:
		if e.guidanceSnippet != "" {
			return e.guidanceSnippet, e.guidanceRunes
		}
	default:
		if e.shortGuidanceSnippet != "" {
			return e.shortGuidanceSnippet, e.shortGuidanceRunes
		}
	}
	return formatDomainEntryGuidanceOpts(e, includeExamples, englishOnly)
}

func selectDomainGuidance(packs []DomainPack, text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return selectDomainGuidanceWithState(packs, text, toLowerDomainText(text), isEnglishDominantSource(text))
}

func selectDomainGuidanceWithState(packs []DomainPack, text, lower string, englishOnly bool) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	type candidate struct {
		domain string
		entry  DomainEntry
		score  int
	}
	includeExamples := estimateTokensBPE(text) >= 500
	var otherCandidates, commonCandidates []candidate
	for _, p := range packs {
		for _, entry := range p.Entries {
			score := domainEntryScoreCase(entry, text, lower)
			if score == 0 {
				continue
			}
			if p.Name == "common" {
				commonCandidates = append(commonCandidates, candidate{p.Name, entry, score})
			} else {
				otherCandidates = append(otherCandidates, candidate{p.Name, entry, score + 20})
			}
		}
	}
	if len(otherCandidates) == 0 && len(commonCandidates) == 0 {
		return ""
	}
	sortCandidates := func(cs []candidate) {
		if len(cs) <= 1 {
			return
		}
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].score != cs[j].score {
				return cs[i].score > cs[j].score
			}
			if cs[i].domain != cs[j].domain {
				return cs[i].domain < cs[j].domain
			}
			return cs[i].entry.ID < cs[j].entry.ID
		})
	}
	sortCandidates(otherCandidates)
	sortCandidates(commonCandidates)

	// Reserve up to 2 slots for common entries when both common and specialized
	// domains match so common logical/modal rules are not starved out of the cap.
	reservedCommon := len(commonCandidates)
	if reservedCommon > 2 {
		reservedCommon = 2
	}
	otherLimit := maxSelectedDomainEntries - reservedCommon

	var selected []string
	total := 0
	tryAppend := func(c candidate) bool {
		if len(selected) >= maxSelectedDomainEntries {
			return false
		}
		snippet, size := cachedDomainEntryGuidance(c.entry, includeExamples, englishOnly)
		if snippet == "" || size <= 0 {
			return false
		}
		if total+size > maxDomainGuidanceRunes {
			return false
		}
		total += size
		selected = append(selected, snippet)
		return true
	}

	otherUsed := 0
	for i, c := range otherCandidates {
		if len(selected) >= otherLimit {
			break
		}
		otherUsed = i + 1
		tryAppend(c)
	}
	for _, c := range commonCandidates {
		if len(selected) >= maxSelectedDomainEntries {
			break
		}
		tryAppend(c)
	}
	for i := otherUsed; i < len(otherCandidates); i++ {
		if len(selected) >= maxSelectedDomainEntries {
			break
		}
		tryAppend(otherCandidates[i])
	}
	return strings.Join(selected, "\n")
}

// DomainSuggestion describes an automatically matched domain dictionary
// scored strictly locally by keyword triggers against source text.
type DomainSuggestion struct {
	Name           string   `json:"name"`
	Label          string   `json:"label"`
	Score          int      `json:"score"`
	MatchedEntries []string `json:"matched_entries,omitempty"`
}

func suggestDomainsForText(text string, maxDomains int) []DomainSuggestion {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return suggestDomainsForTextLower(text, toLowerDomainText(text), maxDomains)
}

func suggestDomainsForTextLower(text, lower string, maxDomains int) []DomainSuggestion {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if maxDomains <= 0 {
		maxDomains = 2
	}
	ensureDomainsLoaded()
	domainsMutex.RLock()
	packs := make([]DomainPack, 0, len(loadedDomains))
	for _, pack := range loadedDomains {
		if pack.Name == "common" || domainFileErrors[pack.Name] != nil {
			continue
		}
		packs = append(packs, pack)
	}
	domainsMutex.RUnlock()

	var suggestions []DomainSuggestion
	for _, pack := range packs {
		totalScore := 0
		var matched []string
		for _, entry := range pack.Entries {
			if s := domainEntryScoreCase(entry, text, lower); s > 0 {
				totalScore += s
				matched = append(matched, entry.Canonical)
			}
		}
		if totalScore < 6 || (len(matched) < 2 && totalScore < 8) {
			continue
		}
		suggestions = append(suggestions, DomainSuggestion{
			Name:           pack.Name,
			Label:          pack.Label,
			Score:          totalScore,
			MatchedEntries: matched,
		})
	}
	sort.Slice(suggestions, func(i, j int) bool {
		if suggestions[i].Score != suggestions[j].Score {
			return suggestions[i].Score > suggestions[j].Score
		}
		return suggestions[i].Name < suggestions[j].Name
	})
	if len(suggestions) > maxDomains {
		suggestions = suggestions[:maxDomains]
	}
	return suggestions
}

func filterAndHasAutoDomainNames(names []string) ([]string, bool) {
	hasAuto := false
	for _, raw := range names {
		if strings.EqualFold(strings.TrimSpace(raw), "auto") {
			hasAuto = true
			break
		}
	}
	if !hasAuto {
		return names, false
	}
	filtered := make([]string, 0, len(names)-1)
	for _, raw := range names {
		if strings.EqualFold(strings.TrimSpace(raw), "auto") {
			continue
		}
		filtered = append(filtered, raw)
	}
	return filtered, true
}

func expandAutoDomainNames(names []string, text string) []string {
	filtered, hasAuto := filterAndHasAutoDomainNames(names)
	if !hasAuto {
		return names
	}
	var lower string
	if strings.TrimSpace(text) != "" {
		lower = toLowerDomainText(text)
	}
	return expandFilteredAutoDomainNames(filtered, text, lower)
}

func expandFilteredAutoDomainNames(filtered []string, text, lower string) []string {
	seen := make(map[string]bool, len(filtered)+2)
	out := make([]string, 0, len(filtered)+2)
	for _, n := range filtered {
		trimmed := strings.TrimSpace(n)
		if trimmed != "" {
			seen[trimmed] = true
		}
		out = append(out, n)
	}
	if strings.TrimSpace(text) == "" {
		return out
	}
	for _, s := range suggestDomainsForTextLower(text, lower, 2) {
		if !seen[s.Name] {
			seen[s.Name] = true
			out = append(out, s.Name)
		}
	}
	return out
}
