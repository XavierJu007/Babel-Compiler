package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	defaultUpgradeRepo    = "XavierJu007/Babel-Compiler"
	updateCheckSuccessTTL = 24 * time.Hour
	updateCheckFailureTTL = 1 * time.Hour
	updateCheckTimeout    = 2 * time.Second
	upgradeResolveTimeout = 15 * time.Second
	upgradeDownloadLimit  = 256 << 20 // 256 MiB
	upgradeMaxTarEntries  = 4096
	upgradeSumsLimit      = 1 << 20   // 1 MiB
)

type installMethod string

const (
	installMethodStandalone installMethod = "standalone"
	installMethodHomebrew   installMethod = "homebrew"
	installMethodScoop      installMethod = "scoop"
	installMethodDev        installMethod = "dev"
)

type updateCheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version,omitempty"`
	UpdateAvailable bool      `json:"update_available"`
	CheckedAt       time.Time `json:"checked_at,omitempty"`
	Err             string    `json:"error,omitempty"`
}

type updateCheckCacheEntry struct {
	LatestVersion string    `json:"latest_version,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
	Failed        bool      `json:"failed,omitempty"`
	Err           string    `json:"error,omitempty"`
}

type pathVerificationResult struct {
	FoundPath       string   `json:"found_path,omitempty"`
	ReportedVersion string   `json:"reported_version,omitempty"`
	ExpectedVersion string   `json:"expected_version,omitempty"`
	Matched         bool     `json:"matched"`
	Missing         bool     `json:"missing,omitempty"`
	Shadows         []string `json:"shadows,omitempty"`
	Err             string   `json:"error,omitempty"`
}

// Package-level hooks for deterministic unit tests; production uses real OS/HTTP calls.
var (
	upgradeExecutableFunc    = os.Executable
	upgradeLookPathFunc      = exec.LookPath
	upgradeNowFunc           = time.Now
	upgradeHTTPClientTimeout = 60 * time.Second
	upgradeCurrentGOOS              = func() string { return runtime.GOOS }
	upgradeCurrentGOARCH            = func() string { return runtime.GOARCH }
	upgradeHasConfiguredTargetsFunc = func() bool { return hasConfiguredInstallTargets() }
	upgradeRunCmdFunc               = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	upgradeStreamCmdFunc = func(ctx context.Context, stdout, stderr io.Writer, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		return cmd.Run()
	}
)

var releaseTagPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$`)

func isValidReleaseTag(tag string) bool {
	return releaseTagPattern.MatchString(strings.TrimSpace(tag))
}

func normalizeReleaseTag(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s", cliText("版本号不能为空", "version cannot be empty"))
	}
	if !strings.HasPrefix(trimmed, "v") && !strings.HasPrefix(trimmed, "V") {
		trimmed = "v" + trimmed
	} else if strings.HasPrefix(trimmed, "V") {
		trimmed = "v" + trimmed[1:]
	}
	if !isValidReleaseTag(trimmed) {
		return "", fmt.Errorf(cliText("无效的版本号格式: %q（应如 v2.3.0）", "invalid version format: %q (expected e.g. v2.3.0)"), raw)
	}
	return trimmed, nil
}

func isDevVersion(v string) bool {
	trimmed := strings.TrimSpace(v)
	return trimmed == "" || strings.EqualFold(trimmed, "dev") || strings.EqualFold(trimmed, "unknown")
}

// normalizeSemver strips any leading v/V prefix and +build metadata.
func normalizeSemver(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

type semverParts struct {
	major string
	minor string
	patch string
	pre   []string
}

func isValidSemverNumeric(s string) bool {
	if len(s) == 0 || (len(s) > 1 && s[0] == '0') {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSemverAllDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isValidSemverPrereleaseID(id string) bool {
	if len(id) == 0 {
		return false
	}
	allDigits := true
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= '0' && c <= '9' {
			continue
		}
		allDigits = false
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' {
			continue
		}
		return false
	}
	// SemVer 2.0.0 §9: numeric prerelease identifiers must not have leading zeroes.
	if allDigits && len(id) > 1 && id[0] == '0' {
		return false
	}
	return true
}

func compareCanonicalDecimal(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func parseSemver(raw string) (semverParts, bool) {
	s := normalizeSemver(raw)
	if s == "" {
		return semverParts{}, false
	}
	var prePart string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		prePart = s[idx+1:]
		s = s[:idx]
		if prePart == "" {
			return semverParts{}, false
		}
	}
	core := strings.Split(s, ".")
	if len(core) != 3 {
		return semverParts{}, false
	}
	if !isValidSemverNumeric(core[0]) || !isValidSemverNumeric(core[1]) || !isValidSemverNumeric(core[2]) {
		return semverParts{}, false
	}
	var pre []string
	if prePart != "" {
		pre = strings.Split(prePart, ".")
		for _, id := range pre {
			if !isValidSemverPrereleaseID(id) {
				return semverParts{}, false
			}
		}
	}
	return semverParts{major: core[0], minor: core[1], patch: core[2], pre: pre}, true
}

// compareSemver compares two semantic versions according to SemVer 2.0.0.
// Returns (-1, true) if a < b, (0, true) if a == b, (1, true) if a > b, or (0, false) if either is invalid.
func compareSemver(a, b string) (int, bool) {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	if cmp := compareCanonicalDecimal(pa.major, pb.major); cmp != 0 {
		return cmp, true
	}
	if cmp := compareCanonicalDecimal(pa.minor, pb.minor); cmp != 0 {
		return cmp, true
	}
	if cmp := compareCanonicalDecimal(pa.patch, pb.patch); cmp != 0 {
		return cmp, true
	}
	// Release > prerelease.
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, true
	}
	if len(pa.pre) == 0 {
		return 1, true
	}
	if len(pb.pre) == 0 {
		return -1, true
	}
	minLen := len(pa.pre)
	if len(pb.pre) < minLen {
		minLen = len(pb.pre)
	}
	for i := 0; i < minLen; i++ {
		if pa.pre[i] == pb.pre[i] {
			continue
		}
		numA := isSemverAllDigits(pa.pre[i])
		numB := isSemverAllDigits(pb.pre[i])
		switch {
		case numA && numB:
			if cmp := compareCanonicalDecimal(pa.pre[i], pb.pre[i]); cmp != 0 {
				return cmp, true
			}
		case numA && !numB:
			return -1, true
		case !numA && numB:
			return 1, true
		default:
			if pa.pre[i] < pb.pre[i] {
				return -1, true
			}
			return 1, true
		}
	}
	if len(pa.pre) < len(pb.pre) {
		return -1, true
	}
	if len(pa.pre) > len(pb.pre) {
		return 1, true
	}
	return 0, true
}

