package main

import (
	"os"
	"testing"
)

func TestConfigEnvFingerprintInvalidatesOnFallbackProfileChange(t *testing.T) {
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(prevDir)
	})
	t.Setenv("HOME", dir)

	t.Setenv("BABEL_FALLBACK_PROFILE", "backup-a")
	fpA := configEnvFingerprint()
	cfgA := loadConfig()
	if got := cfgA.Profiles["default"].FallbackProfile; got != "backup-a" {
		t.Fatalf("first loadConfig FallbackProfile=%q; want backup-a", got)
	}

	t.Setenv("BABEL_FALLBACK_PROFILE", "backup-b")
	fpB := configEnvFingerprint()
	if fpB == fpA {
		t.Fatal("configEnvFingerprint did not change when BABEL_FALLBACK_PROFILE changed")
	}
	cfgB := loadConfig()
	if got := cfgB.Profiles["default"].FallbackProfile; got != "backup-b" {
		t.Fatalf("second loadConfig FallbackProfile=%q; want backup-b", got)
	}
}
