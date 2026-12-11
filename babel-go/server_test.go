package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompileAPIReportsValidationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, audit, status        string
		upstreamStatus, wantStatus int
		strict                     bool
	}{
		{"rejected", `{"pass":false,"missing":["lost condition"]}`, "failed", 200, 422, true},
		{"unavailable", "temporarily unavailable", "error", 503, 502, true},
		{"malformed", "NOT PASS", "error", 200, 502, true},
		{"not audited", "", "not_run", 200, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateProxyState(t)
			const candidate = "Summarize the specification for the engineering team."
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				content := candidate
				if len(req.Messages) > 0 && req.Messages[0].Content == verifyGatePrompt {
					content = tc.audit
					if tc.upstreamStatus != 200 {
						w.WriteHeader(tc.upstreamStatus)
						w.Write([]byte(content))
						return
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": content}}}})
			}))
			defer upstream.Close()
			body, _ := json.Marshal(CompileReq{
				Text:   "Please summarize the supplied specification clearly for the engineering team.",
				APIKey: "test", BaseURL: upstream.URL, Model: "test", NoCache: true, StrictGate: tc.strict,
			})
			w := httptest.NewRecorder()
			newServerMux().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/compile", strings.NewReader(string(body))))
			if w.Code != tc.wantStatus {
				t.Fatalf("status %d; want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			var response struct {
				Validation ValidationResult `json:"validation"`
				Compiled   string           `json:"compiled"`
				Detail     string           `json:"detail"`
			}
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if response.Validation.Status != tc.status {
				t.Fatalf("validation %q; want %q", response.Validation.Status, tc.status)
			}
			if response.Compiled != candidate {
				t.Fatal("response lost the current candidate needed for inspection")
			}
			if tc.wantStatus != http.StatusOK && (response.Detail == "" || len(response.Validation.Issues) == 0) {
				t.Fatal("rejected candidate lost its failure detail")
			}
		})
	}
}

func TestCompileAPIRequiresPOST(t *testing.T) {
	w := httptest.NewRecorder()
	newServerMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/compile", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("status %d, Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestServerConfigAndLogsAPIValidationAndMethods(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)

	seed := Config{
		ActiveProfile: "default",
		Profiles: map[string]Profile{
			"default": {Name: "default", APIKey: "k-def", BaseURL: "https://api.example.invalid/v1", Model: "m-def", UpstreamURL: "https://safe.example.invalid/v1"},
		},
	}
	if err := writeConfigFile(seed); err != nil {
		t.Fatal(err)
	}

	mux := newServerMux()
	for _, badURL := range []string{"http://169.254.169.254/latest", "http://remote.example.invalid/v1", "file:///etc/passwd"} {
		body, _ := json.Marshal(map[string]any{
			"action":       "save",
			"profile_name": "default",
			"upstream_url": badURL,
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/config with unsafe upstream_url %q returned %d; want 400 body=%s", badURL, w.Code, w.Body.String())
		}
	}
	if got := loadConfig().Profiles["default"].UpstreamURL; got != "https://safe.example.invalid/v1" {
		t.Fatalf("unsafe POST /api/config mutated stored UpstreamURL to %q", got)
	}

	for _, badBaseURL := range []string{
		"http://169.254.169.254/v1",
		"http://remote.example.invalid/v1",
		"https://user:pass@api.example.invalid/v1",
		"file:///etc/passwd",
	} {
		body, _ := json.Marshal(map[string]any{
			"action":       "save",
			"profile_name": "default",
			"base_url":     badBaseURL,
			"api_key":      "k-new",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/config with unsafe base_url %q returned %d; want 400 body=%s", badBaseURL, w.Code, w.Body.String())
		}
	}
	if got := loadConfig().Profiles["default"]; got.BaseURL != "https://api.example.invalid/v1" || got.APIKey != "k-def" {
		t.Fatalf("unsafe POST /api/config mutated stored BaseURL/APIKey: %+v", got)
	}

	// Partial save omitting base_url must keep a pre-existing legacy URL untouched without failing validation.
	cfgWithLegacy := loadConfig()
	cfgWithLegacy.Profiles["legacy"] = Profile{
		Name:    "legacy",
		APIKey:  "k-legacy",
		BaseURL: "http://compiler.invalid/v1",
		Model:   "m-legacy",
	}
	if err := writeConfigFile(cfgWithLegacy); err != nil {
		t.Fatal(err)
	}
	partialBody, _ := json.Marshal(map[string]any{
		"action":         "save",
		"profile_name":   "legacy",
		"token_encoding": "o200k_base",
	})
	partialW := httptest.NewRecorder()
	partialReq := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(string(partialBody)))
	partialReq.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(partialW, partialReq)
	if partialW.Code != http.StatusOK {
		t.Fatalf("partial save omitting base_url returned %d; want 200 body=%s", partialW.Code, partialW.Body.String())
	}
	if got := loadConfig().Profiles["legacy"]; got.BaseURL != "http://compiler.invalid/v1" || got.TokenEncoding != "o200k_base" {
		t.Fatalf("partial save altered BaseURL or failed to update TokenEncoding: %+v", got)
	}

	for _, tc := range []struct {
		path, method, allow string
	}{
		{"/api/config", http.MethodPut, "GET, POST"},
		{"/api/config", http.MethodDelete, "GET, POST"},
		{"/api/logs", http.MethodPut, "GET, POST, DELETE"},
		{"/api/logs", http.MethodPatch, "GET, POST, DELETE"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != tc.allow {
			t.Fatalf("%s %s returned status=%d Allow=%q; want 405 Allow=%q body=%s", tc.method, tc.path, w.Code, w.Header().Get("Allow"), tc.allow, w.Body.String())
		}
	}
}
