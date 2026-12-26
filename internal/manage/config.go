// Package manage implements the single-user, same-machine TokiLife album
// management service. It is a separate loopback HTTP origin from Core and from
// the DSH plugin. The long-lived v2 manager credential is loaded and used only
// inside this service; the DSH plugin authenticates to the ticket endpoint with
// the installation-bound instance identity.
package manage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	instanceIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	spaceIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	envNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	managerIDRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

const (
	defaultListen = "127.0.0.1:7867"
)

// Config is the minimal local management service configuration. The Core
// origin and management space are fixed at install time and every management
// request is checked against them.
type Config struct {
	Listen                string `json:"listen"`
	PublicBaseURL         string `json:"public_base_url"`
	CoreBaseURL           string `json:"core_base_url"`
	SpaceID               string `json:"space_id"`
	ManagerCredentialFile string `json:"manager_credential_file"`
	InstallationsFile     string `json:"installations_file"`
}

// Installation is one installation-time authorization binding a named DSH
// instance to a fixed Core origin and management space.
type Installation struct {
	InstanceID     string `json:"instance_id"`
	Label          string `json:"label,omitempty"`
	CoreBaseURL    string `json:"core_base_url"`
	SpaceID        string `json:"space_id"`
	InstanceSecret string `json:"instance_secret"`
	Revoked        bool   `json:"revoked"`
}

// InstallationsFile is the on-disk installation authorization list. It is
// re-read for every ticket issuance and every management request so revocation
// takes effect immediately.
type InstallationsFile struct {
	Installations []Installation `json:"installations"`
}

// ManagerCredential is the shape shared with the existing local
// v2_manager.local.json file created by legacy manager-init.
type ManagerCredential struct {
	ManagerID string `json:"manager_id"`
	SpaceID   string `json:"space_id"`
	TokenEnv  string `json:"token_env"`
	Token     string `json:"token"`
}

// LoadConfig reads and validates the management service configuration.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode manage config: %w", err)
	}
	base := filepath.Dir(path)
	if cfg.ManagerCredentialFile == "" || cfg.InstallationsFile == "" {
		return nil, errors.New("manager_credential_file and installations_file are required")
	}
	cfg.ManagerCredentialFile = resolvePath(base, cfg.ManagerCredentialFile)
	cfg.InstallationsFile = resolvePath(base, cfg.InstallationsFile)
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Normalize validates fixed fields and fills defaults.
func (c *Config) Normalize() error {
	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = defaultListen
	}
	listenHost, listenPort, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if !isLoopbackHost(listenHost) {
		return errors.New("listen must be a loopback address")
	}
	if listenPort == "" || listenPort == "0" {
		return errors.New("listen port must be a fixed nonzero port")
	}
	c.Listen = net.JoinHostPort(strings.ToLower(listenHost), listenPort)

	core, err := NormalizeLoopbackBaseURL(c.CoreBaseURL)
	if err != nil {
		return fmt.Errorf("core_base_url: %w", err)
	}
	c.CoreBaseURL = core

	if !spaceIDRe.MatchString(c.SpaceID) {
		return errors.New("space_id is required and must match ^[a-z0-9][a-z0-9_-]{0,63}$")
	}
	if strings.TrimSpace(c.PublicBaseURL) == "" {
		c.PublicBaseURL = "http://" + c.Listen
	}
	pub, err := NormalizeLoopbackBaseURL(c.PublicBaseURL)
	if err != nil {
		return fmt.Errorf("public_base_url: %w", err)
	}
	pubURL, _ := url.Parse(pub)
	if !strings.EqualFold(pubURL.Host, c.Listen) {
		return fmt.Errorf("public_base_url host %q must match listen %q", pubURL.Host, c.Listen)
	}
	c.PublicBaseURL = pub
	if strings.TrimSpace(c.ManagerCredentialFile) == "" {
		return errors.New("manager_credential_file is required")
	}
	if strings.TrimSpace(c.InstallationsFile) == "" {
		return errors.New("installations_file is required")
	}
	return nil
}

func resolvePath(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(base, path))
}

