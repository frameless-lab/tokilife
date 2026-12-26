package manage

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/frameless-lab/tokilife/internal/media"
)

// PluginInstallation is the DSH-side installation authorization record. It
// lives in a local restricted file next to the plugin credentials and is read
// by the DSH plugin process. The long-lived v2 manager credential is never
// placed here.
type PluginInstallation struct {
	InstanceID     string `json:"instance_id"`
	InstanceSecret string `json:"instance_secret"`
	CoreBaseURL    string `json:"core_base_url"`
	SpaceID        string `json:"space_id"`
	ServiceURL     string `json:"service_url"`
}

// LoadPluginInstallation strictly reads and validates a DSH plugin
// installation authorization record without modifying it.
func LoadPluginInstallation(path string) (PluginInstallation, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return PluginInstallation{}, err
	}
	var inst PluginInstallation
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&inst); err != nil {
		return PluginInstallation{}, fmt.Errorf("decode plugin installation: %w", err)
	}
	if !instanceIDRe.MatchString(inst.InstanceID) {
		return PluginInstallation{}, errors.New("plugin installation instance_id is invalid")
	}
	if !spaceIDRe.MatchString(inst.SpaceID) {
		return PluginInstallation{}, errors.New("plugin installation space_id is invalid")
	}
	if len(inst.InstanceSecret) < 32 || !visibleASCII(inst.InstanceSecret) {
		return PluginInstallation{}, errors.New("plugin installation instance_secret is invalid")
	}
	core, err := NormalizeLoopbackBaseURL(inst.CoreBaseURL)
	if err != nil {
		return PluginInstallation{}, fmt.Errorf("plugin installation core_base_url: %w", err)
	}
	inst.CoreBaseURL = core
	svc, err := NormalizeLoopbackBaseURL(inst.ServiceURL)
	if err != nil {
		return PluginInstallation{}, fmt.Errorf("plugin installation service_url: %w", err)
	}
	inst.ServiceURL = svc
	return inst, nil
}

// InitOptions describes an explicit installation-time binding of one DSH
// instance to one fixed Core origin and management space.
type InitOptions struct {
	ConfigPath            string
	InstanceID            string
	Label                 string
	CoreBaseURL           string
	SpaceID               string
	ManagerCredentialFile string
	PluginInstallFile     string
	Listen                string
	PublicBaseURL         string
}