func isNewerVersion(latest, current string) bool {
	if isDevVersion(current) || strings.TrimSpace(latest) == "" {
		return false
	}
	cmp, ok := compareSemver(latest, current)
	return ok && cmp > 0
}

// detectInstallMethod inspects a resolved executable path using pure cross-platform path math.
func detectInstallMethod(execPath string) installMethod {
	trimmed := strings.TrimSpace(execPath)
	if trimmed == "" {
		return installMethodStandalone
	}
	slash := strings.ReplaceAll(trimmed, "\\", "/")
	lower := strings.ToLower(slash)

	if strings.Contains(lower, "/cellar/babel") ||
		strings.Contains(lower, "/opt/homebrew/") ||
		strings.Contains(lower, "/home/linuxbrew/") ||
		strings.Contains(lower, "/usr/local/cellar/babel") {
		return installMethodHomebrew
	}

	if strings.Contains(lower, "/scoop/apps/babel-compiler/") ||
		strings.Contains(lower, "/scoop/shims/babel") {
		return installMethodScoop
	}

	if strings.Contains(lower, "/go-build") ||
		strings.HasSuffix(lower, ".test") ||
		strings.HasSuffix(lower, ".test.exe") ||
		strings.Contains(lower, "/babelcompiler/bin/") ||
		strings.Contains(lower, "/babel-compiler/bin/") ||
		strings.Contains(lower, "/babel-go/") {
		return installMethodDev
	}

	return installMethodStandalone
}

func isInsideGitRepoBin(resolvedPath string) bool {
	dir := filepath.Dir(resolvedPath)
	if !strings.EqualFold(filepath.Base(dir), "bin") {
		return false
	}
	parent := filepath.Dir(dir)
	if parent == "" || parent == dir {
		return false
	}
	if _, err := os.Stat(filepath.Join(parent, ".git")); err == nil {
		return true
	}
	return false
}

func detectEffectiveInstallMethod(execPath, currentVer string) (installMethod, string) {
	resolved := strings.TrimSpace(execPath)
	if resolved != "" {
		if realPath, err := filepath.EvalSymlinks(resolved); err == nil && realPath != "" {
			resolved = realPath
		}
	}
	method := detectInstallMethod(resolved)
	if method == installMethodStandalone {
		if resolved != "" && isInsideGitRepoBin(resolved) {
			return installMethodDev, resolved
		}
		if isDevVersion(currentVer) {
			return installMethodDev, resolved
		}
	}
	return method, resolved
}

func upgradeRepo() string {
	if v := strings.TrimSpace(os.Getenv("BABEL_REPO")); v != "" {
		return strings.Trim(v, "/")
	}
	return defaultUpgradeRepo
}

func upgradeReleaseLatestURL() string {
	if base := strings.TrimSpace(os.Getenv("BABEL_RELEASE_BASE")); base != "" {
		trimmed := strings.TrimRight(base, "/")
		if strings.HasSuffix(trimmed, "/releases/latest") {
			return trimmed
		}
		return trimmed + "/releases/latest"
	}
	return "https://github.com/" + upgradeRepo() + "/releases/latest"
}

func upgradeDownloadBaseURL() string {
	if base := strings.TrimSpace(os.Getenv("BABEL_DOWNLOAD_BASE")); base != "" {
		return strings.TrimRight(base, "/")
	}
	if base := strings.TrimSpace(os.Getenv("BABEL_RELEASE_BASE")); base != "" {
		trimmed := strings.TrimRight(base, "/")
		trimmed = strings.TrimSuffix(trimmed, "/releases/latest")
		return trimmed + "/releases/download"
	}
	return "https://github.com/" + upgradeRepo() + "/releases/download"
}

func extractTagFromReleaseURL(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	const marker = "/releases/tag/"
	idx := strings.Index(u.Path, marker)
	if idx < 0 {
		return "", false
	}
	rest := strings.Trim(u.Path[idx+len(marker):], "/")
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	if !isValidReleaseTag(rest) {
		return "", false
	}
	return rest, true
}

func newUpgradeHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