// NormalizeLoopbackBaseURL accepts a loopback http origin with no path, query,
// fragment or userinfo and returns its normalized origin without a trailing
// slash.
func NormalizeLoopbackBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" {
		return "", errors.New("only loopback http is supported")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("URL must not contain userinfo, query or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("URL must be an origin without a path")
	}
	if u.Host == "" || !isLoopbackHost(u.Hostname()) {
		return "", errors.New("URL must use a loopback host")
	}
	if u.Port() == "" {
		return "", errors.New("URL must include an explicit port")
	}
	return "http://" + strings.ToLower(u.Host), nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// LoadManagerCredential reads and validates the long-lived management
// credential file. The returned token is held only by the manage service.
func LoadManagerCredential(path, fixedSpaceID string) (ManagerCredential, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ManagerCredential{}, err
	}
	var cred ManagerCredential
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cred); err != nil {
		return ManagerCredential{}, fmt.Errorf("decode manager credential: %w", err)
	}
	if !managerIDRe.MatchString(cred.ManagerID) {
		return ManagerCredential{}, errors.New("manager credential manager_id is invalid")
	}
	if cred.SpaceID != fixedSpaceID {
		return ManagerCredential{}, fmt.Errorf("manager credential space_id %q does not match fixed space %q", cred.SpaceID, fixedSpaceID)
	}
	if cred.TokenEnv == "" || !envNameRe.MatchString(cred.TokenEnv) {
		return ManagerCredential{}, errors.New("manager credential token_env is invalid")
	}
	if cred.Token == "" {
		cred.Token = os.Getenv(cred.TokenEnv)
	}
	if !visibleASCII(cred.Token) {
		return ManagerCredential{}, errors.New("manager credential token must be nonempty visible ASCII")
	}
	return cred, nil
}

func visibleASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

// LoadInstallations reads the installation authorization file. A missing or
// malformed file yields no authorizations so callers fail closed.
func LoadInstallations(path string) ([]Installation, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file InstallationsFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode installations: %w", err)
	}
	seen := make(map[string]struct{}, len(file.Installations))
	for i := range file.Installations {
		inst := &file.Installations[i]
		if !instanceIDRe.MatchString(inst.InstanceID) {
			return nil, fmt.Errorf("installation %d: invalid instance_id", i)
		}
		if _, dup := seen[inst.InstanceID]; dup {
			return nil, fmt.Errorf("installation %q is duplicated", inst.InstanceID)
		}
		seen[inst.InstanceID] = struct{}{}
		core, err := NormalizeLoopbackBaseURL(inst.CoreBaseURL)
		if err != nil {
			return nil, fmt.Errorf("installation %q: core_base_url: %w", inst.InstanceID, err)
		}
		inst.CoreBaseURL = core
		if !spaceIDRe.MatchString(inst.SpaceID) {
			return nil, fmt.Errorf("installation %q: invalid space_id", inst.InstanceID)
		}
		if len(inst.InstanceSecret) < 32 || !visibleASCII(inst.InstanceSecret) {
			return nil, fmt.Errorf("installation %q: instance_secret is invalid", inst.InstanceID)
		}
	}
	return file.Installations, nil
}

// FindAuthorizedInstallation returns the active installation matching the
// fixed Core origin and management space. Revoked or mismatched records are
// reported as not authorized.
func FindAuthorizedInstallation(installations []Installation, instanceID, coreBaseURL, spaceID string) (Installation, bool) {
	for _, inst := range installations {
		if inst.InstanceID != instanceID {
			continue
		}
		if inst.Revoked {
			return Installation{}, false
		}
		if inst.CoreBaseURL != coreBaseURL || inst.SpaceID != spaceID {
			return Installation{}, false
		}
		return inst, true
	}
	return Installation{}, false
}

// InstallationAuthorized reports whether the instance is still present and
// authorized for the fixed Core and space.
func InstallationAuthorized(installations []Installation, instanceID, coreBaseURL, spaceID string) bool {
	_, ok := FindAuthorizedInstallation(installations, instanceID, coreBaseURL, spaceID)
	return ok
}