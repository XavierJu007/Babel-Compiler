package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var uiAssetAttrPattern = regexp.MustCompile(`(?:src|href)="(/ui/[^"]+)"`)

func uiAssetSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUIAssetsIntegrityIndexAndReferences(t *testing.T) {
	ensureUIAssetsLoaded()
	rawIndex, err := fs.ReadFile(uiDistFS, "ui/dist/index.html")
	if err != nil {
		t.Fatalf("embedded ui/dist/index.html missing: %v", err)
	}
	if len(rawIndex) == 0 {
		t.Fatal("embedded ui/dist/index.html is empty")
	}
	if string(rawIndex) != indexHTML {
		t.Fatal("package-level indexHTML diverges from embedded ui/dist/index.html bytes")
	}
	lowerIndex := strings.ToLower(indexHTML)
	if !strings.Contains(lowerIndex, "<!doctype html>") || !strings.Contains(indexHTML, `<div id="root">`) {
		t.Fatalf("embedded index.html missing expected HTML shell / root mount:\n%s", indexHTML)
	}
	if strings.Contains(lowerIndex, "http://") || strings.Contains(lowerIndex, "https://") {
		t.Fatalf("embedded index.html must not reference external http(s) resources:\n%s", indexHTML)
	}
	if _, exposed := uiAssets["/ui/index.html"]; exposed {
		t.Fatal("index.html must never be exposed in /ui/* asset map")
	}

	matches := uiAssetAttrPattern.FindAllStringSubmatch(indexHTML, -1)
	if len(matches) == 0 {
		t.Fatalf("embedded index.html references no /ui/* assets:\n%s", indexHTML)
	}
	var hasModuleJS, hasCSS bool
	for _, m := range matches {
		ref := m[1]
		asset, ok := uiAssets[ref]
		if !ok {
			t.Fatalf("index.html references missing embedded asset %q", ref)
		}
		if len(asset.data) == 0 {
			t.Fatalf("index.html references empty embedded asset %q", ref)
		}
		if strings.HasSuffix(ref, ".js") || strings.HasSuffix(ref, ".mjs") {
			hasModuleJS = true
		}
		if strings.HasSuffix(ref, ".css") {
			hasCSS = true
		}
	}
	if !hasModuleJS || !hasCSS {
		t.Fatalf("index.html must reference both JS and CSS /ui/* assets (js=%v, css=%v)", hasModuleJS, hasCSS)
	}
}

func TestUIAssetsIntegrityManifestAndDiskParity(t *testing.T) {
	ensureUIAssetsLoaded()
	embeddedHashes := make(map[string]string)
	if err := fs.WalkDir(uiDistFS, "ui/dist", func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(fpath, "ui/dist/")
		if rel == "" || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
			t.Fatalf("invalid embedded ui/dist relative path: %q", fpath)
		}
		base := path.Base(rel)
		if strings.HasPrefix(base, ".") {
			t.Fatalf("embedded ui/dist contains hidden/junk file: %s", rel)
		}
		if strings.HasSuffix(strings.ToLower(rel), ".map") {
			t.Fatalf("embedded ui/dist must not ship source map %s", rel)
		}
		data, err := fs.ReadFile(uiDistFS, fpath)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			t.Fatalf("embedded ui/dist file %s is empty", rel)
		}
		digest := uiAssetSHA256Hex(data)
		embeddedHashes[rel] = digest

		if rel == "index.html" {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(rel), ".html") {
			t.Fatalf("unexpected secondary HTML file embedded in ui/dist: %s", rel)
		}
		key := "/ui/" + rel
		asset, ok := uiAssets[key]
		if !ok {
			t.Fatalf("embedded file %s missing from uiAssets map", rel)
		}
		if uiAssetSHA256Hex(asset.data) != digest {
			t.Fatalf("uiAssets[%s] bytes differ from uiDistFS (%s)", key, rel)
		}
		if ext := strings.ToLower(path.Ext(rel)); ext == ".js" || ext == ".mjs" || ext == ".css" || ext == ".svg" || ext == ".png" || ext == ".json" || ext == ".woff2" {
			if asset.contentType == "" || asset.contentType == "application/octet-stream" {
				t.Fatalf("uiAssets[%s] has unexpected fallback content type %q", key, asset.contentType)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("walk embedded ui/dist: %v", err)
	}

	if _, hasIndex := embeddedHashes["index.html"]; !hasIndex {
		t.Fatal("embedded ui/dist missing index.html")
	}
	if len(uiAssets) != len(embeddedHashes)-1 {
		t.Fatalf("uiAssets count (%d) does not match embedded non-index file count (%d)", len(uiAssets), len(embeddedHashes)-1)
	}

	// Verify embedded assets match on-disk babel-go/ui/dist byte-for-byte.
	diskRoot := filepath.Join("ui", "dist")
	diskHashes := make(map[string]string)
	if err := filepath.WalkDir(diskRoot, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fpath == diskRoot {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			t.Fatalf("on-disk ui/dist contains disallowed symlink: %s", fpath)
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(diskRoot, fpath)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(fpath)
		if err != nil {
			return err
		}
		diskHashes[filepath.ToSlash(rel)] = uiAssetSHA256Hex(data)
		return nil
	}); err != nil {
		t.Fatalf("walk on-disk %s: %v", diskRoot, err)
	}

	if len(diskHashes) != len(embeddedHashes) {
		t.Fatalf("on-disk ui/dist file count (%d) != embedded uiDistFS count (%d)", len(diskHashes), len(embeddedHashes))
	}
	keys := make([]string, 0, len(embeddedHashes))
	for k := range embeddedHashes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		diskDigest, ok := diskHashes[rel]
		if !ok {
			t.Fatalf("embedded file %s missing on disk in %s", rel, diskRoot)
		}
		if diskDigest != embeddedHashes[rel] {
			t.Fatalf("SHA256 mismatch for %s: embedded=%s disk=%s", rel, embeddedHashes[rel], diskDigest)
		}
	}
}
