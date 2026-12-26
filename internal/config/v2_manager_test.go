package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeManagerConfig(t *testing.T, root, managerExtra string) (string, string) {
	t.Helper()
	assetsDir := filepath.Join(root, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "core.json")
	cfgJSON := `{
		"data_dir": "./data",
		"characters": {"demo": {"assets_dir": "./assets", "timezone": "Asia/Shanghai"}},
		"owners": {"local-owner": {"token_env": "TEST_OWNER_TOKEN", "character_ids": ["demo"], "trusted_local_paths": true}},
		"v2_managers": {"mgr-a": {"token_env": "TEST_FILE_MANAGER_TOKEN", "space_id": "space-a"` + managerExtra + `}}
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return cfgPath, assetsDir
}

func TestManagerAuthLoadsSiblingCredentialFileWithoutPluginInjection(t *testing.T) {
	root := t.TempDir()
	cfgPath, _ := writeManagerConfig(t, root, "")
	credPath := filepath.Join(root, "v2_manager.local.json")
	cred := `{"manager_id":"mgr-a","space_id":"space-a","token_env":"TEST_FILE_MANAGER_TOKEN","token":"file-token-value"}`
	if err := os.WriteFile(credPath, []byte(cred), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_FILE_MANAGER_TOKEN", "")
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.V2Managers["mgr-a"].TokenFile != credPath {
		t.Fatalf("TokenFile=%q, want %q", cfg.V2Managers["mgr-a"].TokenFile, credPath)
	}
	auth, err := NewManagerAuth(cfg.V2Managers)
	if err != nil {
		t.Fatalf("NewManagerAuth must read the local credential file itself: %v", err)
	}
	mi, ok := auth.Lookup("file-token-value")
	if !ok || mi.ManagerID != "mgr-a" || mi.SpaceID != "space-a" {
		t.Fatalf("Lookup=%+v ok=%v", mi, ok)
	}

	// Environment token keeps precedence when explicitly provided.
	t.Setenv("TEST_FILE_MANAGER_TOKEN", "env-token-value")
	auth, err = NewManagerAuth(cfg.V2Managers)
	if err != nil {
		t.Fatalf("NewManagerAuth with env: %v", err)
	}
	if _, ok := auth.Lookup("env-token-value"); !ok {
		t.Fatal("env manager token should win over file")
	}
	if _, ok := auth.Lookup("file-token-value"); ok {
		t.Fatal("file manager token must not be accepted when env overrides it")
	}
}

func TestManagerAuthCredentialFileValidation(t *testing.T) {
	cases := []struct {
		name string
		cred string
	}{
		{"manager mismatch", `{"manager_id":"mgr-other","space_id":"space-a","token_env":"TEST_FILE_MANAGER_TOKEN","token":"tok"}`},
		{"space mismatch", `{"manager_id":"mgr-a","space_id":"space-other","token_env":"TEST_FILE_MANAGER_TOKEN","token":"tok"}`},
		{"token_env mismatch", `{"manager_id":"mgr-a","space_id":"space-a","token_env":"OTHER_ENV","token":"tok"}`},
		{"unknown field", `{"manager_id":"mgr-a","space_id":"space-a","token_env":"TEST_FILE_MANAGER_TOKEN","token":"tok","extra":1}`},
		{"invalid token", `{"manager_id":"mgr-a","space_id":"space-a","token_env":"TEST_FILE_MANAGER_TOKEN","token":"bad token"}`},
		{"malformed", `{`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfgPath, _ := writeManagerConfig(t, root, "")
			if err := os.WriteFile(filepath.Join(root, "v2_manager.local.json"), []byte(tc.cred), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_FILE_MANAGER_TOKEN", "")
			cfg, err := Load(cfgPath)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if _, err := NewManagerAuth(cfg.V2Managers); err == nil {
				t.Fatalf("mismatched credential file must be rejected")
			}
		})
	}

	t.Run("non regular credential file rejected", func(t *testing.T) {
		root := t.TempDir()
		cfgPath, _ := writeManagerConfig(t, root, "")
		if err := os.Mkdir(filepath.Join(root, "v2_manager.local.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TEST_FILE_MANAGER_TOKEN", "")
		cfg, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if _, err := NewManagerAuth(cfg.V2Managers); err == nil {
			t.Fatal("non-regular credential path must be rejected")
		}
	})

	t.Run("explicit credential_file relative path", func(t *testing.T) {
		root := t.TempDir()
		cfgPath, _ := writeManagerConfig(t, root, `, "credential_file": "./secrets/mgr.json"`)
		if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o700); err != nil {
			t.Fatal(err)
		}
		cred := `{"manager_id":"mgr-a","space_id":"space-a","token_env":"TEST_FILE_MANAGER_TOKEN","token":"custom-file-token"}`
		if err := os.WriteFile(filepath.Join(root, "secrets", "mgr.json"), []byte(cred), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TEST_FILE_MANAGER_TOKEN", "")
		cfg, err := Load(cfgPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		auth, err := NewManagerAuth(cfg.V2Managers)
		if err != nil {
			t.Fatalf("NewManagerAuth: %v", err)
		}
		if _, ok := auth.Lookup("custom-file-token"); !ok {
			t.Fatal("explicit credential_file token not loaded")
		}
	})
}

func TestManagerAuthExplicitSpaces(t *testing.T) {
	t.Setenv("TEST_MANAGER_TOKEN_A", "manager-token-a")
	t.Setenv("TEST_MANAGER_TOKEN_B", "manager-token-b")
	auth, err := NewManagerAuth(map[string]V2ManagerSettings{
		"mgr-a": {ManagerID: "mgr-a", TokenEnv: "TEST_MANAGER_TOKEN_A", SpaceID: "space-a"},
		"mgr-b": {ManagerID: "mgr-b", TokenEnv: "TEST_MANAGER_TOKEN_B", SpaceID: "space-b"},
	})
	if err != nil {
		t.Fatalf("NewManagerAuth: %v", err)
	}
	mi, ok := auth.Lookup("manager-token-a")
	if !ok || mi.ManagerID != "mgr-a" || mi.SpaceID != "space-a" {
		t.Fatalf("Lookup = %+v ok=%v", mi, ok)
	}
	if _, ok := auth.Lookup("unknown"); ok {
		t.Fatal("unknown token matched")
	}
	if !auth.HasConfiguredSpace("space-b") || auth.HasConfiguredSpace("space-c") {
		t.Fatal("HasConfiguredSpace mismatch")
	}
	if auth.HasToken("unknown") || !auth.HasToken("manager-token-b") {
		t.Fatal("HasToken mismatch")
	}
}

func TestManagerAuthRejectsMissingOrDuplicateTokens(t *testing.T) {
	t.Setenv("TEST_MANAGER_TOKEN_A", "")
	_, err := NewManagerAuth(map[string]V2ManagerSettings{
		"mgr-a": {ManagerID: "mgr-a", TokenEnv: "TEST_MANAGER_TOKEN_A", SpaceID: "space-a"},
	})
	if err == nil {
		t.Fatal("empty manager token must be rejected")
	}
	t.Setenv("TEST_MANAGER_TOKEN_A", "same")
	t.Setenv("TEST_MANAGER_TOKEN_B", "same")
	_, err = NewManagerAuth(map[string]V2ManagerSettings{
		"mgr-a": {ManagerID: "mgr-a", TokenEnv: "TEST_MANAGER_TOKEN_A", SpaceID: "space-a"},
		"mgr-b": {ManagerID: "mgr-b", TokenEnv: "TEST_MANAGER_TOKEN_B", SpaceID: "space-b"},
	})
	if err == nil {
		t.Fatal("duplicate manager tokens must be rejected")
	}
}
