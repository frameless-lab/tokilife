package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureLocalV2HostBootstrapAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "core_service.local.json")
	credsPath := filepath.Join(dir, "credentials.local.json")

	origCfg := `{
  "data_dir": "./state",
  "characters": { "dafeyu": { "assets_dir": "./assets", "timezone": "Asia/Shanghai" } },
  "owners": { "local-owner": { "token_env": "FEIYU_CORE_LOCAL_TOKEN", "character_ids": ["dafeyu"], "trusted_local_paths": true } }
}
`
	origCreds := `{
  "bearerToken": "v1-bearer-secret-0123456789abcdef",
  "mediaSigningKey": "v1-media-signing-0123456789abcdef",
  "assetsRoot": "./assets",
  "customField": "keep-me"
}
`
	if err := os.WriteFile(cfgPath, []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credsPath, []byte(origCreds), 0o600); err != nil {
		t.Fatal(err)
	}

	res1, err := EnsureLocalV2HostBootstrap(HostBootstrapOptions{
		CoreConfigPath:  cfgPath,
		CredentialsPath: credsPath,
		ForbiddenTokens: []string{"manager-token-xyz-0123456789abcdef"},
	})
	if err != nil {
		t.Fatalf("first bootstrap failed: %v", err)
	}
	if !res1.ConfigUpdated || !res1.CredentialsUpdated {
		t.Fatalf("expected both config and credentials updated, got %+v", res1)
	}
	if len(res1.BackupsCreated) != 2 {
		t.Fatalf("expected 2 backups created, got %v", res1.BackupsCreated)
	}

	// Verify backups preserve exact original contents.
	bakCfg, err := os.ReadFile(cfgPath + ".pre-v12.bak")
	if err != nil || string(bakCfg) != origCfg {
		t.Fatalf("core config backup mismatch: err=%v", err)
	}
	bakCreds, err := os.ReadFile(credsPath + ".pre-v12.bak")
	if err != nil || string(bakCreds) != origCreds {
		t.Fatalf("credentials backup mismatch: err=%v", err)
	}

	// Verify updated credentials preserve V1 fields and add distinct v2HostToken/v2HostSubject.
	afterCredsBytes, _ := os.ReadFile(credsPath)
	var afterCreds map[string]any
	if err := json.Unmarshal(afterCredsBytes, &afterCreds); err != nil {
		t.Fatal(err)
	}
	if afterCreds["bearerToken"] != "v1-bearer-secret-0123456789abcdef" {
		t.Fatalf("bearerToken mutated: %v", afterCreds["bearerToken"])
	}
	if afterCreds["mediaSigningKey"] != "v1-media-signing-0123456789abcdef" {
		t.Fatalf("mediaSigningKey mutated: %v", afterCreds["mediaSigningKey"])
	}
	if afterCreds["customField"] != "keep-me" {
		t.Fatalf("customField lost: %v", afterCreds["customField"])
	}
	hostToken, _ := afterCreds["v2HostToken"].(string)
	hostSubject, _ := afterCreds["v2HostSubject"].(string)
	if len(hostToken) != 64 || hostToken == afterCreds["bearerToken"] || hostToken == afterCreds["mediaSigningKey"] || hostToken == "manager-token-xyz-0123456789abcdef" {
		t.Fatalf("invalid or non-distinct v2HostToken: %q", hostToken)
	}
	if !strings.HasPrefix(hostSubject, "local-") || len(hostSubject) < 16 {
		t.Fatalf("invalid v2HostSubject: %q", hostSubject)
	}

	// Second run must be a pure idempotent no-op.
	res2, err := EnsureLocalV2HostBootstrap(HostBootstrapOptions{
		CoreConfigPath:  cfgPath,
		CredentialsPath: credsPath,
		ForbiddenTokens: []string{"manager-token-xyz-0123456789abcdef"},
	})
	if err != nil {
		t.Fatalf("second bootstrap failed: %v", err)
	}
	if res2.ConfigUpdated || res2.CredentialsUpdated || len(res2.BackupsCreated) != 0 {
		t.Fatalf("expected idempotent no-op, got %+v", res2)
	}
	afterCredsBytes2, _ := os.ReadFile(credsPath)
	if string(afterCredsBytes2) != string(afterCredsBytes) {
		t.Fatal("credentials file changed on idempotent rerun")
	}
}