// resolveLatestReleaseTag discovers the newest Babel release tag without consuming
// GitHub API rate limits by following the /releases/latest HTTP redirect, falling
// back to the Releases API only when redirect resolution fails.
func resolveLatestReleaseTag(ctx context.Context, client *http.Client) (string, error) {
	if client == nil {
		client = newUpgradeHTTPClient(upgradeResolveTimeout)
	}
	latestURL := upgradeReleaseLatestURL()
	var capturedTag string

	redirectClient := *client
	redirectClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if tag, ok := extractTagFromReleaseURL(req.URL); ok {
			capturedTag = tag
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects while resolving latest release")
		}
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return "", sanitizeOutboundError(err)
	}
	req.Header.Set("User-Agent", "babel-compiler/"+version)

	resp, redirectErr := redirectClient.Do(req)
	if redirectErr != nil {
		redirectErr = sanitizeOutboundError(redirectErr)
	}
	if redirectErr == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if capturedTag != "" {
			return capturedTag, nil
		}
		if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
			if locURL, parseErr := resp.Request.URL.Parse(loc); parseErr == nil {
				if tag, ok := extractTagFromReleaseURL(locURL); ok {
					return tag, nil
				}
			}
		}
		if tag, ok := extractTagFromReleaseURL(resp.Request.URL); ok {
			return tag, nil
		}
		redirectErr = fmt.Errorf("release redirect from %s did not resolve to a tag (HTTP %d)", sanitizeURLCredentialsForDisplay(latestURL), resp.StatusCode)
	}

	// Fallback to GitHub Releases API only when not pinned to a custom release base (or when API URL explicitly provided).
	apiURL := strings.TrimSpace(os.Getenv("BABEL_RELEASE_API_URL"))
	if apiURL == "" && strings.TrimSpace(os.Getenv("BABEL_RELEASE_BASE")) == "" {
		apiURL = "https://api.github.com/repos/" + upgradeRepo() + "/releases/latest"
	}
	if apiURL == "" {
		return "", redirectErr
	}

	apiReq, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", redirectErr
	}
	apiReq.Header.Set("Accept", "application/vnd.github+json")
	apiReq.Header.Set("User-Agent", "babel-compiler/"+version)

	apiResp, err := client.Do(apiReq)
	if err != nil {
		return "", fmt.Errorf("%v (API fallback: %w)", redirectErr, sanitizeOutboundError(err))
	}
	defer apiResp.Body.Close()
	if apiResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%v (API fallback HTTP %d)", redirectErr, apiResp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(apiResp.Body, 256*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("%v (API fallback decode: %w)", redirectErr, err)
	}
	tag := strings.TrimSpace(payload.TagName)
	if !isValidReleaseTag(tag) {
		return "", fmt.Errorf("invalid release tag from API: %q", tag)
	}
	return tag, nil
}

func isUpdateCheckDisabled() bool {
	for _, key := range []string{"BABEL_NO_UPDATE_CHECK", "DO_NOT_TRACK"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v == "1" || strings.EqualFold(v, "true") {
			return true
		}
	}
	return false
}

func updateCheckCachePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("cannot resolve user home directory")
	}
	absHome, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	return filepath.Join(absHome, ".babel_runtime", "update-check.json"), nil
}

func readUpdateCheckCache() (updateCheckCacheEntry, bool) {
	cachePath, err := updateCheckCachePath()
	if err != nil {
		return updateCheckCacheEntry{}, false
	}
	data, err := readBoundedRegularFile(cachePath, 16*1024)
	if err != nil {
		return updateCheckCacheEntry{}, false
	}
	var entry updateCheckCacheEntry
	if json.Unmarshal(data, &entry) != nil || entry.CheckedAt.IsZero() {
		return updateCheckCacheEntry{}, false
	}
	return entry, true
}

