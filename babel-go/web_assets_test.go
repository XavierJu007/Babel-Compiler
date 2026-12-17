package main

import (
	"bytes"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPosterAssetEmbeddedAndServed(t *testing.T) {
	server := httptest.NewUnstartedServer(nil)
	handler, err := newServerHandler(server.Listener.Addr().String())
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.Start()
	defer server.Close()

	assets := []struct {
		name          string
		path          string
		data          []byte
		width, height int
	}{
		{"poster", "/assets/babel-poster.png", posterPNG, 2172, 362},
		{"6x1 alias", "/assets/babel-poster-6x1.png", posterPNG, 2172, 362},
		{"4x1", "/assets/babel-poster-4x1.png", posterWidePNG, 2172, 543},
		{"logo dark", "/assets/babel-logo-dark.png", logoDarkPNG, 256, 256},
		{"logo light", "/assets/babel-logo-light.png", logoLightPNG, 256, 256},
	}
	for _, asset := range assets {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(asset.name+"/"+method, func(t *testing.T) {
				request, err := http.NewRequest(method, server.URL+asset.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Sec-Fetch-Site", "same-origin")
				response, err := server.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				if err != nil {
					t.Fatal(err)
				}
				if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/png" || response.ContentLength != int64(len(asset.data)) {
					t.Fatalf("unexpected asset response: status=%d headers=%v length=%d", response.StatusCode, response.Header, response.ContentLength)
				}
				if response.Header.Get("Content-Security-Policy") != localDataCSP || response.Header.Get("X-Content-Type-Options") != "nosniff" || response.Header.Get("X-Frame-Options") != "DENY" || response.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("asset bypassed local response protections: %v", response.Header)
				}
				if method == http.MethodHead {
					if len(body) != 0 {
						t.Fatalf("HEAD returned %d body bytes", len(body))
					}
					return
				}
				config, err := png.DecodeConfig(bytes.NewReader(body))
				if err != nil || config.Width != asset.width || config.Height != asset.height {
					t.Fatalf("embedded artwork is invalid or unexpected: config=%+v err=%v", config, err)
				}
			})
		}
	}
}

// 6:1 与主海报是同一份作品，别名必须复用同一段内嵌字节，不能重复占用二进制体积。
func TestPosterAliasReusesEmbeddedBytes(t *testing.T) {
	alias := posterAssets["/assets/babel-poster-6x1.png"]
	if len(alias) == 0 || len(posterPNG) == 0 || &alias[0] != &posterPNG[0] {
		t.Fatal("6x1 alias does not reuse the embedded 6:1 artwork")
	}
	if wide := posterAssets["/assets/babel-poster-4x1.png"]; len(wide) == 0 || &wide[0] == &posterPNG[0] {
		t.Fatal("4x1 artwork unexpectedly shares the 6:1 bytes")
	}
	if got := posterAssetPaths(); len(got) != 5 {
		t.Fatalf("unexpected asset allowlist: %v", got)
	}
}

func TestPosterAssetDoesNotExposeOtherFiles(t *testing.T) {
	handler := guardedLocalHandler(t)
	for _, path := range []string{"/assets/", "/assets/index.html", "/assets/babel-poster.png/extra", "/assets/babel-poster-prompt.txt", "/assets/babel-poster-8x1.png", "/assets/BABEL-POSTER.PNG", "/assets/babel-poster-4x1.png.bak", "/babel-go/assets/babel-poster.png", "/docs/assets/babel-poster.png"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+path, nil))
			if response.Code != http.StatusNotFound {
				t.Fatalf("unexpected file exposed: %s status=%d", path, response.Code)
			}
		})
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/assets/babel-poster.png", nil))
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("asset accepted unsupported method: status=%d headers=%v", response.Code, response.Header())
	}
}

func TestPosterAssetKeepsLocalRequestBoundary(t *testing.T) {
	handler := guardedLocalHandler(t)
	for _, tc := range []struct {
		name, host, origin, fetchSite string
	}{
		{"cross-origin", "127.0.0.1:8080", "https://outside.example", "cross-site"},
		{"cross-site", "127.0.0.1:8080", "", "cross-site"},
		{"foreign-host", "outside.example:8080", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/assets/babel-poster.png", nil)
			request.Host = tc.host
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			if tc.fetchSite != "" {
				request.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden || response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
				t.Fatalf("asset bypassed request boundary: status=%d headers=%v", response.Code, response.Header())
			}
		})
	}
}