// InitInstall creates or updates the fixed management configuration and
// writes the matching installation authorization records. It refuses to
// silently change an existing fixed Core or space.
func InitInstall(opts InitOptions) (*Config, error) {
	if opts.ConfigPath == "" || opts.PluginInstallFile == "" {
		return nil, errors.New("config path and plugin install file are required")
	}
	if !instanceIDRe.MatchString(opts.InstanceID) {
		return nil, errors.New("instance_id is invalid")
	}
	if !spaceIDRe.MatchString(opts.SpaceID) {
		return nil, errors.New("space_id is invalid")
	}
	core, err := NormalizeLoopbackBaseURL(opts.CoreBaseURL)
	if err != nil {
		return nil, fmt.Errorf("core: %w", err)
	}
	cfgPath, err := filepath.Abs(opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	managerCred, err := filepath.Abs(opts.ManagerCredentialFile)
	if err != nil {
		return nil, err
	}
	if _, err := LoadManagerCredential(managerCred, opts.SpaceID); err != nil {
		return nil, fmt.Errorf("manager credential: %w", err)
	}

	var cfg *Config
	if _, statErr := os.Stat(cfgPath); statErr == nil {
		cfg, err = LoadConfig(cfgPath)
		if err != nil {
			return nil, err
		}
		if cfg.CoreBaseURL != core || cfg.SpaceID != opts.SpaceID {
			return nil, fmt.Errorf("manage config is already bound to core %s and space %s; refusing to change install authorization", cfg.CoreBaseURL, cfg.SpaceID)
		}
		if opts.Listen != "" && opts.Listen != cfg.Listen {
			return nil, errors.New("manage config is already bound to a different listen address")
		}
		if opts.PublicBaseURL != "" {
			pub, err := NormalizeLoopbackBaseURL(opts.PublicBaseURL)
			if err != nil {
				return nil, err
			}
			if pub != cfg.PublicBaseURL {
				return nil, errors.New("manage config is already bound to a different public_base_url")
			}
		}
	} else if os.IsNotExist(statErr) {
		listen := opts.Listen
		if listen == "" {
			listen = defaultListen
		}
		cfg = &Config{
			Listen:                listen,
			PublicBaseURL:         opts.PublicBaseURL,
			CoreBaseURL:           core,
			SpaceID:               opts.SpaceID,
			ManagerCredentialFile: managerCred,
			InstallationsFile:     filepath.Join(filepath.Dir(cfgPath), "manage_installations.json"),
		}
		if err := cfg.Normalize(); err != nil {
			return nil, err
		}
	} else {
		return nil, statErr
	}

	var list []Installation
	if raw, err := os.ReadFile(cfg.InstallationsFile); err == nil {
		var file InstallationsFile
		if err := json.Unmarshal(raw, &file); err != nil {
			return nil, fmt.Errorf("decode existing installations: %w", err)
		}
		list = file.Installations
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return nil, err
	}
	secret := hex.EncodeToString(secretBytes)
	replaced := false
	for i := range list {
		if list[i].InstanceID == opts.InstanceID {
			list[i] = Installation{
				InstanceID:     opts.InstanceID,
				Label:          opts.Label,
				CoreBaseURL:    cfg.CoreBaseURL,
				SpaceID:        cfg.SpaceID,
				InstanceSecret: secret,
			}
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, Installation{
			InstanceID:     opts.InstanceID,
			Label:          opts.Label,
			CoreBaseURL:    cfg.CoreBaseURL,
			SpaceID:        cfg.SpaceID,
			InstanceSecret: secret,
		})
	}
	installationsJSON, err := json.MarshalIndent(InstallationsFile{Installations: list}, "", "  ")
	if err != nil {
		return nil, err
	}
	installationsJSON = append(installationsJSON, '\n')
	if err := os.MkdirAll(filepath.Dir(cfg.InstallationsFile), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(cfg.InstallationsFile, installationsJSON, 0o600); err != nil {
		return nil, err
	}
	configJSON, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	configJSON = append(configJSON, '\n')
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(cfgPath, configJSON, 0o600); err != nil {
		return nil, err
	}
	plugin := PluginInstallation{
		InstanceID:     opts.InstanceID,
		InstanceSecret: secret,
		CoreBaseURL:    cfg.CoreBaseURL,
		SpaceID:        cfg.SpaceID,
		ServiceURL:     cfg.PublicBaseURL,
	}
	pluginJSON, err := json.MarshalIndent(plugin, "", "  ")
	if err != nil {
		return nil, err
	}
	pluginJSON = append(pluginJSON, '\n')
	pluginPath, err := filepath.Abs(opts.PluginInstallFile)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(pluginPath), 0o700); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(pluginPath, pluginJSON, 0o600); err != nil {
		return nil, err
	}
	return cfg, nil
}

// SetInstallationRevoked flips the revocation marker for one installation.
// The management service re-reads this file on every request.
func SetInstallationRevoked(configPath, instanceID string, revoked bool) error {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(cfg.InstallationsFile)
	if err != nil {
		return err
	}
	var file InstallationsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return err
	}
	found := false
	for i := range file.Installations {
		if file.Installations[i].InstanceID == instanceID {
			file.Installations[i].Revoked = revoked
			found = true
		}
	}
	if !found {
		return errors.New("installation not found")
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(cfg.InstallationsFile, data, 0o600)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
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
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Chmod(mode) // mode is best-effort on filesystems without POSIX permissions
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := media.RenameAtomicWithRetry(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