func writeUpdateCheckCache(entry updateCheckCacheEntry) {
	cachePath, err := updateCheckCachePath()
	if err != nil {
		return
	}
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || !isOwnedByCurrentUser(dirInfo) {
		return
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".update-check-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(data)
	chmodErr := tmp.Chmod(0600)
	closeErr := tmp.Close()
	if wErr == nil && (runtime.GOOS == "windows" || chmodErr == nil) && closeErr == nil {
		if os.Rename(tmpName, cachePath) == nil {
			return
		}
	}
	_ = os.Remove(tmpName)
}

// checkCachedUpdate performs a passive, cached release check (24h success TTL, 1h failure backoff).
// Honors BABEL_NO_UPDATE_CHECK=1 and DO_NOT_TRACK=1 with zero network calls, and never writes to stdout.
func checkCachedUpdate(ctx context.Context, currentVer string) updateCheckResult {
	if isUpdateCheckDisabled() {
		return updateCheckResult{}
	}
	now := upgradeNowFunc().UTC()

	if cached, ok := readUpdateCheckCache(); ok {
		age := now.Sub(cached.CheckedAt)
		if age < 0 {
			age = 0
		}
		if !cached.Failed && cached.LatestVersion != "" && age < updateCheckSuccessTTL {
			return updateCheckResult{
				CurrentVersion:  currentVer,
				LatestVersion:   cached.LatestVersion,
				UpdateAvailable: isNewerVersion(cached.LatestVersion, currentVer),
				CheckedAt:       cached.CheckedAt,
			}
		}
		if cached.Failed && age < updateCheckFailureTTL {
			return updateCheckResult{
				CurrentVersion: currentVer,
				CheckedAt:      cached.CheckedAt,
				Err:            cached.Err,
			}
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()

	latest, err := resolveLatestReleaseTag(checkCtx, newUpgradeHTTPClient(updateCheckTimeout))
	if err != nil {
		sanitizedErr := sanitizeOutboundError(err).Error()
		writeUpdateCheckCache(updateCheckCacheEntry{
			CheckedAt: now,
			Failed:    true,
			Err:       sanitizedErr,
		})
		return updateCheckResult{
			CurrentVersion: currentVer,
			CheckedAt:      now,
			Err:            sanitizedErr,
		}
	}

	writeUpdateCheckCache(updateCheckCacheEntry{
		LatestVersion: latest,
		CheckedAt:     now,
	})
	return updateCheckResult{
		CurrentVersion:  currentVer,
		LatestVersion:   latest,
		UpdateAvailable: isNewerVersion(latest, currentVer),
		CheckedAt:       now,
	}
}

func releaseAssetSpec(tag, goos, goarch string) (assetName, binaryName string, isZip bool, err error) {
	var osLabel, ext string
	switch goos {
	case "darwin":
		osLabel = "macos"
		ext = ".tar.gz"
		binaryName = "babel"
	case "linux":
		osLabel = "linux"
		ext = ".tar.gz"
		binaryName = "babel"
	case "windows":
		osLabel = "windows"
		ext = ".zip"
		binaryName = "babel.exe"
		isZip = true
	default:
		return "", "", false, fmt.Errorf("unsupported OS: %s", goos)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", "", false, fmt.Errorf("unsupported architecture: %s", goarch)
	}
	assetName = fmt.Sprintf("babel_%s_%s_%s%s", tag, osLabel, goarch, ext)
	return assetName, binaryName, isZip, nil
}

func parseSHA256Sums(data []byte, assetName string) (string, error) {
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = strings.TrimPrefix(name, "./")
		if name != assetName {
			continue
		}
		if len(digest) != 64 {
			return "", fmt.Errorf("invalid SHA256 digest length for %s", assetName)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return "", fmt.Errorf("invalid SHA256 hex for %s: %w", assetName, err)
		}
		return digest, nil
	}
	return "", fmt.Errorf("checksum entry for %s not found in SHA256SUMS", assetName)
}

func isSafeArchiveEntryPath(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", false
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return "", false
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	// Reject Windows drive letters like C:/foo.
	if len(slash) >= 2 && slash[1] == ':' {
		return "", false
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := strings.TrimPrefix(path.Clean(slash), "./")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

func extractBinaryFromTarGz(archivePath, binaryName string) ([]byte, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("open gzip stream: %w", err)
	}
	defer gzr.Close()

	limitedGzr := &io.LimitedReader{R: gzr, N: upgradeDownloadLimit + 1}
	tr := tar.NewReader(limitedGzr)
	entries := 0
	for {
		hdr, err := tr.Next()
		if limitedGzr.N <= 0 {
			return nil, fmt.Errorf("tar.gz archive exceeds decompressed size limit (%d bytes)", upgradeDownloadLimit)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar entry: %w", err)
		}
		entries++
		if entries > upgradeMaxTarEntries {
			return nil, fmt.Errorf("tar.gz archive exceeds maximum entry count (%d)", upgradeMaxTarEntries)
		}
		cleaned, safe := isSafeArchiveEntryPath(hdr.Name)
		if !safe {
			return nil, fmt.Errorf("unsafe archive path rejected: %q", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return nil, fmt.Errorf("unsafe link entry rejected in archive: %q", hdr.Name)
		}
		if hdr.Size > upgradeDownloadLimit {
			return nil, fmt.Errorf("tar.gz archive entry %q exceeds decompressed size limit (%d bytes)", hdr.Name, upgradeDownloadLimit)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if cleaned != binaryName {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, upgradeDownloadLimit+1))
		if limitedGzr.N <= 0 {
			return nil, fmt.Errorf("tar.gz archive exceeds decompressed size limit (%d bytes)", upgradeDownloadLimit)
		}
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if int64(len(data)) > upgradeDownloadLimit {
			return nil, fmt.Errorf("extracted binary %s exceeds size limit", binaryName)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("extracted binary %s is empty", binaryName)
		}
		return data, nil
	}
	return nil, fmt.Errorf("binary %s not found in tar.gz archive", binaryName)
}

func extractBinaryFromZip(archivePath, binaryName string) ([]byte, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	defer zr.Close()

	if len(zr.File) > upgradeMaxTarEntries {
		return nil, fmt.Errorf("zip archive exceeds maximum entry count (%d)", upgradeMaxTarEntries)
	}

	for _, f := range zr.File {
		cleaned, safe := isSafeArchiveEntryPath(f.Name)
		if !safe {
			return nil, fmt.Errorf("unsafe zip entry path rejected: %q", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe symlink entry rejected in zip: %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !strings.EqualFold(cleaned, binaryName) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(io.LimitReader(rc, upgradeDownloadLimit+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("extract %s from zip: %w", binaryName, readErr)
		}
		if int64(len(data)) > upgradeDownloadLimit {
			return nil, fmt.Errorf("extracted binary %s exceeds size limit", binaryName)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("extracted binary %s is empty", binaryName)
		}
		return data, nil
	}
	return nil, fmt.Errorf("binary %s not found in zip archive", binaryName)
}

func downloadAndVerifyReleaseBinary(ctx context.Context, client *http.Client, tag, goos, goarch string) ([]byte, string, string, error) {
	assetName, binaryName, isZip, err := releaseAssetSpec(tag, goos, goarch)
	if err != nil {
		return nil, "", "", err
	}
	if client == nil {
		client = newUpgradeHTTPClient(upgradeHTTPClientTimeout)
	}
	base := upgradeDownloadBaseURL()

	// 1. Download SHA256SUMS first.
	sumsURL := fmt.Sprintf("%s/%s/SHA256SUMS", base, tag)
	sumsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return nil, "", "", sanitizeOutboundError(err)
	}
	sumsReq.Header.Set("User-Agent", "babel-compiler/"+version)
	sumsResp, err := client.Do(sumsReq)
	if err != nil {
		return nil, "", "", fmt.Errorf("download SHA256SUMS: %w", sanitizeOutboundError(err))
	}
	sumsData, readErr := io.ReadAll(io.LimitReader(sumsResp.Body, upgradeSumsLimit+1))
	_ = sumsResp.Body.Close()
	if readErr != nil {
		return nil, "", "", fmt.Errorf("read SHA256SUMS: %w", readErr)
	}
	if sumsResp.StatusCode != http.StatusOK {
		return nil, "", "", fmt.Errorf("download SHA256SUMS failed (HTTP %d)", sumsResp.StatusCode)
	}
	if int64(len(sumsData)) > upgradeSumsLimit {
		return nil, "", "", fmt.Errorf("SHA256SUMS exceeds size limit")
	}
	expectedHash, err := parseSHA256Sums(sumsData, assetName)
	if err != nil {
		return nil, "", "", err
	}

	// 2. Download archive to temp file while streaming SHA256.
	tmpDir, err := os.MkdirTemp("", "babel-upgrade-*")
	if err != nil {
		return nil, "", "", err
	}
	defer os.RemoveAll(tmpDir)

	archivePath := filepath.Join(tmpDir, assetName)
	assetURL := fmt.Sprintf("%s/%s/%s", base, tag, assetName)
	assetReq, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, "", "", sanitizeOutboundError(err)
	}
	assetReq.Header.Set("User-Agent", "babel-compiler/"+version)
	assetResp, err := client.Do(assetReq)
	if err != nil {
		return nil, "", "", fmt.Errorf("download %s: %w", assetName, sanitizeOutboundError(err))
	}
	if assetResp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(assetResp.Body, 4096))
		_ = assetResp.Body.Close()
		return nil, "", "", fmt.Errorf("download %s failed (HTTP %d)", assetName, assetResp.StatusCode)
	}

	outFile, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		_ = assetResp.Body.Close()
		return nil, "", "", err
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(outFile, hasher), io.LimitReader(assetResp.Body, upgradeDownloadLimit+1))
	_ = assetResp.Body.Close()
	closeErr := outFile.Close()
	if copyErr != nil {
		return nil, "", "", fmt.Errorf("save %s: %w", assetName, copyErr)
	}
	if closeErr != nil {
		return nil, "", "", closeErr
	}
	if written > upgradeDownloadLimit {
		return nil, "", "", fmt.Errorf("release archive %s exceeds size limit", assetName)
	}

	// 3. Verify SHA256 strictly before extracting or touching target binary.
	actualHash := strings.ToLower(hex.EncodeToString(hasher.Sum(nil)))
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return nil, "", "", fmt.Errorf("SHA256 checksum mismatch for %s: expected %s, got %s", assetName, expectedHash, actualHash)
	}

	// 4. Extract target binary with path traversal protection.
	var binBytes []byte
	if isZip {
		binBytes, err = extractBinaryFromZip(archivePath, binaryName)
	} else {
		binBytes, err = extractBinaryFromTarGz(archivePath, binaryName)
	}
	if err != nil {
		return nil, "", "", err
	}
	return binBytes, assetName, actualHash, nil
}

func cleanupStaleOldBinaries(targetPath string) {
	dir := filepath.Dir(targetPath)
	prefix := filepath.Base(targetPath) + ".old-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

// replaceBinaryTransactionalSwap implements Windows-safe transactional rename-aside swap
// with rollback on failure and best-effort cleanup of stale .old-* files.
func replaceBinaryTransactionalSwap(targetPath string, newBinary []byte) error {
	cleanupStaleOldBinaries(targetPath)

	dir := filepath.Dir(targetPath)
	token, err := randomHexBytes(4)
	if err != nil {
		token = strconv.FormatInt(upgradeNowFunc().UnixNano(), 16)
	}

	staged, err := os.CreateTemp(dir, ".babel-upgrade-*")
	if err != nil {
		return fmt.Errorf("create staging file in %s: %w", dir, err)
	}
	stagedPath := staged.Name()
	keepStaged := false
	defer func() {
		if !keepStaged {
			_ = os.Remove(stagedPath)
		}
	}()

	if _, err := staged.Write(newBinary); err != nil {
		_ = staged.Close()
		return fmt.Errorf("write staging binary: %w", err)
	}
	if err := staged.Chmod(0755); err != nil && runtime.GOOS != "windows" {
		_ = staged.Close()
		return fmt.Errorf("chmod staging binary: %w", err)
	}
	if err := staged.Sync(); err != nil {
		_ = staged.Close()
		return fmt.Errorf("fsync staging binary: %w", err)
	}
	if err := staged.Close(); err != nil {
		return fmt.Errorf("close staging binary: %w", err)
	}

	oldPath := targetPath + ".old-" + token
	hadExisting := false
	if _, statErr := os.Lstat(targetPath); statErr == nil {
		if err := os.Rename(targetPath, oldPath); err != nil {
			return fmt.Errorf("rename existing binary aside: %w", err)
		}
		hadExisting = true
	}

	if err := os.Rename(stagedPath, targetPath); err != nil {
		if hadExisting {
			_ = os.Rename(oldPath, targetPath)
		}
		return fmt.Errorf("install staged binary into %s: %w", targetPath, err)
	}
	keepStaged = true

	if hadExisting {
		_ = os.Remove(oldPath)
	}
	return nil
}

func parseReportedVersion(output []byte) string {
	trimmed := strings.TrimSpace(string(output))
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var doc struct {
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(trimmed), &doc) == nil && strings.TrimSpace(doc.Version) != "" {
			return strings.TrimSpace(doc.Version)
		}
	}
	// Parse "Babel v2.3.0 (...)" or bare "v2.3.0".
	firstLine := strings.Split(trimmed, "\n")[0]
	fields := strings.Fields(firstLine)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "babel") {
		return strings.TrimSpace(fields[1])
	}
	if len(fields) >= 1 {
		return strings.TrimSpace(fields[0])
	}
	return ""
}

