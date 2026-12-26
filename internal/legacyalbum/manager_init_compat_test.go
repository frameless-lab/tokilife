package legacyalbum_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func legacyManagerConfig(t *testing.T, entry map[string]any) (root, cfgPath string) {
	t.Helper()
	root = t.TempDir()
	cfgPath = filepath.Join(root, "core_service.json")
	if err := os.MkdirAll(filepath.Join(root, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	v2Managers := map[string]any{}
	if entry != nil {
		v2Managers["mgr-legacy"] = entry
	}
	cfg := map[string]any{
		"data_dir": "./data",
		"characters": map[string]any{
			"dafeyu": map[string]any{"assets_dir": "./assets", "timezone": "Asia/Shanghai"},
		},
		"owners": map[string]any{
			"local-owner": map[string]any{"token_env": "TEST_LEGACY_OWNER", "character_ids": []string{"dafeyu"}},
		},
	}
	if entry != nil {
		cfg["v2_managers"] = v2Managers
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cfgPath, append(raw, '\n'))
	return root, cfgPath
}

func writeLegacyManagerCredential(t *testing.T, managerFile, managerID, spaceID, tokenEnv, token string) {
	t.Helper()
	raw, err := json.MarshalIndent(map[string]any{
		"manager_id": managerID,
		"space_id":   spaceID,
		"token_env":  tokenEnv,
		"token":      token,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, managerFile, append(raw, '\n'))
}

func readManagerCredentialFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestManagerInitLegacyCustomManagerFileCompat(t *testing.T) {
	const (
		managerID = "mgr-legacy"
		spaceID   = "space-legacy"
		tokenEnv  = "TEST_LEGACY_MANAGER_TOKEN"
		oldToken  = "tok-legacy-existing-must-not-rotate"
	)
	root, cfgPath := legacyManagerConfig(t, map[string]any{
		"token_env": tokenEnv,
		"space_id":  spaceID,
	})
	customDir := filepath.Join(root, "custom-creds")
	managerFile := filepath.Join(customDir, "manager.json")
	writeLegacyManagerCredential(t, managerFile, managerID, spaceID, tokenEnv, oldToken)
	credBefore := fileSHA256(t, managerFile)

	// Old-style CLI rerun with the same non-default --manager-file succeeds,
	// adds the credential_file reference and keeps the existing token.
	code, out, errOut := runCLI(t, "manager-init",
		"--config", cfgPath, "--manager-file", managerFile,
		"--manager-id", managerID, "--space-id", spaceID, "--token-env", tokenEnv, "--json")
	if code != 0 {
		t.Fatalf("legacy rerun exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	var first legacyalbum.ManagerInitResult
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	if !first.ConfigUpdated || first.FileCreated || !first.RestartNeeded {
		t.Fatalf("unexpected first legacy rerun result: %+v", first)
	}
	if strings.Contains(out, oldToken) {
		t.Fatal("manager-init output leaked existing manager token")
	}
	cfgAfterFirst := readManagerConfig(t, cfgPath)
	entry := cfgAfterFirst["v2_managers"].(map[string]any)[managerID].(map[string]any)
	if entry["token_env"] != tokenEnv || entry["space_id"] != spaceID {
		t.Fatalf("legacy entry identity changed: %v", entry)
	}
	if entry["credential_file"] != filepath.Clean(managerFile) {
		t.Fatalf("credential_file=%v, want %v", entry["credential_file"], filepath.Clean(managerFile))
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("config after legacy compatibility invalid: %v", err)
	}
	if got := fileSHA256(t, managerFile); got != credBefore {
		t.Fatal("legacy compatibility rewrote or rotated the existing credential file")
	}
	cred := readManagerCredentialFile(t, managerFile)
	if cred["token"] != oldToken {
		t.Fatalf("existing manager token rotated: %v", cred["token"])
	}

	// A second identical rerun is a strict no-op: no config or credential write.
	cfgSHAFirst := fileSHA256(t, cfgPath)
	code, out, errOut = runCLI(t, "manager-init",
		"--config", cfgPath, "--manager-file", managerFile,
		"--manager-id", managerID, "--space-id", spaceID, "--token-env", tokenEnv, "--json")
	if code != 0 {
		t.Fatalf("second rerun exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	var second legacyalbum.ManagerInitResult
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatal(err)
	}
	if second.ConfigUpdated || second.FileCreated || second.RestartNeeded {
		t.Fatalf("second legacy rerun should be a no-op: %+v", second)
	}
	if got := fileSHA256(t, cfgPath); got != cfgSHAFirst {
		t.Fatal("second legacy rerun rewrote the config")
	}
	if got := fileSHA256(t, managerFile); got != credBefore {
		t.Fatal("second legacy rerun rewrote the credential file")
	}
}

func TestManagerInitLegacyCompatConflictsRejected(t *testing.T) {
	cases := []struct {
		name        string
		entry       map[string]any
		credSpaceID string
		credToken   string
		credEnv     string
		wantErr     string
	}{
		{
			name: "explicit different credential path",
			entry: map[string]any{
				"token_env":       "TEST_LEGACY_MANAGER_TOKEN",
				"space_id":        "space-legacy",
				"credential_file": "/another/location/manager.json",
			},
			credSpaceID: "space-legacy", credToken: "tok-keep-explicit", credEnv: "TEST_LEGACY_MANAGER_TOKEN",
			wantErr: "manager_config_conflict",
		},
		{
			name: "different space identity",
			entry: map[string]any{
				"token_env": "TEST_LEGACY_MANAGER_TOKEN",
				"space_id":  "space-old",
			},
			credSpaceID: "space-new", credToken: "tok-keep-space", credEnv: "TEST_LEGACY_MANAGER_TOKEN",
			wantErr: "manager_config_conflict",
		},
		{
			name: "different token env identity",
			entry: map[string]any{
				"token_env": "OLD_LEGACY_MANAGER_TOKEN",
				"space_id":  "space-legacy",
			},
			credSpaceID: "space-legacy", credToken: "tok-keep-env", credEnv: "TEST_LEGACY_MANAGER_TOKEN",
			wantErr: "manager_config_conflict",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, cfgPath := legacyManagerConfig(t, tc.entry)
			managerFile := filepath.Join(root, "custom", "manager.json")
			writeLegacyManagerCredential(t, managerFile, "mgr-legacy", tc.credSpaceID, tc.credEnv, tc.credToken)
			cfgBefore := fileSHA256(t, cfgPath)
			credBefore := fileSHA256(t, managerFile)

			code, out, errOut := runCLI(t, "manager-init",
				"--config", cfgPath, "--manager-file", managerFile,
				"--manager-id", "mgr-legacy", "--space-id", tc.credSpaceID, "--token-env", tc.credEnv, "--json")
			if code == 0 {
				t.Fatalf("conflict rerun unexpectedly succeeded: stdout=%s", out)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("stderr=%q, want %s", errOut, tc.wantErr)
			}
			if got := fileSHA256(t, cfgPath); got != cfgBefore {
				t.Fatal("conflict rerun modified the config")
			}
			if got := fileSHA256(t, managerFile); got != credBefore {
				t.Fatal("conflict rerun modified the credential file")
			}
			cred := readManagerCredentialFile(t, managerFile)
			if cred["token"] != tc.credToken {
				t.Fatalf("conflict rerun rotated credential token: %v", cred["token"])
			}
		})
	}
}

func readManagerConfig(t *testing.T, cfgPath string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
