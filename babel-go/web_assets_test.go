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
	expected := map[string]string{
		"/ui/styles.css":   "text/css; charset=utf-8",
		"/ui/shell.js":     "application/javascript; charset=utf-8",
		"/ui/domains.js":   "application/javascript; charset=utf-8",
		"/ui/config.js":    "application/javascript; charset=utf-8",
		"/ui/compiler.js":  "application/javascript; charset=utf-8",
		"/ui/proxy.js":     "application/javascript; charset=utf-8",
		"/ui/insights.js":  "application/javascript; charset=utf-8",
		"/ui/history.js":   "application/javascript; charset=utf-8",
		"/ui/bootstrap.js": "application/javascript; charset=utf-8",
	}
	if len(uiAssetPaths()) != len(expected) {
		t.Fatalf("unexpected uiAssetPaths count: %v", uiAssetPaths())
	}
	for path, wantType := range expected {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != http.StatusOK || res.Header().Get("Content-Type") != wantType {
				t.Fatalf("%s %s: status=%d type=%q", method, path, res.Code, res.Header().Get("Content-Type"))
			}
			if res.Header().Get("Content-Security-Policy") != localDataCSP ||
				res.Header().Get("X-Content-Type-Options") != "nosniff" ||
				res.Header().Get("X-Frame-Options") != "DENY" ||
				res.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s missing security headers: %v", method, path, res.Header())
			}
			if method == http.MethodGet && res.Body.Len() == 0 {
				t.Fatalf("%s %s returned empty body", method, path)
			}
		}
	}
	if !strings.Contains(indexHTML, `/ui/styles.css`) || !strings.Contains(indexHTML, `/ui/bootstrap.js`) {
		t.Fatalf("embedded ui/index.html missing modular stylesheet/script links")
	}
	for _, blocked := range []string{"/ui/", "/ui/index.html", "/ui/missing.js", "/ui/styles.css/extra", "/config.go"} {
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
