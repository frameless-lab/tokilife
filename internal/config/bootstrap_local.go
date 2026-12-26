package config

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

	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	// DefaultLocalHostID is the default V2 host adapter identifier created by
	// same-machine bootstrap-local.
	DefaultLocalHostID = "local-dsh"
	// DefaultLocalHostTokenEnv is the environment variable name referenced by
	// v2_hosts[DefaultLocalHostID].
	DefaultLocalHostTokenEnv = "FEIYU_V2_HOST_LOCAL_TOKEN"
	// DefaultLocalHostSubjectEnv is the environment variable name referenced by
	// v2_hosts[DefaultLocalHostID] for the stable host account subject.
	DefaultLocalHostSubjectEnv = "FEIYU_V2_HOST_LOCAL_SUBJECT"
)

// EnsureBackupPreV12 copies path to <path>.pre-v12.bak with 0600 permissions
// if the backup does not already exist. It returns the backup path and whether
// a new backup file was created.
func EnsureBackupPreV12(path string) (string, bool, error) {
	bakPath := path + ".pre-v12.bak"
	if _, err := os.Stat(bakPath); err == nil {
		return bakPath, false, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("inspect backup %s: %w", bakPath, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, fmt.Errorf("read file for backup %s: %w", path, err)
	}
	if err := WritePrivateFileAtomic(bakPath, raw, 0o600); err != nil {
		return "", false, fmt.Errorf("write backup %s: %w", bakPath, err)
	}
	return bakPath, true, nil
}

// WritePrivateFileAtomic writes data to a temporary file in the same directory,
// fsyncs it, applies mode, and atomically renames it into place.
func WritePrivateFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tokilife-tmp-*")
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
	_ = tmp.Chmod(mode)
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

// ReadJSONObjectRaw reads a UTF-8 (optional BOM) JSON file and verifies its
// root value is a JSON object, returning the raw file bytes and decoded field
// map so unknown fields can be preserved verbatim.
func ReadJSONObjectRaw(path string) ([]byte, map[string]json.RawMessage, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	trimmed := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, nil, fmt.Errorf("invalid JSON object in %s: %w", path, err)
	}
	if obj == nil {
		return nil, nil, fmt.Errorf("expected JSON object in %s, got null", path)
	}
	return raw, obj, nil
}

