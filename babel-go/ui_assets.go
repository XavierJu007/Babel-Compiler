package main

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
)

//go:embed all:ui/dist
var uiDistFS embed.FS

type embeddedUIAsset struct {
	contentType string
	data        []byte
}

var (
	uiAssetsOnce sync.Once
	indexHTML    string
	uiAssets     map[string]embeddedUIAsset
)

// ensureUIAssetsLoaded loads index.html and bundled UI assets from uiDistFS on
// first UI/asset access so CLI-only invocations (version/--help/status) avoid
// copying ~1.6 MiB out of embed.FS during package init().
func ensureUIAssetsLoaded() {
	uiAssetsOnce.Do(func() {
		rawIndex, err := fs.ReadFile(uiDistFS, "ui/dist/index.html")
		if err != nil {
			panic(fmt.Sprintf("failed to read embedded ui/dist/index.html: %v", err))
		}
		loaded := make(map[string]embeddedUIAsset)
		if err := fs.WalkDir(uiDistFS, "ui/dist", func(fpath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel := strings.TrimPrefix(fpath, "ui/dist/")
			rel = path.Clean(rel)
			if rel == "" || rel == "." || strings.HasPrefix(rel, "../") || path.IsAbs(rel) {
				return fmt.Errorf("invalid embedded ui asset path %q", fpath)
			}
			// index.html is served exclusively at "/" under localPageCSP, never as a /ui/* data asset.
			if rel == "index.html" {
				return nil
			}
			data, err := fs.ReadFile(uiDistFS, fpath)
			if err != nil {
				return err
			}
			loaded["/ui/"+rel] = embeddedUIAsset{
				contentType: uiAssetContentType(rel),
				data:        data,
			}
			return nil
		}); err != nil {
			panic(fmt.Sprintf("failed to load embedded ui/dist assets: %v", err))
		}
		indexHTML = string(rawIndex)
		uiAssets = loaded
	})
}

func uiAssetContentType(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".json":
		return "application/json; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}

func uiAssetPaths() []string {
	ensureUIAssetsLoaded()
	paths := make([]string, 0, len(uiAssets))
	for p := range uiAssets {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

func serveUIAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ensureUIAssetsLoaded()
	asset, ok := uiAssets[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
	if strings.HasPrefix(r.URL.Path, "/ui/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(asset.data)
}