func TestUIAssetsEmbeddedAndAllowlisted(t *testing.T) {
	handler := guardedLocalHandler(t)
	paths := uiAssetPaths()
	if len(paths) == 0 {
		t.Fatal("uiAssetPaths() returned empty list")
	}

	var hasMainJS, hasMainCSS, hasThreeChunk, hasLatticeSceneChunk bool
	for _, p := range paths {
		if !strings.HasPrefix(p, "/ui/assets/") {
			t.Fatalf("unexpected non-bundle ui asset path exposed: %s", p)
		}
		if strings.HasSuffix(strings.ToLower(p), ".html") {
			t.Fatalf("HTML file must not be exposed on /ui/*: %s", p)
		}
		switch {
		case strings.HasPrefix(p, "/ui/assets/index-") && strings.HasSuffix(p, ".js"):
			hasMainJS = true
		case strings.HasPrefix(p, "/ui/assets/index-") && strings.HasSuffix(p, ".css"):
			hasMainCSS = true
		case strings.HasPrefix(p, "/ui/assets/three-") && strings.HasSuffix(p, ".js"):
			hasThreeChunk = true
		case strings.HasPrefix(p, "/ui/assets/BabelLatticeScene-") && strings.HasSuffix(p, ".js"):
			hasLatticeSceneChunk = true
		}

		wantType := uiAssetContentType(p)
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, "http://127.0.0.1:8080"+p, nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusOK || res.Header().Get("Content-Type") != wantType {
				t.Fatalf("%s %s: status=%d type=%q (want %q)", method, p, res.Code, res.Header().Get("Content-Type"), wantType)
			}
			if res.Header().Get("Content-Security-Policy") != localDataCSP ||
				res.Header().Get("X-Content-Type-Options") != "nosniff" ||
				res.Header().Get("X-Frame-Options") != "DENY" ||
				res.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
				t.Fatalf("%s %s missing security or immutable cache headers: %v", method, p, res.Header())
			}
			if method == http.MethodGet && res.Body.Len() == 0 {
				t.Fatalf("%s %s returned empty body", method, p)
			}
			if method == http.MethodHead && res.Body.Len() != 0 {
				t.Fatalf("HEAD %s returned %d body bytes", p, res.Body.Len())
			}
		}
	}
	if !hasMainJS || !hasMainCSS || !hasThreeChunk || !hasLatticeSceneChunk {
		t.Fatalf("missing expected bundle chunks in uiAssetPaths(): %v", paths)
	}

	if !strings.Contains(indexHTML, "/ui/assets/") || !strings.Contains(indexHTML, `<script type="module"`) || !strings.Contains(indexHTML, ".css") {
		t.Fatalf("embedded ui/dist/index.html missing modular React/Vite asset links: %s", indexHTML)
	}
	if strings.Contains(indexHTML, "http://") || strings.Contains(indexHTML, "https://") {
		t.Fatalf("embedded ui/dist/index.html unexpectedly references external URLs")
	}

	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+paths[0], nil)
	postRes := httptest.NewRecorder()
	handler.ServeHTTP(postRes, postReq)
	if postRes.Code != http.StatusMethodNotAllowed || postRes.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("UI asset accepted unsupported method: status=%d headers=%v", postRes.Code, postRes.Header())
	}

	for _, blocked := range []string{"/ui/", "/ui/index.html", "/ui/missing.js", "/ui/assets/", paths[0] + "/extra", "/config.go"} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+blocked, nil))
		if res.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for %s, got %d", blocked, res.Code)
		}
	}
	traversal := httptest.NewRecorder()
	handler.ServeHTTP(traversal, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/ui/../config.go", nil))
	if traversal.Code == http.StatusOK || strings.Contains(traversal.Body.String(), "package main") {
		t.Fatalf("path traversal leaked source: status=%d", traversal.Code)
	}
}

func TestUIAssetsCacheControlImmutableAndIndexNoStore(t *testing.T) {
	handler := guardedLocalHandler(t)

	// Find a content-hashed JS chunk under /ui/assets/.
	var jsAsset string
	for _, p := range uiAssetPaths() {
		if strings.HasPrefix(p, "/ui/assets/") && strings.HasSuffix(p, ".js") {
			jsAsset = p
			break
		}
	}
	if jsAsset == "" {
		t.Fatal("expected at least one /ui/assets/*.js bundle")
	}

	// Content-hashed /ui/assets/*.js gets long-lived immutable caching on GET and HEAD.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+jsAsset, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("%s %s status=%d, want 200", method, jsAsset, res.Code)
		}
		if got := res.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Fatalf("%s %s Cache-Control = %q, want public, max-age=31536000, immutable", method, jsAsset, got)
		}
	}

	// Root index.html must NEVER be cached long-term (stays no-store).
	indexReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/", nil)
	indexReq.Header.Set("Sec-Fetch-Site", "same-origin")
	indexRes := httptest.NewRecorder()
	handler.ServeHTTP(indexRes, indexReq)
	if indexRes.Code != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200", indexRes.Code)
	}
	if got := indexRes.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("GET / Cache-Control = %q, want no-store", got)
	}

	// Missing /ui/assets/* (404) and rejected methods (405) must still return no-store.
	missingRes := httptest.NewRecorder()
	handler.ServeHTTP(missingRes, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/ui/assets/missing-chunk.js", nil))
	if missingRes.Code != http.StatusNotFound || missingRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("404 /ui/assets/* got status=%d cache-control=%q", missingRes.Code, missingRes.Header().Get("Cache-Control"))
	}

	postRes := httptest.NewRecorder()
	handler.ServeHTTP(postRes, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+jsAsset, nil))
	if postRes.Code != http.StatusMethodNotAllowed || postRes.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("405 /ui/assets/* got status=%d cache-control=%q", postRes.Code, postRes.Header().Get("Cache-Control"))
	}
}