func findAllBabelOnPATH() []string {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return nil
	}
	binName := "babel"
	if upgradeCurrentGOOS() == "windows" {
		binName = "babel.exe"
	}
	var found []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(pathEnv) {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		candidate := filepath.Join(dir, binName)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if upgradeCurrentGOOS() != "windows" && info.Mode()&0111 == 0 {
			continue
		}
		clean := filepath.Clean(candidate)
		if !seen[clean] {
			seen[clean] = true
			found = append(found, clean)
		}
	}
	return found
}

func verifyResolvedVersion(ctx context.Context, expectedTag string) pathVerificationResult {
	res := pathVerificationResult{
		ExpectedVersion: expectedTag,
		Shadows:         findAllBabelOnPATH(),
	}
	binName := "babel"
	if upgradeCurrentGOOS() == "windows" {
		binName = "babel.exe"
	}
	found, err := upgradeLookPathFunc(binName)
	if err != nil {
		res.Missing = true
		res.Err = err.Error()
		return res
	}
	res.FoundPath = found

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	out, runErr := upgradeRunCmdFunc(probeCtx, found, "version", "--json")
	reported := ""
	if runErr == nil {
		reported = parseReportedVersion(out)
	}
	if reported == "" {
		out2, runErr2 := upgradeRunCmdFunc(probeCtx, found, "-version")
		if runErr2 == nil {
			reported = parseReportedVersion(out2)
		} else if runErr != nil {
			res.Err = runErr2.Error()
			return res
		}
	}
	res.ReportedVersion = reported
	if reported != "" && normalizeSemver(reported) == normalizeSemver(expectedTag) {
		res.Matched = true
	}
	return res
}

