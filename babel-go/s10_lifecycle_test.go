package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestS10Lifecycle_TestProxyRecoversMidStreamAbort verifies that when an upstream
// returns 200 headers and abruptly drops the connection mid-body (triggering
// panic(http.ErrAbortHandler) inside the proxy handler), POST /api/test/proxy
// catches http.ErrAbortHandler and returns a valid JSON status="failed" report
// instead of tearing down the caller's HTTP connection with 0 bytes.
func TestS10Lifecycle_TestProxyRecoversMidStreamAbort(t *testing.T) {
	newTruncatingUpstream := func(t *testing.T) *httptest.Server {
		t.Helper()
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("upstream ResponseWriter does not support Hijacker")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack upstream conn: %v", err)
				return
			}
			// Advertise a 512-byte body, send only a truncated prefix, then abruptly close TCP.
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 512\r\n\r\n{\"id\":\"msg_partial\"")
			_ = rw.Flush()
			_ = conn.Close()
		}))
	}

	t.Run("structured_proxy_midstream_abort", func(t *testing.T) {
		isolateDomainIntegration(t)
		isolateProxyState(t)

		upstreamSrv := newTruncatingUpstream(t)
		defer upstreamSrv.Close()

		if err := writeConfigFile(Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main": {
					Name:              "main",
					UpstreamAnthropic: upstreamSrv.URL,
					StrategyPreset:    "local_only",
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		_ = applyStrategyPresetToRuntime("local_only")

		// Run through a real net/http.Server so an unrecovered http.ErrAbortHandler
		// would actually tear down the TCP connection and fail http.Client.Post.
		babelSrv := httptest.NewServer(newServerMux())
		defer babelSrv.Close()

		resp, err := babelSrv.Client().Post(
			babelSrv.URL+"/api/test/proxy",
			"application/json",
			strings.NewReader(`{"protocol":"anthropic","upstream_api_key":"live-key"}`),
		)
		if err != nil {
			t.Fatalf("POST /api/test/proxy connection aborted on mid-stream upstream drop: %v", err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /api/test/proxy body: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected HTTP 200 JSON report, got %d: %s", resp.StatusCode, string(body))
		}

		var got proxyChainTestResponse
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode /api/test/proxy JSON: %v (raw=%q)", err, string(body))
		}
		if got.OK || got.Status != "failed" {
			t.Fatalf("expected ok=false status=failed, got ok=%v status=%q detail=%q", got.OK, got.Status, got.Detail)
		}
		if got.UpstreamForwarded {
			t.Fatalf("expected upstream_forwarded=false on mid-stream abort, got true")
		}
		if got.UpstreamStatus != http.StatusOK {
			t.Fatalf("expected upstream_status=200 from captured headers, got %d", got.UpstreamStatus)
		}
		foundLiveFailed := false
		for _, ps := range got.ProbeStages {
			if ps.Name == "live_upstream_request" && ps.Status == "failed" {
				foundLiveFailed = true
			}
		}
		if !foundLiveFailed {
			t.Fatalf("expected live_upstream_request stage status=failed, got %+v", got.ProbeStages)
		}
	})

	t.Run("passthrough_midstream_abort", func(t *testing.T) {
		isolateDomainIntegration(t)
		isolateProxyState(t)

		upstreamSrv := newTruncatingUpstream(t)
		defer upstreamSrv.Close()

		if err := writeConfigFile(Config{
			ActiveProfile: "main",
			Profiles: map[string]Profile{
				"main": {
					Name:           "main",
					UpstreamOpenAI: upstreamSrv.URL,
					StrategyPreset: "local_only",
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		_ = applyStrategyPresetToRuntime("local_only")

		babelSrv := httptest.NewServer(newServerMux())
		defer babelSrv.Close()

		// Switch proxy to passthrough mode via the real API.
		stopResp, err := babelSrv.Client().Post(
			babelSrv.URL+"/api/dry-run/lab",
			"application/json",
			strings.NewReader(`{"action":"stop"}`),
		)
		if err != nil {
			t.Fatalf("switch to passthrough mode: %v", err)
		}
		_ = stopResp.Body.Close()

		resp, err := babelSrv.Client().Post(
			babelSrv.URL+"/api/test/proxy",
			"application/json",
			strings.NewReader(`{"protocol":"openai","upstream_api_key":"live-key"}`),
		)
		if err != nil {
			t.Fatalf("POST /api/test/proxy (passthrough) connection aborted on mid-stream upstream drop: %v", err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /api/test/proxy body: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected HTTP 200 JSON report, got %d: %s", resp.StatusCode, string(body))
		}

		var got proxyChainTestResponse
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode /api/test/proxy JSON: %v (raw=%q)", err, string(body))
		}
		if got.OK || got.Status != "failed" || got.UpstreamForwarded {
			t.Fatalf("expected ok=false status=failed upstream_forwarded=false in passthrough abort, got %+v", got)
		}
	})
}
