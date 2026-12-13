package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

func parseRelativeSHA256Manifest(content string) (map[string]string, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	out := make(map[string]string)
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if len(line) <= 65 {
			return nil, fmt.Errorf("ui manifest line %d is malformed", i+1)
		}
		hexPart := line[:64]
		if !sha256HexPattern.MatchString(hexPart) {
			return nil, fmt.Errorf("ui manifest line %d has invalid SHA256 digest", i+1)
		}
		if line[64] != ' ' && line[64] != '\t' {
			return nil, fmt.Errorf("ui manifest line %d missing whitespace separator", i+1)
		}
		rel := strings.TrimSpace(line[64:])
		rel = strings.TrimPrefix(rel, "*")
		rel = strings.TrimSpace(rel)
		if rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("ui manifest line %d has invalid relative path %q", i+1, rel)
		}
		if _, dup := out[rel]; dup {
			return nil, fmt.Errorf("ui manifest contains duplicate path %q", rel)
		}
		out[rel] = strings.ToLower(hexPart)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ui manifest contains no entries")
	}
	return out, nil
}

func computeDirSHA256Manifest(dir string) (map[string]string, string, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, "", fmt.Errorf("stat ui dist dir %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, "", fmt.Errorf("ui dist path is not a directory: %s", dir)
	}
	hashes := make(map[string]string)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == dir {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("ui dist contains disallowed symlink: %s", p)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("ui dist contains non-regular file: %s", p)
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		hashes[rel] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if len(hashes) == 0 {
		return nil, "", fmt.Errorf("ui dist directory %s contains no files", dir)
	}
	keys := make([]string, 0, len(hashes))
	for k := range hashes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s  %s\n", hashes[k], k)
	}
	return hashes, b.String(), nil
}

func verifyUIDistManifest(uiDistDir, manifestPath string) error {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("read ui manifest %s: %w", manifestPath, err)
	}
	expected, err := parseRelativeSHA256Manifest(string(raw))
	if err != nil {
		return err
	}
	if _, ok := expected["index.html"]; !ok {
		return fmt.Errorf("ui manifest %s is missing required entry index.html", manifestPath)
	}
	actual, _, err := computeDirSHA256Manifest(uiDistDir)
	if err != nil {
		return err
	}

	expectedKeys := make([]string, 0, len(expected))
	for k := range expected {
		expectedKeys = append(expectedKeys, k)
	}
	sort.Strings(expectedKeys)
	for _, rel := range expectedKeys {
		gotHash, ok := actual[rel]
		if !ok {
			return fmt.Errorf("ui dist %s missing expected file %s", uiDistDir, rel)
		}
		if gotHash != expected[rel] {
			return fmt.Errorf("ui dist %s digest mismatch for %s: got %s, want %s", uiDistDir, rel, gotHash, expected[rel])
		}
	}

	actualKeys := make([]string, 0, len(actual))
	for k := range actual {
		actualKeys = append(actualKeys, k)
	}
	sort.Strings(actualKeys)
	for _, rel := range actualKeys {
		if _, ok := expected[rel]; !ok {
			return fmt.Errorf("ui dist %s contains unexpected file not in manifest: %s", uiDistDir, rel)
		}
	}
	return nil
}
