package main

import "testing"

func TestDeriveWrapUpstreams(t *testing.T) {
	noEnv := func(string) string { return "" }
	neverBabel := func(string) bool { return false }

	t.Run("unconfigured profile uses official anthropic/gemini defaults and omits openai", func(t *testing.T) {
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, noEnv, neverBabel)
		if got["anthropic"] != "https://api.anthropic.com" {
			t.Fatalf("anthropic=%q; want https://api.anthropic.com", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("gemini=%q; want https://generativelanguage.googleapis.com", got["gemini"])
		}
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected openai not to be derived when OPENAI_BASE_URL is empty, got %q", got["openai"])
		}
	})

	t.Run("inherits non-babel relay env vars", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "https://relay.example.com/v1",
			"ANTHROPIC_BASE_URL":     "https://claude-relay.example.com",
			"GOOGLE_GEMINI_BASE_URL": "https://gemini-relay.example.com",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if got["openai"] != env["OPENAI_BASE_URL"] || got["anthropic"] != env["ANTHROPIC_BASE_URL"] || got["gemini"] != env["GOOGLE_GEMINI_BASE_URL"] {
			t.Fatalf("expected env relays inherited, got %+v", got)
		}
	})

	t.Run("ignores env pointing back to babel and falls back to defaults", func(t *testing.T) {
		env := map[string]string{
			"OPENAI_BASE_URL":        "http://127.0.0.1:8080/v1",
			"ANTHROPIC_BASE_URL":     "http://127.0.0.1:8080",
			"GOOGLE_GEMINI_BASE_URL": "http://127.0.0.1:8080",
		}
		got := deriveWrapUpstreams(Profile{}, map[string]bool{}, func(k string) string { return env[k] }, func(string) bool { return true })
		if _, ok := got["openai"]; ok {
			t.Fatalf("expected loopback babel OPENAI_BASE_URL to be ignored, got %q", got["openai"])
		}
		if got["anthropic"] != "https://api.anthropic.com" || got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected official defaults when env points to babel, got %+v", got)
		}
	})

	t.Run("skips all when profile sets UpstreamURL", func(t *testing.T) {
		env := map[string]string{"OPENAI_BASE_URL": "https://relay.example.com/v1"}
		got := deriveWrapUpstreams(Profile{UpstreamURL: "https://gateway.example.com"}, map[string]bool{}, func(k string) string { return env[k] }, neverBabel)
		if len(got) != 0 {
			t.Fatalf("expected empty map when UpstreamURL is set, got %+v", got)
		}
	})

	t.Run("skips explicitly overridden protocol", func(t *testing.T) {
		explicit := map[string]bool{"anthropic": true}
		got := deriveWrapUpstreams(Profile{}, explicit, noEnv, neverBabel)
		if _, ok := got["anthropic"]; ok {
			t.Fatalf("expected explicit anthropic not to be derived, got %q", got["anthropic"])
		}
		if got["gemini"] != "https://generativelanguage.googleapis.com" {
			t.Fatalf("expected gemini still derived, got %+v", got)
		}
	})
}
