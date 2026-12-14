package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigAndOwnerAuth(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "assets")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "core.json")
	cfgJSON := `{
		"data_dir": "./data",
		"media_signing_key_env": "TEST_SIGNING_KEY",
		"media_url_ttl_seconds": 120,
		"characters": {
			"demo": {
				"assets_dir": "./assets",
				"timezone": "Asia/Shanghai"
			}
		},
		"owners": {
			"local-owner": {
				"token_env": "TEST_OWNER_TOKEN",
				"character_ids": ["demo"],
				"trusted_local_paths": true
			}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.DataDir != dataDir {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, dataDir)
	}
	if cfg.Characters["demo"].PhotoWindowMinutes != 35 {
		t.Errorf("default photo_window_minutes = %d, want 35", cfg.Characters["demo"].PhotoWindowMinutes)
	}

	t.Setenv("TEST_OWNER_TOKEN", "secret-token-123")
	auth, err := NewOwnerAuth(cfg.Owners)
	if err != nil {
		t.Fatalf("NewOwnerAuth: %v", err)
	}
	if got := auth.Lookup("secret-token-123"); got != "local-owner" {
		t.Errorf("Lookup = %q, want local-owner", got)
	}
	if got := auth.Lookup("wrong"); got != "" {
		t.Errorf("Lookup(wrong) = %q, want empty", got)
	}
}

func TestLoadRejectsUnknownFieldAndOverlappingDirs(t *testing.T) {
	root := t.TempDir()
	assetsDir := filepath.Join(root, "data", "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "overlap.json")
	cfgJSON := `{
		"data_dir": "./data",
		"characters": {"demo": {"assets_dir": "./data/assets"}},
		"owners": {"o1": {"token_env": "T1", "character_ids": ["demo"]}}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(cfgPath); err == nil {
		t.Fatalf("expected overlapping assets_dir and data_dir to fail")
	}

	unknownPath := filepath.Join(root, "unknown.json")
	unknownJSON := `{"data_dir": "./d", "bogus": true}`
	if err := os.WriteFile(unknownPath, []byte(unknownJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unknownPath); err == nil {
		t.Fatalf("expected unknown field to fail")
	}
}

func TestLocalSettingsStoreNonDestructive(t *testing.T) {
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, ".local_settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"library_paths":{"scenes_dir":"E:/scenes"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewLocalSettingsStore(settingsPath)
	st, err := store.UpsertCharacterProfile("luna", "露娜", nil, nil, true, "dafeyu")
	if err != nil {
		t.Fatalf("UpsertCharacterProfile: %v", err)
	}
	if st.ActiveCharacterID != "luna" || st.Characters["luna"].Name != "露娜" {
		t.Fatalf("unexpected state: %+v", st)
	}
	// Verify unknown top-level field library_paths survived!
	rawBytes, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rawBytes) == "" || !containsSubstr(string(rawBytes), "library_paths") {
		t.Fatalf("expected library_paths to be preserved, got: %s", string(rawBytes))
	}
}

func containsSubstr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestExplicitBillingConsent(t *testing.T) {
	t.Setenv("ARK_API_KEY", "mock-local-ark")
	store := NewLocalSettingsStore(filepath.Join(t.TempDir(), "settings.json"))
	yes, no := true, false
	for _, ack := range []*bool{nil, &no} {
		if _, err := store.SaveReplenishConfig(ReplenishConfigPatch{Enabled: &yes, AcknowledgedBilling: ack}, "ARK_API_KEY"); err == nil {
			t.Fatal("accepted without consent")
		}
	}
	if cfg, err := store.SaveReplenishConfig(ReplenishConfigPatch{Enabled: &yes, AcknowledgedBilling: &yes}, "ARK_API_KEY"); err != nil || !cfg.Enabled {
		t.Fatal(err)
	}
	if cfg, err := store.SaveReplenishConfig(ReplenishConfigPatch{Enabled: &no}, "ARK_API_KEY"); err != nil || cfg.Enabled || cfg.AcknowledgedBilling {
		t.Fatal("disable must revoke consent")
	}
	if _, err := store.SaveReplenishConfig(ReplenishConfigPatch{Enabled: &yes}, "ARK_API_KEY"); err == nil {
		t.Fatal("re-enabled without consent")
	}
}
