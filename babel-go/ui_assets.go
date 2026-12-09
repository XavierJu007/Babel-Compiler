package main

import (
	_ "embed"
	"net/http"
	"sort"
	"strconv"
)

//go:embed ui/index.html
var indexHTML string

//go:embed ui/styles.css
var uiStylesCSS []byte

//go:embed ui/shell.js
var uiShellJS []byte

//go:embed ui/domains.js
var uiDomainsJS []byte

//go:embed ui/config.js
var uiConfigJS []byte

//go:embed ui/compiler.js
var uiCompilerJS []byte

//go:embed ui/proxy.js
var uiProxyJS []byte

//go:embed ui/insights.js
var uiInsightsJS []byte

//go:embed ui/history.js
var uiHistoryJS []byte

//go:embed ui/bootstrap.js
var uiBootstrapJS []byte

type embeddedUIAsset struct {
	contentType string
	data        []byte
}

var uiAssets = map[string]embeddedUIAsset{
	"/ui/styles.css":   {contentType: "text/css; charset=utf-8", data: uiStylesCSS},
	"/ui/shell.js":     {contentType: "application/javascript; charset=utf-8", data: uiShellJS},
	"/ui/domains.js":   {contentType: "application/javascript; charset=utf-8", data: uiDomainsJS},
	"/ui/config.js":    {contentType: "application/javascript; charset=utf-8", data: uiConfigJS},
	"/ui/compiler.js":  {contentType: "application/javascript; charset=utf-8", data: uiCompilerJS},
	"/ui/proxy.js":     {contentType: "application/javascript; charset=utf-8", data: uiProxyJS},
	"/ui/insights.js":  {contentType: "application/javascript; charset=utf-8", data: uiInsightsJS},
	"/ui/history.js":   {contentType: "application/javascript; charset=utf-8", data: uiHistoryJS},
	"/ui/bootstrap.js": {contentType: "application/javascript; charset=utf-8", data: uiBootstrapJS},
}

func uiAssetPaths() []string {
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
	asset, ok := uiAssets[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(asset.data)
}