// MarshalJSONObjectFormatted encodes a map of raw JSON values with stable
// indentation and no HTML escaping.
func MarshalJSONObjectFormatted(obj map[string]json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(obj); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func randomHexToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func collectJSONStringsLocal(v any, out map[string]struct{}) {
	switch t := v.(type) {
	case string:
		if s := strings.TrimSpace(t); s != "" {
			out[s] = struct{}{}
		}
	case map[string]any:
		for _, vv := range t {
			collectJSONStringsLocal(vv, out)
		}
	case []any:
		for _, vv := range t {
			collectJSONStringsLocal(vv, out)
		}
	}
}

func decodeJSONStringField(obj map[string]json.RawMessage, key string) (string, bool, error) {
	raw, ok := obj[key]
	if !ok || len(bytes.TrimSpace(raw)) == 0 {
		return "", false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", true, fmt.Errorf("field %q is not a string", key)
	}
	return strings.TrimSpace(s), true, nil
}

// HostBootstrapOptions configures EnsureLocalV2HostBootstrap.
type HostBootstrapOptions struct {
	CoreConfigPath  string
	CredentialsPath string
	HostID          string
	TokenEnv        string
	SubjectEnv      string
	ForbiddenTokens []string // e.g. manager bearer token
}

// HostBootstrapResult reports non-secret changes performed by
// EnsureLocalV2HostBootstrap.
type HostBootstrapResult struct {
	ConfigUpdated      bool
	CredentialsUpdated bool
	BackupsCreated     []string
}

// EnsureLocalV2HostBootstrap idempotently adds a dedicated v2_hosts entry to
// core_service.local.json and a distinct v2HostToken (plus stable
// v2HostSubject) to credentials.local.json without modifying existing V1
// fields. Before the first write to either file, a *.pre-v12.bak copy is saved.
// Corrupt JSON or conflicting v2_hosts entries fail closed without overwriting.
func EnsureLocalV2HostBootstrap(opts HostBootstrapOptions) (*HostBootstrapResult, error) {
	hostID := strings.TrimSpace(opts.HostID)
	if hostID == "" {
		hostID = DefaultLocalHostID
	}
	if !IdentifierRe.MatchString(hostID) {
		return nil, fmt.Errorf("invalid host_id: %q", hostID)
	}
	tokenEnv := strings.TrimSpace(opts.TokenEnv)
	if tokenEnv == "" {
		tokenEnv = DefaultLocalHostTokenEnv
	}
	subjectEnv := strings.TrimSpace(opts.SubjectEnv)
	if subjectEnv == "" {
		subjectEnv = DefaultLocalHostSubjectEnv
	}
	if !EnvNameRe.MatchString(tokenEnv) || !EnvNameRe.MatchString(subjectEnv) {
		return nil, errors.New("invalid host token_env or subject_env")
	}
	if tokenEnv == "FEIYU_CORE_LOCAL_TOKEN" || tokenEnv == "FEIYU_CORE_MEDIA_SIGNING_KEY" ||
		strings.HasPrefix(tokenEnv, "FEIYU_V2_MANAGER_") || strings.HasPrefix(tokenEnv, "TOKILIFE_V2_MANAGER_") {
		return nil, fmt.Errorf("token_env %q must be an independent host variable", tokenEnv)
	}

	rawCfg, cfgObj, err := ReadJSONObjectRaw(opts.CoreConfigPath)
	if err != nil {
		return nil, fmt.Errorf("core_config_invalid: %w", err)
	}
	rawCreds, credsObj, err := ReadJSONObjectRaw(opts.CredentialsPath)
	if err != nil {
		return nil, fmt.Errorf("credentials_invalid: %w", err)
	}

	// Validate existing v2_hosts entry if present.
	hosts := map[string]rawV2HostSettings{}
	if rawHosts, ok := cfgObj["v2_hosts"]; ok && len(bytes.TrimSpace(rawHosts)) > 0 {
		if err := json.Unmarshal(rawHosts, &hosts); err != nil {
			return nil, fmt.Errorf("core_config_invalid: v2_hosts is not a valid object: %w", err)
		}
	}

	configUpdated := false
	if existing, exists := hosts[hostID]; exists {
		if !EnvNameRe.MatchString(existing.TokenEnv) {
			return nil, fmt.Errorf("host_config_conflict: existing v2_hosts[%q] has invalid token_env", hostID)
		}
		if existing.SubjectEnv == nil || !EnvNameRe.MatchString(strings.TrimSpace(*existing.SubjectEnv)) {
			return nil, fmt.Errorf("host_config_conflict: existing v2_hosts[%q] has missing or invalid subject_env", hostID)
		}
		if existing.TokenEnv != tokenEnv || strings.TrimSpace(*existing.SubjectEnv) != subjectEnv {
			return nil, fmt.Errorf("host_config_conflict: v2_hosts[%q] already has different token_env/subject_env", hostID)
		}
	} else {
		se := subjectEnv
		hosts[hostID] = rawV2HostSettings{TokenEnv: tokenEnv, SubjectEnv: &se}
		merged, err := json.Marshal(hosts)
		if err != nil {
			return nil, err
		}
		cfgObj["v2_hosts"] = merged
		configUpdated = true
	}

	// Collect all existing secrets to guarantee distinctness for newly generated v2HostToken.
	forbidden := map[string]struct{}{}
	for _, ft := range opts.ForbiddenTokens {
		if s := strings.TrimSpace(ft); s != "" {
			forbidden[s] = struct{}{}
		}
	}
	var credsAny any
	if err := json.Unmarshal(bytes.TrimPrefix(rawCreds, []byte{0xEF, 0xBB, 0xBF}), &credsAny); err == nil {
		collectJSONStringsLocal(credsAny, forbidden)
	}

	existingHostToken, _, err := decodeJSONStringField(credsObj, "v2HostToken")
	if err != nil {
		return nil, fmt.Errorf("credentials_invalid: %w", err)
	}
	existingSubject, _, err := decodeJSONStringField(credsObj, "v2HostSubject")
	if err != nil {
		return nil, fmt.Errorf("credentials_invalid: %w", err)
	}

	credsUpdated := false
	if existingHostToken == "" {
		// Also reject if legacy v1 bearerToken / mediaSigningKey collides with any forbidden token check.
		token := ""
		for {
			candidate, gerr := randomHexToken(32)
			if gerr != nil {
				return nil, gerr
			}
			if _, clash := forbidden[candidate]; !clash {
				token = candidate
				break
			}
		}
		enc, _ := json.Marshal(token)
		credsObj["v2HostToken"] = enc
		credsUpdated = true
	} else {
		// If v2HostToken already exists, fail closed if it collides with bearerToken, mediaSigningKey, or manager token.
		bearer, _, _ := decodeJSONStringField(credsObj, "bearerToken")
		mediaKey, _, _ := decodeJSONStringField(credsObj, "mediaSigningKey")
		if (bearer != "" && existingHostToken == bearer) || (mediaKey != "" && existingHostToken == mediaKey) {
			return nil, errors.New("host_token_conflict: existing v2HostToken must differ from bearerToken and mediaSigningKey")
		}
		for _, ft := range opts.ForbiddenTokens {
			if ft != "" && existingHostToken == ft {
				return nil, errors.New("host_token_conflict: existing v2HostToken must differ from manager credential")
			}
		}
	}

	if existingSubject == "" {
		subjSuffix, gerr := randomHexToken(16)
		if gerr != nil {
			return nil, gerr
		}
		subj := "local-" + subjSuffix
		enc, _ := json.Marshal(subj)
		credsObj["v2HostSubject"] = enc
		credsUpdated = true
	}

	result := &HostBootstrapResult{
		ConfigUpdated:      configUpdated,
		CredentialsUpdated: credsUpdated,
	}

	if credsUpdated {
		bak, created, err := EnsureBackupPreV12(opts.CredentialsPath)
		if err != nil {
			return nil, err
		}
		if created {
			result.BackupsCreated = append(result.BackupsCreated, bak)
		}
		out, err := MarshalJSONObjectFormatted(credsObj)
		if err != nil {
			return nil, err
		}
		if err := WritePrivateFileAtomic(opts.CredentialsPath, out, 0o600); err != nil {
			return nil, fmt.Errorf("write credentials: %w", err)
		}
	}

	if configUpdated {
		bak, created, err := EnsureBackupPreV12(opts.CoreConfigPath)
		if err != nil {
			return nil, err
		}
		if created {
			result.BackupsCreated = append(result.BackupsCreated, bak)
		}
		out, err := MarshalJSONObjectFormatted(cfgObj)
		if err != nil {
			return nil, err
		}
		if err := WritePrivateFileAtomic(opts.CoreConfigPath, out, 0o600); err != nil {
			return nil, fmt.Errorf("write core config: %w", err)
		}
		if _, lerr := Load(opts.CoreConfigPath); lerr != nil {
			_ = WritePrivateFileAtomic(opts.CoreConfigPath, rawCfg, 0o600)
			if credsUpdated {
				_ = WritePrivateFileAtomic(opts.CredentialsPath, rawCreds, 0o600)
			}
			return nil, fmt.Errorf("updated core config did not validate, restored previous config: %w", lerr)
		}
	}

	return result, nil
}

// EnsureLocalV2GenerationBootstrap idempotently ensures that
// core_service.local.json contains a default v2_generation.seedream_default
// channel profile without altering existing V1/V2 settings or custom profiles.
// Before modifying core_service.local.json, a *.pre-v12.bak copy is saved.
func EnsureLocalV2GenerationBootstrap(coreConfigPath string) (updated bool, backups []string, err error) {
	rawCfg, cfgObj, err := ReadJSONObjectRaw(coreConfigPath)
	if err != nil {
		return false, nil, fmt.Errorf("core_config_invalid: %w", err)
	}

	profiles := map[string]rawV2GenerationChannel{}
	if rawGen, ok := cfgObj["v2_generation"]; ok && len(bytes.TrimSpace(rawGen)) > 0 {
		if err := json.Unmarshal(rawGen, &profiles); err != nil {
			return false, nil, fmt.Errorf("core_config_invalid: v2_generation is not a valid object: %w", err)
		}
	}
	if _, exists := profiles[DefaultV2GenerationProfileID]; exists {
		return false, nil, nil
	}

	def := DefaultV2GenerationChannelSettings()
	unitPrice := def.UnitPriceUnits
	timeoutSec := def.TimeoutSeconds
	profiles[DefaultV2GenerationProfileID] = rawV2GenerationChannel{
		BaseURL:        def.BaseURL,
		Model:          def.Model,
		APIKeyEnv:      def.APIKeyEnv,
		UnitPriceUnits: &unitPrice,
		TimeoutSeconds: &timeoutSec,
	}
	merged, err := json.Marshal(profiles)
	if err != nil {
		return false, nil, err
	}
	cfgObj["v2_generation"] = merged

	bak, created, err := EnsureBackupPreV12(coreConfigPath)
	if err != nil {
		return false, nil, err
	}
	if created {
		backups = append(backups, bak)
	}
	out, err := MarshalJSONObjectFormatted(cfgObj)
	if err != nil {
		return false, nil, err
	}
	if err := WritePrivateFileAtomic(coreConfigPath, out, 0o600); err != nil {
		return false, nil, fmt.Errorf("write core config: %w", err)
	}
	if _, lerr := Load(coreConfigPath); lerr != nil {
		_ = WritePrivateFileAtomic(coreConfigPath, rawCfg, 0o600)
		return false, nil, fmt.Errorf("updated core config did not validate, restored previous config: %w", lerr)
	}
	return true, backups, nil
}
