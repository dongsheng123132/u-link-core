package ulink

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadFromConfigFile(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"relay":"wss://relay.example:8900","controller_token":"tok","device_id":"dev1"}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Relay != "wss://relay.example:8900" || cfg.ControllerToken != "tok" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.ConfigDir != dir {
		t.Fatalf("config dir: %s", cfg.ConfigDir)
	}
	if cfg.AuditPath == "" {
		t.Fatal("audit path should default")
	}
}

func TestLoadFromEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ULINK_RELAY", "wss://env.example:8900")
	t.Setenv("ULINK_TOKEN", "envtok")
	cfg, err := LoadFrom(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Relay != "wss://env.example:8900" || cfg.ControllerToken != "envtok" {
		t.Fatalf("env override failed: %+v", cfg)
	}
}

func TestEnsureConnectedConfig(t *testing.T) {
	if err := (&Config{}).EnsureConnectedConfig(); err == nil {
		t.Fatal("empty config should fail")
	}
	if err := (&Config{Relay: "wss://x", ControllerToken: "t"}).EnsureConnectedConfig(); err != nil {
		t.Fatalf("valid config failed: %v", err)
	}
}

func TestLoadFromInheritsLegacyTLSPin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", home)
	// Locate the same per-platform desktop config path readLegacyConfig uses.
	var legacyPath string
	switch runtime.GOOS {
	case "darwin":
		legacyPath = filepath.Join(home, "Library", "Application Support", "U-Link", "config.json")
	case "windows":
		legacyPath = filepath.Join(home, "U-Link", "config.json")
	default:
		legacyPath = filepath.Join(home, ".config", "u-link", "config.json")
	}
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(`{"relay":"wss://desk.example:8900","controller_token":"desk-tok","tls_pin":"AA:BB:CC"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Relay != "wss://desk.example:8900" || cfg.ControllerToken != "desk-tok" || cfg.TLSPin != "AA:BB:CC" {
		t.Fatalf("legacy config not inherited correctly: %+v", cfg)
	}
}
