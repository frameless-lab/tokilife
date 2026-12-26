package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/legacyalbum"
	"github.com/frameless-lab/tokilife/internal/manage"
)

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = oldStdout
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func setupV11Dir(t *testing.T) (dir, cfgPath, credsPath, photoPath, settingsPath string) {
	t.Helper()
	dir = t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(assetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	photoPath = filepath.Join(assetsDir, "sofa.png")
	if err := os.WriteFile(photoPath, []byte("fake-png-bytes-for-u201"), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsPath = filepath.Join(stateDir, ".local_settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"volcengine_api_key":"ark-test-secret-key-9f2a"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath = filepath.Join(dir, "core_service.local.json")
	origCfg := `{
  "data_dir": "./state",
  "characters": {
    "dafeyu": { "assets_dir": "./assets", "timezone": "Asia/Shanghai" }
  },
  "owners": {
    "local-owner": { "token_env": "FEIYU_CORE_LOCAL_TOKEN", "character_ids": ["dafeyu"], "trusted_local_paths": true }
  }
}
`
	if err := os.WriteFile(cfgPath, []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	credsPath = filepath.Join(dir, "credentials.local.json")
	origCreds := `{
  "bearerToken": "v1-owner-bearer-token-abcdef0123456789",
  "mediaSigningKey": "v1-media-signing-key-abcdef0123456789",
  "assetsRoot": "` + strings.ReplaceAll(assetsDir, `\`, `\\`) + `"
}
`
	if err := os.WriteFile(credsPath, []byte(origCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, cfgPath, credsPath, photoPath, settingsPath
}

func TestU201AndU202BootstrapLocalUpgradeIdempotentAndFailClosed(t *testing.T) {
	dir, cfgPath, credsPath, photoPath, settingsPath := setupV11Dir(t)
	origPhotoHash := sha256File(t, photoPath)
	origSettingsHash := sha256File(t, settingsPath)

	// Run 1: V1.1 -> V1.2 bootstrap-local
	code, out := captureStdout(t, func() int {
		return runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath})
	})
	if code != 0 {
		t.Fatalf("bootstrap-local run 1 failed (exit %d): %s", code, out)
	}
	var sum1 bootstrapLocalSummary
	if err := json.Unmarshal([]byte(out), &sum1); err != nil {
		t.Fatalf("invalid stdout json: %v (%q)", err, out)
	}
	if sum1.Status != "bootstrapped" {
		t.Fatalf("expected status=bootstrapped, got %q", sum1.Status)
	}
	if !sum1.Files.V2Manager || !sum1.Files.ManageConfig || !sum1.Files.ManageInstallations || !sum1.Files.PluginInstall {
		t.Fatalf("expected all files present, got %+v", sum1.Files)
	}
	// Verify v2_generation.seedream_default was bootstrapped into core_service.local.json.
	loadedCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after bootstrap-local failed: %v", err)
	}
	seedreamProf, ok := loadedCfg.V2Generation[config.DefaultV2GenerationProfileID]
	if !ok {
		t.Fatalf("expected v2_generation.%s in bootstrapped core config, got %+v", config.DefaultV2GenerationProfileID, loadedCfg.V2Generation)
	}
	if seedreamProf.BaseURL != config.DefaultV2GenerationBaseURL || seedreamProf.Model != config.DefaultV2GenerationModel || seedreamProf.APIKeyEnv != config.DefaultV2GenerationAPIKeyEnv || seedreamProf.UnitPriceUnits <= 0 {
		t.Fatalf("unexpected bootstrapped seedream_default profile: %+v", seedreamProf)
	}

	// Verify zero secrets in stdout summary.
	mgrCred, err := manage.LoadManagerCredential(filepath.Join(dir, "v2_manager.local.json"), defaultLocalSpaceID)
	if err != nil {
		t.Fatalf("load manager cred: %v", err)
	}
	plugInst, err := manage.LoadPluginInstallation(filepath.Join(dir, "manage_install.local.json"))
	if err != nil {
		t.Fatalf("load plugin install: %v", err)
	}
	var credsMap map[string]any
	cb, _ := os.ReadFile(credsPath)
	_ = json.Unmarshal(cb, &credsMap)
	hostToken, _ := credsMap["v2HostToken"].(string)
	for _, secret := range []string{
		"v1-owner-bearer-token-abcdef0123456789",
		"v1-media-signing-key-abcdef0123456789",
		"ark-test-secret-key-9f2a",
		mgrCred.Token,
		plugInst.InstanceSecret,
		hostToken,
	} {
		if secret != "" && strings.Contains(out, secret) {
			t.Fatalf("bootstrap-local stdout leaked secret material")
		}
	}

	// Verify distinctness of host token vs v1 bearer vs media key vs manager token.
	if hostToken == "" || hostToken == mgrCred.Token || hostToken == credsMap["bearerToken"] || hostToken == credsMap["mediaSigningKey"] {
		t.Fatalf("v2HostToken is empty or collides with another credential")
	}

	// Verify backups exist and original V1 assets & .local_settings.json are untouched.
	if _, err := os.Stat(cfgPath + ".pre-v12.bak"); err != nil {
		t.Fatalf("missing core config backup: %v", err)
	}
	if _, err := os.Stat(credsPath + ".pre-v12.bak"); err != nil {
		t.Fatalf("missing credentials backup: %v", err)
	}
	if sha256File(t, photoPath) != origPhotoHash {
		t.Fatal("V1 assets photo was modified")
	}
	if sha256File(t, settingsPath) != origSettingsHash {
		t.Fatal(".local_settings.json API key file was modified")
	}

	// Run 2 & 3: idempotent no-op (no secret rotation).
	mgrHash := sha256File(t, filepath.Join(dir, "v2_manager.local.json"))
	instHash := sha256File(t, filepath.Join(dir, "manage_install.local.json"))
	credsHash := sha256File(t, credsPath)
	cfgHash := sha256File(t, cfgPath)
	for i := 2; i <= 3; i++ {
		code, out = captureStdout(t, func() int {
			return runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath})
		})
		if code != 0 {
			t.Fatalf("bootstrap-local run %d failed", i)
		}
		var sum bootstrapLocalSummary
		if err := json.Unmarshal([]byte(out), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.Status != "already_ready" || len(sum.BootstrappedItem) != 0 {
			t.Fatalf("run %d expected already_ready no-op, got %+v", i, sum)
		}
	}
	if sha256File(t, filepath.Join(dir, "v2_manager.local.json")) != mgrHash ||
		sha256File(t, filepath.Join(dir, "manage_install.local.json")) != instHash ||
		sha256File(t, credsPath) != credsHash ||
		sha256File(t, cfgPath) != cfgHash {
		t.Fatal("idempotent rerun rotated secrets or modified files")
	}

	// Fail-Closed: different space_id or core URL must fail without modifying files.
	if rc := runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath, "--space", "other-space"}); rc == 0 {
		t.Fatal("expected failure on conflicting --space")
	}
	if rc := runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath, "--core", "http://127.0.0.1:9999"}); rc == 0 {
		t.Fatal("expected failure on conflicting --core")
	}
	if rc := runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath, "--core", "https://example.com:7866"}); rc == 0 {
		t.Fatal("expected failure on non-loopback --core")
	}
	if sha256File(t, filepath.Join(dir, "manage_install.local.json")) != instHash {
		t.Fatal("conflict failure must not alter manage_install.local.json")
	}
}

func TestBootstrapLocalCompatibleWithU1ManagerInit(t *testing.T) {
	dir, cfgPath, credsPath, _, _ := setupV11Dir(t)

	// Run U1 legacy-album manager-init first with its default TOKILIFE_V2_MANAGER_TOKEN.
	mgrFile := filepath.Join(dir, "v2_manager.local.json")
	if _, err := legacyalbum.ManagerInit(cfgPath, mgrFile, "local-album-manager", "local-space", "TOKILIFE_V2_MANAGER_TOKEN"); err != nil {
		t.Fatalf("U1 ManagerInit failed: %v", err)
	}
	mgrHashBefore := sha256File(t, mgrFile)

	// Now bootstrap-local must succeed idempotently without manager_file_conflict
	// and without rotating the U1 manager credential.
	code, out := captureStdout(t, func() int {
		return runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath})
	})
	if code != 0 {
		t.Fatalf("bootstrap-local after U1 manager-init failed (exit %d): %s", code, out)
	}
	var sum bootstrapLocalSummary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("invalid stdout json: %v", err)
	}
	if sum.Status != "bootstrapped" {
		t.Fatalf("expected status=bootstrapped, got %+v", sum)
	}
	if sha256File(t, mgrFile) != mgrHashBefore {
		t.Fatal("bootstrap-local must not rotate or rewrite existing U1 v2_manager.local.json")
	}

	// Second run must be already_ready no-op.
	code2, out2 := captureStdout(t, func() int {
		return runBootstrapLocal([]string{"--config", cfgPath, "--credentials", credsPath})
	})
	if code2 != 0 {
		t.Fatalf("bootstrap-local rerun failed (exit %d): %s", code2, out2)
	}
	var sum2 bootstrapLocalSummary
	if err := json.Unmarshal([]byte(out2), &sum2); err != nil {
		t.Fatal(err)
	}
	if sum2.Status != "already_ready" || len(sum2.BootstrappedItem) != 0 {
		t.Fatalf("expected already_ready rerun, got %+v", sum2)
	}
}