func reorderUpgradeArgs(args []string) []string {
	var flags []string
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func runUpgradeCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("babel upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}

	checkOnly := fs.Bool("check", false, cliText("仅检查最新版本而不安装", "Check for latest version without installing"))
	forceFlag := fs.Bool("force", false, cliText("强制重新安装（含开发版或同版本覆盖）", "Force reinstall even on dev builds or same version"))
	forceShort := fs.Bool("f", false, cliText("--force 简写", "Shorthand for --force"))
	noRefresh := fs.Bool("no-refresh", false, cliText("升级后跳过已安装 Agent 集成刷新", "Skip post-upgrade install --refresh"))
	jsonOut := fs.Bool("json", false, cliText("以 JSON 格式输出结果", "Output machine-readable JSON"))

	if err := fs.Parse(reorderUpgradeArgs(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printSubcommandHelp("upgrade", stdout, stderr)
			return 0
		}
		return 2
	}
	force := *forceFlag || *forceShort
	if fs.NArg() > 1 {
		msg := cliText("babel upgrade 最多接受一个目标版本号参数", "babel upgrade accepts at most one target version argument")
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{"status": "error", "error": msg})
			return 2
		}
		fmt.Fprintf(stderr, "[Error] %s\n", msg)
		return 2
	}

	var requestedTag string
	if fs.NArg() == 1 {
		tag, err := normalizeReleaseTag(fs.Arg(0))
		if err != nil {
			return writeCLIError(stderr, stdout, *jsonOut, err.Error())
		}
		requestedTag = tag
	}

	ui := newCLIUI(stdout, stderr)
	ctx := context.Background()

	execPath, execErr := upgradeExecutableFunc()
	method, resolvedPath := detectEffectiveInstallMethod(execPath, version)

	if !*jsonOut {
		ui.Intro(cliText("Babel 升级", "Babel Upgrade"))
		ui.Info(fmt.Sprintf("%s: %s (%s)",
			cliText("当前版本", "Current version"),
			version,
			string(method),
		))
	}

	// Resolve target version.
	targetTag := requestedTag
	if targetTag == "" {
		resolveCtx, cancel := context.WithTimeout(ctx, upgradeResolveTimeout)
		latest, err := resolveLatestReleaseTag(resolveCtx, newUpgradeHTTPClient(upgradeResolveTimeout))
		cancel()
		if err != nil {
			msg := fmt.Sprintf(cliText("无法获取最新版本: %v", "failed to check latest release: %v"), err)
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "error",
					"current_version": version,
					"install_method":  string(method),
					"error":           msg,
				})
				return 1
			}
			ui.StepErr(msg)
			return 1
		}
		targetTag = latest
		writeUpdateCheckCache(updateCheckCacheEntry{
			LatestVersion: targetTag,
			CheckedAt:     upgradeNowFunc().UTC(),
		})
	}

	cmp, cmpOK := compareSemver(targetTag, version)
	alreadyUpToDate := cmpOK && (cmp == 0 || (requestedTag == "" && cmp < 0))
	updateAvailable := cmpOK && cmp > 0

	// --check mode: report and exit without modifying anything.
	if *checkOnly {
		upgradeCmd := "babel upgrade"
		switch method {
		case installMethodHomebrew:
			upgradeCmd = "brew upgrade babel-compiler"
		case installMethodScoop:
			upgradeCmd = "scoop update babel-compiler"
		case installMethodDev:
			upgradeCmd = "git pull && go build -o ./babel ./babel-go"
		}
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"status":           "checked",
				"current_version":  version,
				"latest_version":   targetTag,
				"update_available": updateAvailable,
				"up_to_date":       alreadyUpToDate,
				"install_method":   string(method),
				"executable":       resolvedPath,
				"upgrade_command":  upgradeCmd,
			})
			return 0
		}
		switch {
		case alreadyUpToDate && cmp < 0:
			ui.StepDone(fmt.Sprintf(cliText("当前版本 %s 已新于最新正式版 (%s)", "Current version %s is newer than latest release (%s)"), version, targetTag))
		case alreadyUpToDate:
			ui.StepDone(fmt.Sprintf(cliText("已是最新版本 (%s)", "Already up to date (%s)"), targetTag))
		case method == installMethodDev:
			ui.StepWarn(fmt.Sprintf(cliText("当前为开发构建 (%s)，最新正式版为 %s", "Running dev build (%s); latest release is %s"), version, targetTag))
			ui.Info(fmt.Sprintf(cliText("更新命令: %s（或 babel upgrade --force）", "Update with: %s (or babel upgrade --force)"), upgradeCmd))
		case updateAvailable:
			ui.StepWarn(fmt.Sprintf(cliText("发现新版本: %s -> %s", "Update available: %s -> %s"), version, targetTag))
			ui.Info(fmt.Sprintf(cliText("升级命令: %s", "Upgrade with: %s"), upgradeCmd))
		default:
			ui.Info(fmt.Sprintf(cliText("当前版本 %s，目标版本 %s", "Current %s, target %s"), version, targetTag))
		}
		ui.Outro(cliText("检查完成", "Check complete"))
		return 0
	}

	// Homebrew and Scoop only upgrade to the formula/manifest latest version; reject explicit version pins cleanly.
	if requestedTag != "" && (method == installMethodHomebrew || method == installMethodScoop) {
		standaloneHint := fmt.Sprintf("install.sh --version %s", requestedTag)
		mgrName := "Homebrew"
		if method == installMethodScoop {
			mgrName = "Scoop"
			standaloneHint = fmt.Sprintf("install.ps1 -Version %s", requestedTag)
		}
		msg := fmt.Sprintf(cliText(
			"%s 安装不支持指定版本升级 (%s)；请运行 `babel upgrade` 升级至最新版，或使用独立安装脚本安装指定版本（`%s`）。",
			"%s installs do not support upgrading to an explicit version (%s); run `babel upgrade` for the latest release, or install a specific tag with standalone `%s`.",
		), mgrName, requestedTag, standaloneHint)
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"status":            "error",
				"current_version":   version,
				"requested_version": requestedTag,
				"install_method":    string(method),
				"error":             msg,
			})
			return 1
		}
		ui.StepErr(msg)
		return 1
	}

	// Skip if already at (or ahead of, for bare upgrade) target version unless --force.
	if alreadyUpToDate && !force {
		if *jsonOut {
			_ = writeCLIJSON(stdout, map[string]any{
				"status":          "up_to_date",
				"current_version": version,
				"target_version":  targetTag,
				"install_method":  string(method),
			})
			return 0
		}
		if cmp < 0 {
			ui.StepDone(fmt.Sprintf(cliText("当前版本 %s 已新于最新正式版 %s，跳过降级（可用 --force 强制覆盖）", "Current version %s is newer than latest release %s; skipping downgrade (use --force to reinstall)"), version, targetTag))
		} else {
			ui.StepDone(fmt.Sprintf(cliText("已是目标版本 %s，无需升级（可用 --force 强制重装）", "Already at %s (use --force to reinstall)"), targetTag))
		}
		ui.Outro(cliText("完成", "Done"))
		return 0
	}

	// Handle dev / Homebrew / Scoop / Standalone dispatch.
	var (
		assetName      string
		verifiedSHA256 string
		pkgMgrOutput   string
	)
	switch method {
	case installMethodDev:
		if !force {
			msg := cliText(
				"检测到本地开发/源码构建，默认拒绝自覆盖；请使用 `git pull && go build -o ./babel ./babel-go` 重新编译，或传入 `--force` 强制替换为正式二进制。",
				"Detected local dev/source build; refusing self-overwrite without --force. Run `git pull && go build -o ./babel ./babel-go` or pass `--force` to replace in place.",
			)
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "skipped_dev",
					"current_version": version,
					"target_version":  targetTag,
					"install_method":  string(method),
					"executable":      resolvedPath,
					"error":           msg,
				})
				return 1
			}
			ui.StepWarn(msg)
			return 1
		}
		// Fall through to standalone binary replacement when --force is explicitly given.
		fallthrough

	case installMethodStandalone:
		if execErr != nil || resolvedPath == "" {
			return writeCLIError(stderr, stdout, *jsonOut, fmt.Sprintf(cliText("无法定位当前可执行文件路径: %v", "cannot resolve executable path: %v"), execErr))
		}
		if !*jsonOut {
			ui.Step(fmt.Sprintf(cliText("正在下载并校验 %s (%s/%s)...", "Downloading and verifying %s (%s/%s)..."), targetTag, upgradeCurrentGOOS(), upgradeCurrentGOARCH()))
		}
		dlCtx, cancel := context.WithTimeout(ctx, upgradeHTTPClientTimeout)
		binBytes, gotAsset, gotSHA, dlErr := downloadAndVerifyReleaseBinary(dlCtx, newUpgradeHTTPClient(upgradeHTTPClientTimeout), targetTag, upgradeCurrentGOOS(), upgradeCurrentGOARCH())
		cancel()
		if dlErr != nil {
			msg := fmt.Sprintf(cliText("下载或校验失败: %v", "download or verification failed: %v"), dlErr)
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "error",
					"current_version": version,
					"target_version":  targetTag,
					"install_method":  string(method),
					"error":           msg,
				})
				return 1
			}
			ui.StepErr(msg)
			return 1
		}
		assetName = gotAsset
		verifiedSHA256 = gotSHA
		if !*jsonOut {
			ui.StepDone(fmt.Sprintf(cliText("SHA256 校验通过 (%s)", "SHA256 verified (%s)"), verifiedSHA256[:12]))
			ui.Step(fmt.Sprintf(cliText("正在原子替换 %s...", "Replacing %s atomically..."), resolvedPath))
		}
		if err := replaceBinaryAtomic(resolvedPath, binBytes); err != nil {
			msg := fmt.Sprintf(cliText("替换二进制失败: %v", "failed to replace binary: %v"), err)
			if *jsonOut {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "error",
					"current_version": version,
					"target_version":  targetTag,
					"install_method":  string(method),
					"executable":      resolvedPath,
					"error":           msg,
				})
				return 1
			}
			ui.StepErr(msg)
			return 1
		}
		if !*jsonOut {
			ui.StepDone(fmt.Sprintf(cliText("已更新至 %s (%s)", "Upgraded to %s (%s)"), targetTag, resolvedPath))
		}

	case installMethodHomebrew:
		if !*jsonOut {
			ui.Step(cliText("检测到 Homebrew 安装，执行 `brew upgrade babel-compiler`...", "Homebrew install detected; running `brew upgrade babel-compiler`..."))
			if err := upgradeStreamCmdFunc(ctx, stdout, stderr, "brew", "upgrade", "babel-compiler"); err != nil {
				ui.StepErr(fmt.Sprintf(cliText("brew 升级失败: %v", "brew upgrade failed: %v"), err))
				return 1
			}
			ui.StepDone(cliText("Homebrew 升级完成", "Homebrew upgrade complete"))
		} else {
			out, err := upgradeRunCmdFunc(ctx, "brew", "upgrade", "babel-compiler")
			pkgMgrOutput = strings.TrimSpace(string(out))
			if err != nil {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "error",
					"install_method":  string(method),
					"upgrade_command": "brew upgrade babel-compiler",
					"output":          pkgMgrOutput,
					"error":           err.Error(),
				})
				return 1
			}
		}

	case installMethodScoop:
		if !*jsonOut {
			ui.Step(cliText("检测到 Scoop 安装，执行 `scoop update babel-compiler`...", "Scoop install detected; running `scoop update babel-compiler`..."))
			if err := upgradeStreamCmdFunc(ctx, stdout, stderr, "scoop", "update", "babel-compiler"); err != nil {
				ui.StepErr(fmt.Sprintf(cliText("scoop 更新失败: %v", "scoop update failed: %v"), err))
				return 1
			}
			ui.StepDone(cliText("Scoop 更新完成", "Scoop update complete"))
		} else {
			out, err := upgradeRunCmdFunc(ctx, "scoop", "update", "babel-compiler")
			pkgMgrOutput = strings.TrimSpace(string(out))
			if err != nil {
				_ = writeCLIJSON(stdout, map[string]any{
					"status":          "error",
					"install_method":  string(method),
					"upgrade_command": "scoop update babel-compiler",
					"output":          pkgMgrOutput,
					"error":           err.Error(),
				})
				return 1
			}
		}
	}

	// Post-upgrade self-healing step 1: PATH verification & shadow detection.
	pathRes := verifyResolvedVersion(ctx, targetTag)
	if !*jsonOut {
		if pathRes.Matched {
			ui.StepDone(fmt.Sprintf(cliText("PATH 中的 babel 已报告 %s (%s)", "babel on your PATH now reports %s (%s)"), targetTag, pathRes.FoundPath))
		} else if pathRes.Missing {
			ui.StepWarn(fmt.Sprintf(cliText("PATH 中未找到 babel，请将 %s 加入 PATH", "babel was not found on your PATH; add %s to PATH"), filepath.Dir(resolvedPath)))
		} else {
			shadowCmd := "which -a babel"
			if upgradeCurrentGOOS() == "windows" {
				shadowCmd = "where babel"
			}
			var detail strings.Builder
			fmt.Fprintf(&detail, cliText("PATH 命中的 %s 报告版本 %s（期望 %s）\n", "PATH resolves %s which reports %s (expected %s)\n"),
				pathRes.FoundPath, firstNonEmpty(pathRes.ReportedVersion, "unknown"), targetTag)
			if resolvedPath != "" {
				fmt.Fprintf(&detail, cliText("本次升级路径: %s\n", "Upgraded binary: %s\n"), resolvedPath)
			}
			if len(pathRes.Shadows) > 1 {
				fmt.Fprintf(&detail, cliText("PATH 中发现多个 babel: %s\n", "Multiple babel binaries on PATH: %s\n"), strings.Join(pathRes.Shadows, ", "))
			}
			fmt.Fprintf(&detail, cliText("排查命令: %s", "Diagnose with: %s"), shadowCmd)
			ui.StepWarn(cliText("检测到 PATH 遮蔽（Shadow Warning）", "PATH shadow detected"))
			ui.Note(cliText("PATH 冲突详情", "PATH shadow details"), detail.String())
		}
	}

	// Post-upgrade self-healing step 2: Refresh configured coding-agent surfaces.
	refreshed := false
	var refreshSummary string
	var refreshErrStr string
	pathMismatch := !pathRes.Missing && !pathRes.Matched
	if !pathMismatch && !*noRefresh && strings.TrimSpace(os.Getenv("BABEL_NO_INSTALL_REFRESH")) != "1" && upgradeHasConfiguredTargetsFunc() {
		var refreshBin string
		if method == installMethodHomebrew || method == installMethodScoop {
			refreshBin = pathRes.FoundPath
		} else {
			refreshBin = resolvedPath
			if refreshBin == "" {
				refreshBin = pathRes.FoundPath
			}
		}
		if refreshBin != "" {
			refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			out, err := upgradeRunCmdFunc(refreshCtx, refreshBin, "install", "--refresh")
			cancel()
			refreshSummary = strings.TrimSpace(string(out))
			if err != nil {
				refreshErrStr = err.Error()
				if !*jsonOut {
					ui.StepWarn(fmt.Sprintf(cliText("已安装集成刷新失败（不影响升级）: %v", "install --refresh failed (upgrade succeeded): %v"), err))
				}
			} else {
				refreshed = true
				if !*jsonOut {
					ui.StepDone(cliText("已刷新本机已配置的编码 Agent 集成 (install --refresh)", "Refreshed configured coding-agent integrations (install --refresh)"))
					if refreshSummary != "" {
						ui.Note(cliText("刷新摘要", "Refresh summary"), refreshSummary)
					}
				}
			}
		}
	}

	// Post-upgrade self-healing step 3: Running local daemon version-drift check.
	liveDaemons := discoverLiveDaemons(targetTag)
	var drifted []daemonInstanceInfo
	for _, d := range liveDaemons {
		if d.VersionDrift {
			drifted = append(drifted, d)
		}
	}
	if !*jsonOut && len(drifted) > 0 {
		var lines []string
		for _, d := range drifted {
			lines = append(lines, fmt.Sprintf("PID %d  %s  (%s -> %s)", d.PID, d.Addr, firstNonEmpty(d.Version, "unknown"), targetTag))
		}
		restartCmd := daemonDriftRestartCmd(liveDaemons)
		lines = append(lines, fmt.Sprintf(cliText(
			"重启方式: %s（或重启已安装的 babel service）",
			"Restart with: %s (or restart your installed babel service)",
		), restartCmd))
		ui.StepWarn(fmt.Sprintf(cliText("检测到 %d 个运行中的旧版本 Babel 代理守护进程", "%d running local Babel daemon(s) still on an older version"), len(drifted)))
		ui.Note(cliText("版本漂移守护进程", "Drifted daemons"), strings.Join(lines, "\n"))
	}

	if *jsonOut {
		payload := map[string]any{
			"status":            "upgraded",
			"previous_version":  version,
			"target_version":    targetTag,
			"install_method":    string(method),
			"executable":        resolvedPath,
			"path_verification": pathRes,
			"refreshed":         refreshed,
			"drifted_daemons":   drifted,
		}
		if assetName != "" {
			payload["asset"] = assetName
		}
		if verifiedSHA256 != "" {
			payload["sha256"] = verifiedSHA256
		}
		if pkgMgrOutput != "" {
			payload["package_manager_output"] = pkgMgrOutput
		}
		if refreshSummary != "" {
			payload["refresh_summary"] = refreshSummary
		}
		if refreshErrStr != "" {
			payload["refresh_error"] = refreshErrStr
		}
		_ = writeCLIJSON(stdout, payload)
		return 0
	}

	ui.Outro(fmt.Sprintf(cliText("Babel 已就绪 (%s)", "Babel ready (%s)"), targetTag))
	return 0
}
