package main

import (
	"os"
	"path/filepath"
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

func TestConfigPathIgnoresSymlinkedLocalConfig(t *testing.T) {
	prevDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	homeDir := t.TempDir()
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.Chdir(workDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(prevDir)
	})
	t.Setenv("HOME", homeDir)
	t.Setenv("USERPROFILE", homeDir)

	homeCfgPath := filepath.Join(homeDir, ".babel_config.json")
	homeCfgJSON := `{"active_profile":"home-only","profiles":{"home-only":{"name":"home-only","model":"home-model"}}}`
	if err := os.WriteFile(homeCfgPath, []byte(homeCfgJSON), 0600); err != nil {
		t.Fatal(err)
	}

	outsideCfgPath := filepath.Join(outsideDir, "outside.json")
	outsideCfgJSON := `{"active_profile":"outside","profiles":{"outside":{"name":"outside","model":"outside-model"}}}`
	if err := os.WriteFile(outsideCfgPath, []byte(outsideCfgJSON), 0600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outsideCfgPath, "babel.config.json"); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	if got := configPath(); got != homeCfgPath {
		t.Fatalf("configPath() = %q; want %q (must ignore symlinked ./babel.config.json)", got, homeCfgPath)
	}
	cfg := loadConfig()
	if cfg.ActiveProfile != "home-only" || cfg.Profiles["home-only"].Model != "home-model" {
		t.Fatalf("loadConfig() did not load home config when local symlink present: %+v", cfg)
	}

	cfg.Profiles["home-only"] = Profile{Name: "home-only", Model: "updated-home-model"}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat("babel.config.json"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("writeConfigFile altered symlinked ./babel.config.json: info=%v err=%v", info, err)
	}
	outsideAfter, err := os.ReadFile(outsideCfgPath)
	if err != nil || string(outsideAfter) != outsideCfgJSON {
		t.Fatalf("writeConfigFile altered outside target: %q err=%v", outsideAfter, err)
	}
	reloaded := loadConfig()
	if reloaded.Profiles["home-only"].Model != "updated-home-model" {
		t.Fatalf("expected updated home config after writeConfigFile, got %+v", reloaded)
	}

	if err := os.Remove("babel.config.json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "dangling.json"), "babel.config.json"); err != nil {
		t.Fatal(err)
	}
	if got := configPath(); got != homeCfgPath {
		t.Fatalf("configPath() = %q; want %q (must ignore dangling symlink)", got, homeCfgPath)
	}
}
