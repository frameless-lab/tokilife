package legacyalbum

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
)

// ManagerInitResult reports only non-secret identity metadata.
type ManagerInitResult struct {
	Command       string `json:"command"`
	ManagerID     string `json:"manager_id"`
	SpaceID       string `json:"space_id"`
	TokenEnv      string `json:"token_env"`
	ManagerFile   string `json:"manager_file"`
	ConfigPath    string `json:"config_path"`
	ConfigUpdated bool   `json:"config_updated"`
	FileCreated   bool   `json:"file_created"`
	RestartNeeded bool   `json:"restart_needed"`
}

func writePrivateFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".legacy-album-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil && mode == 0o600 {
		// Windows does not map POSIX modes; directory ACLs restrict access.
		_ = err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, mode)
	if err := media.RenameAtomicWithRetry(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func collectJSONStrings(v any, out map[string]struct{}) {
	switch t := v.(type) {
	case string:
		if t != "" {
			out[t] = struct{}{}
		}
	case map[string]any:
		for _, vv := range t {
			collectJSONStrings(vv, out)
		}
	case []any:
		for _, vv := range t {
			collectJSONStrings(vv, out)
		}
	}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ManagerInit creates a local-only management identity for the legacy album
// upgrade and adds its v2_managers entry to the Core service config. It never
// reuses or prints the legacy owner bearer or signing key.
func ManagerInit(configPath, managerFile, managerID, spaceID, tokenEnv string) (*ManagerInitResult, error) {
	if strings.TrimSpace(managerID) == "" || strings.TrimSpace(spaceID) == "" || strings.TrimSpace(tokenEnv) == "" {
		return nil, errors.New("manager-id, space-id and token-env are required")
	}
	if tokenEnv == "FEIYU_CORE_LOCAL_TOKEN" || tokenEnv == "FEIYU_CORE_MEDIA_SIGNING_KEY" {
		return nil, errors.New("token-env must be an independent manager variable")
	}
	if managerFile == "" {
		managerFile = credentialPathFor("", configPath)
	}
	rawCfg, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	rawCfg = bytes.TrimPrefix(rawCfg, []byte{0xEF, 0xBB, 0xBF})
	var cfgMap map[string]json.RawMessage
	if err := json.Unmarshal(rawCfg, &cfgMap); err != nil {
		return nil, fmt.Errorf("config is not a JSON object: %w", err)
	}

	// Load or create the local credential file.
	var identity ManagerIdentity
	fileCreated := false
	credentialExisted := false
	if rawID, rerr := os.ReadFile(managerFile); rerr == nil {
		credentialExisted = true
		identity, err = parseManagerIdentity(rawID)
		if err != nil {
			return nil, err
		}
		if identity.ManagerID != managerID || identity.SpaceID != spaceID || identity.TokenEnv != tokenEnv {
			return nil, errors.New("manager_file_conflict: existing manager credential file belongs to a different identity")
		}
	} else if os.IsNotExist(rerr) {
		token, terr := randomToken()
		if terr != nil {
			return nil, terr
		}
		// Never reuse the legacy owner bearer or signing key.
		credsPath := filepath.Join(filepath.Dir(configPath), "credentials.local.json")
		if rawCreds, cerr := os.ReadFile(credsPath); cerr == nil {
			var parsed any
			if json.Unmarshal(bytes.TrimPrefix(rawCreds, []byte{0xEF, 0xBB, 0xBF}), &parsed) == nil {
				existing := map[string]struct{}{}
				collectJSONStrings(parsed, existing)
				for {
					if _, clash := existing[token]; !clash {
						break
					}
					if token, terr = randomToken(); terr != nil {
						return nil, terr
					}
				}
			}
		}
		identity = ManagerIdentity{ManagerID: managerID, SpaceID: spaceID, TokenEnv: tokenEnv, Token: token}
	} else {
		return nil, fmt.Errorf("read manager credential file: %w", rerr)
	}

	// Merge v2_managers entry without touching other managers.
	type managerEntry struct {
		TokenEnv       string `json:"token_env"`
		SpaceID        string `json:"space_id"`
		CredentialFile string `json:"credential_file,omitempty"`
	}
	managers := map[string]managerEntry{}
	if rawManagers, ok := cfgMap["v2_managers"]; ok && len(bytes.TrimSpace(rawManagers)) > 0 {
		if err := json.Unmarshal(rawManagers, &managers); err != nil {
			return nil, errors.New("config v2_managers is not a valid object")
		}
	}
	// Core reads a sibling v2_manager.local.json by default. Only a custom
	// --manager-file location needs an explicit credential_file reference.
	credentialFile := ""
	defaultManagerFile := credentialPathFor("", configPath)
	if absManager, aerr := filepath.Abs(managerFile); aerr == nil {
		if absDefault, derr := filepath.Abs(defaultManagerFile); derr == nil {
			if filepath.Clean(absManager) != filepath.Clean(absDefault) {
				credentialFile = filepath.Clean(absManager)
			}
		}
	}
	configUpdated := false
	if entry, exists := managers[managerID]; exists {
		switch {
		case entry.TokenEnv != tokenEnv || entry.SpaceID != spaceID:
			return nil, errors.New("manager_config_conflict: v2_managers already has a different entry for this manager id")
		case entry.CredentialFile == credentialFile:
			// Exact match, including the default sibling credential file, is a no-op.
		case entry.CredentialFile == "" && credentialFile != "" && credentialExisted:
			// Legacy configs created before credential_file was recorded have no
			// explicit path even when manager-init wrote a custom --manager-file.
			// The existing credential already matched the requested identity above:
			// reference it in place and keep the original token untouched.
			entry.CredentialFile = credentialFile
			managers[managerID] = entry
			merged, _ := json.Marshal(managers)
			cfgMap["v2_managers"] = merged
			configUpdated = true
		default:
			return nil, errors.New("manager_config_conflict: v2_managers already has a different entry for this manager id")
		}
	} else {
		managers[managerID] = managerEntry{TokenEnv: tokenEnv, SpaceID: spaceID, CredentialFile: credentialFile}
		merged, _ := json.Marshal(managers)
		cfgMap["v2_managers"] = merged
		configUpdated = true
	}

	if fileCreated == false {
		if _, statErr := os.Stat(managerFile); os.IsNotExist(statErr) {
			fileCreated = true
		}
	}
	if fileCreated {
		rawID, _ := json.MarshalIndent(identity, "", "  ")
		rawID = append(rawID, '\n')
		if err := writePrivateFileAtomic(managerFile, rawID, 0o600); err != nil {
			return nil, fmt.Errorf("write manager credential file: %w", err)
		}
	} else {
		_ = os.Chmod(managerFile, 0o600)
	}

	if configUpdated {
		var out bytes.Buffer
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(cfgMap); err != nil {
			return nil, err
		}
		// Validate the updated config by parsing it in place, restoring on failure.
		if err := writePrivateFileAtomic(configPath, out.Bytes(), 0o600); err != nil {
			return nil, fmt.Errorf("write config: %w", err)
		}
		if _, lerr := config.Load(configPath); lerr != nil {
			_ = writePrivateFileAtomic(configPath, rawCfg, 0o600)
			if fileCreated {
				_ = os.Remove(managerFile)
			}
			return nil, fmt.Errorf("updated config did not validate, restored previous config: %w", lerr)
		}
	}

	return &ManagerInitResult{
		Command: "manager-init", ManagerID: managerID, SpaceID: spaceID, TokenEnv: tokenEnv,
		ManagerFile: managerFile, ConfigPath: configPath, ConfigUpdated: configUpdated,
		FileCreated: fileCreated, RestartNeeded: configUpdated || fileCreated,
	}, nil
}