func TestEnsureLocalV2HostBootstrapFailClosed(t *testing.T) {
	t.Run("corrupt json", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "core_service.local.json")
		credsPath := filepath.Join(dir, "credentials.local.json")
		_ = os.WriteFile(cfgPath, []byte("{bad json"), 0o600)
		_ = os.WriteFile(credsPath, []byte(`{"bearerToken":"abc"}`), 0o600)
		_, err := EnsureLocalV2HostBootstrap(HostBootstrapOptions{CoreConfigPath: cfgPath, CredentialsPath: credsPath})
		if err == nil || !strings.Contains(err.Error(), "core_config_invalid") {
			t.Fatalf("expected core_config_invalid, got %v", err)
		}
		raw, _ := os.ReadFile(cfgPath)
		if string(raw) != "{bad json" {
			t.Fatal("corrupt file must not be overwritten")
		}
	})

	t.Run("conflicting v2_hosts entry", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "assets"), 0o700)
		cfgPath := filepath.Join(dir, "core_service.local.json")
		credsPath := filepath.Join(dir, "credentials.local.json")
		orig := `{"data_dir":"./state","characters":{"dafeyu":{"assets_dir":"./assets"}},"owners":{"local-owner":{"token_env":"FEIYU_CORE_LOCAL_TOKEN","character_ids":["dafeyu"]}},"v2_hosts":{"local-dsh":{"token_env":"CUSTOM_TOKEN","subject_env":"CUSTOM_SUBJ"}}}`
		_ = os.WriteFile(cfgPath, []byte(orig), 0o600)
		_ = os.WriteFile(credsPath, []byte(`{"bearerToken":"abc"}`), 0o600)
		_, err := EnsureLocalV2HostBootstrap(HostBootstrapOptions{CoreConfigPath: cfgPath, CredentialsPath: credsPath})
		if err == nil || !strings.Contains(err.Error(), "host_config_conflict") {
			t.Fatalf("expected host_config_conflict, got %v", err)
		}
		raw, _ := os.ReadFile(cfgPath)
		if string(raw) != orig {
			t.Fatal("conflicting config must not be overwritten")
		}
	})

	t.Run("rejects manager token_env prefixes", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "assets"), 0o700)
		cfgPath := filepath.Join(dir, "core_service.local.json")
		credsPath := filepath.Join(dir, "credentials.local.json")
		_ = os.WriteFile(cfgPath, []byte(`{"data_dir":"./state","characters":{"dafeyu":{"assets_dir":"./assets"}},"owners":{"local-owner":{"token_env":"FEIYU_CORE_LOCAL_TOKEN","character_ids":["dafeyu"]}}}`), 0o600)
		_ = os.WriteFile(credsPath, []byte(`{"bearerToken":"abc"}`), 0o600)
		for _, badEnv := range []string{"TOKILIFE_V2_MANAGER_TOKEN", "TOKILIFE_V2_MANAGER_CUSTOM", "FEIYU_V2_MANAGER_LOCAL_TOKEN"} {
			_, err := EnsureLocalV2HostBootstrap(HostBootstrapOptions{
				CoreConfigPath:  cfgPath,
				CredentialsPath: credsPath,
				TokenEnv:        badEnv,
			})
			if err == nil || !strings.Contains(err.Error(), "must be an independent host variable") {
				t.Fatalf("expected rejection for token_env %q, got %v", badEnv, err)
			}
		}
	})
}
