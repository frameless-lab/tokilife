// Package config loads and validates Core service configuration, owner authentication, and local Studio settings.
package config

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/media"
)

var (
	// IdentifierRe matches valid character and owner IDs: ^[a-z0-9][a-z0-9_-]{0,63}$
	IdentifierRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// EnvNameRe matches valid environment variable names: ^[A-Za-z_][A-Za-z0-9_]*$
	EnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// CharacterSettings defines per-character asset and rhythm configuration.
type CharacterSettings struct {
	AssetsDir            string `json:"assets_dir"`
	ManifestPath         string `json:"manifest_path,omitempty"`
	Timezone             string `json:"timezone"`
	CooldownMinutes      int    `json:"cooldown_minutes"`
	TryOnMinutes         int    `json:"try_on_minutes"`
	TryOnLimit           int    `json:"try_on_limit"`
	PhotoWindowMinutes   int    `json:"photo_window_minutes"`
	PhotoLimit           int    `json:"photo_limit"`
	OnboardingPhotoLimit int    `json:"onboarding_photo_limit"`
}

// OwnerSettings defines bearer token environment variable and character grants for an owner.
type OwnerSettings struct {
	TokenEnv          string   `json:"token_env"`
	CharacterIDs      []string `json:"character_ids"`
	TrustedLocalPaths bool     `json:"trusted_local_paths"`
	charSet           map[string]struct{}
}

// V2HostSettings defines the trusted credential for one host adapter instance.
// The host token is issued by the local deployer via a dedicated environment
// variable and must differ from every owner token and every other host token.
// The stable external account subject is supplied through subject_env so the
// host instance and account identity remain distinct; only its digest is ever
// persisted.
type V2HostSettings struct {
	HostID     string
	TokenEnv   string
	SubjectEnv string
}

// V2ManagerSettings defines an explicit V2 space management credential.
// V1 owner credentials are deliberately not accepted as V2 managers unless a
// dedicated v2_managers entry authorizes a token for a concrete space_id.
// TokenFile is the local-only credential file the Core reads itself when the
// token environment variable is not set, so the Core management auth assembly
// does not depend on the DSH plugin injecting a bearer token.
type V2ManagerSettings struct {
	ManagerID string
	TokenEnv  string
	SpaceID   string
	TokenFile string
}

// HasToken reports whether token matches any configured owner credential.
func (a *OwnerAuth) HasToken(token string) bool {
	if token == "" {
		return false
	}
	supplied := []byte(token)
	found := 0
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			found = 1
		}
	}
	return found == 1
}

// HasCharacter returns true if the owner is granted access to characterID.
func (o OwnerSettings) HasCharacter(characterID string) bool {
	_, ok := o.charSet[characterID]
	return ok
}

// SortedCharacterIDs returns the owner's granted character IDs in sorted order.
func (o OwnerSettings) SortedCharacterIDs() []string {
	out := make([]string, 0, len(o.charSet))
	for cid := range o.charSet {
		out = append(out, cid)
	}
	sort.Strings(out)
	return out
}

// V2GenerationChannelSettings defines one outbound image-generation channel
// profile used by the V2 generation engine. Secrets live only in the named
// environment variable; the database stores just the controlled profile ref.
type V2GenerationChannelSettings struct {
	ProviderRef    string
	BaseURL        string
	Model          string
	APIKeyEnv      string
	UnitPriceUnits int64 // estimated units charged per image; 0 = unknown
	TimeoutSeconds int
}

// ServiceConfig is the validated runtime configuration for Core HTTP Service.
type ServiceConfig struct {
	DataDir            string
	Characters         map[string]CharacterSettings
	CharacterOrder     []string
	Owners             map[string]OwnerSettings
	V2Hosts            map[string]V2HostSettings
	V2Managers         map[string]V2ManagerSettings
	V2Generation       map[string]V2GenerationChannelSettings
	MediaSigningKeyEnv string
	MediaURLTTLSeconds int
}

type rawCharacterSettings struct {
	AssetsDir            string  `json:"assets_dir"`
	ManifestPath         *string `json:"manifest_path"`
	Timezone             *string `json:"timezone"`
	CooldownMinutes      *int    `json:"cooldown_minutes"`
	TryOnMinutes         *int    `json:"try_on_minutes"`
	TryOnLimit           *int    `json:"try_on_limit"`
	PhotoWindowMinutes   *int    `json:"photo_window_minutes"`
	PhotoLimit           *int    `json:"photo_limit"`
	OnboardingPhotoLimit *int    `json:"onboarding_photo_limit"`
}

type rawOwnerSettings struct {
	TokenEnv          string   `json:"token_env"`
	CharacterIDs      []string `json:"character_ids"`
	TrustedLocalPaths *bool    `json:"trusted_local_paths"`
}

type rawV2HostSettings struct {
	TokenEnv   string  `json:"token_env"`
	SubjectEnv *string `json:"subject_env"`
}

type rawV2ManagerSettings struct {
	TokenEnv       string `json:"token_env"`
	SpaceID        string `json:"space_id"`
	CredentialFile string `json:"credential_file,omitempty"`
}

type rawV2GenerationChannel struct {
	BaseURL        string `json:"base_url"`
	Model          string `json:"model"`
	APIKeyEnv      string `json:"api_key_env"`
	UnitPriceUnits *int64 `json:"unit_price_units"`
	TimeoutSeconds *int   `json:"timeout_seconds"`
}

type rawServiceSettings struct {
	DataDir            string                            `json:"data_dir"`
	MediaSigningKeyEnv *string                           `json:"media_signing_key_env"`
	MediaURLTTLSeconds *int                              `json:"media_url_ttl_seconds"`
	Characters         map[string]rawCharacterSettings   `json:"characters"`
	Owners             map[string]rawOwnerSettings       `json:"owners"`
	V2Hosts            map[string]rawV2HostSettings      `json:"v2_hosts"`
	V2Managers         map[string]rawV2ManagerSettings   `json:"v2_managers"`
	V2Generation       map[string]rawV2GenerationChannel `json:"v2_generation,omitempty"`
}

// Load reads and strictly validates a Core service JSON config file.
func Load(path string) (*ServiceConfig, error) {
	absConfigPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(absConfigPath); err == nil {
		absConfigPath = resolved
	}
	rawBytes, err := os.ReadFile(absConfigPath)
	if err != nil {
		return nil, err
	}
	// Strip UTF-8 BOM if present.
	rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})

	var raw rawServiceSettings
	dec := json.NewDecoder(bytes.NewReader(rawBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("invalid config json: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err == nil {
		return nil, errors.New("invalid config json: trailing data")
	}

	if envDataDir := strings.TrimSpace(os.Getenv("TOKILIFE_DATA_DIR")); envDataDir != "" {
		raw.DataDir = envDataDir
	}
	if strings.TrimSpace(raw.DataDir) == "" {
		return nil, errors.New("data_dir is required")
	}

	configDir := filepath.Dir(absConfigPath)
	dataDir := resolveRelative(configDir, raw.DataDir)
	if resolved, err := filepath.EvalSymlinks(dataDir); err == nil {
		dataDir = resolved
	}
	dataDir = filepath.Clean(dataDir)

	signingKeyEnv := "FEIYU_CORE_MEDIA_SIGNING_KEY"
	if raw.MediaSigningKeyEnv != nil {
		signingKeyEnv = *raw.MediaSigningKeyEnv
	}
	if envOverride := strings.TrimSpace(os.Getenv("TOKILIFE_MEDIA_SIGNING_KEY_ENV")); envOverride != "" {
		signingKeyEnv = envOverride
	}
	if !EnvNameRe.MatchString(signingKeyEnv) {
		return nil, fmt.Errorf("invalid media_signing_key_env: %q", signingKeyEnv)
	}

	ttl := 120
	if raw.MediaURLTTLSeconds != nil {
		ttl = *raw.MediaURLTTLSeconds
	}
	if envTTL := strings.TrimSpace(os.Getenv("TOKILIFE_MEDIA_URL_TTL_SECONDS")); envTTL != "" {
		if parsed, err := strconv.Atoi(envTTL); err == nil {
			ttl = parsed
		}
	}
	if ttl < 1 || ttl > 600 {
		return nil, fmt.Errorf("media_url_ttl_seconds must be between 1 and 600, got %d", ttl)
	}

	if len(raw.Characters) == 0 {
		return nil, errors.New("characters must not be empty")
	}
	if len(raw.Owners) == 0 {
		return nil, errors.New("owners must not be empty")
	}

	characters := make(map[string]CharacterSettings, len(raw.Characters))
	charOrder := make([]string, 0, len(raw.Characters))
	for cid, rc := range raw.Characters {
		if !IdentifierRe.MatchString(cid) {
			return nil, fmt.Errorf("invalid character_id: %q", cid)
		}
		if strings.TrimSpace(rc.AssetsDir) == "" {
			return nil, fmt.Errorf("%s: assets_dir is required", cid)
		}
		assetsDir := resolveRelative(configDir, rc.AssetsDir)
		info, err := os.Stat(assetsDir)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("%s: assets_dir must be an existing directory: %s", cid, assetsDir)
		}
		if resolved, err := filepath.EvalSymlinks(assetsDir); err == nil {
			assetsDir = resolved
		}
		assetsDir = filepath.Clean(assetsDir)
		if media.PathsOverlap(assetsDir, dataDir) {
			return nil, fmt.Errorf("%s: assets_dir must be a directory disjoint from data_dir", cid)
		}

		tz := "Asia/Shanghai"
		if rc.Timezone != nil {
			tz = *rc.Timezone
		}
		if _, err := time.LoadLocation(tz); err != nil {
			return nil, fmt.Errorf("%s: invalid timezone %q: %w", cid, tz, err)
		}

		cooldown := 20
		if rc.CooldownMinutes != nil {
			cooldown = *rc.CooldownMinutes
		}
		tryOnMin := 120
		if rc.TryOnMinutes != nil {
			tryOnMin = *rc.TryOnMinutes
		}
		tryOnLimit := 3
		if rc.TryOnLimit != nil {
			tryOnLimit = *rc.TryOnLimit
		}
		photoWindow := 35
		if rc.PhotoWindowMinutes != nil {
			photoWindow = *rc.PhotoWindowMinutes
		}
		photoLimit := 2
		if rc.PhotoLimit != nil {
			photoLimit = *rc.PhotoLimit
		}
		onboardingLimit := 0
		if rc.OnboardingPhotoLimit != nil {
			onboardingLimit = *rc.OnboardingPhotoLimit
		}

		if cooldown < 0 || tryOnMin < 1 || tryOnLimit < 1 || photoWindow < 1 || photoLimit < 1 || onboardingLimit < 0 {
			return nil, fmt.Errorf("%s: invalid numeric bounds", cid)
		}

		manifestPath := ""
		if rc.ManifestPath != nil && strings.TrimSpace(*rc.ManifestPath) != "" {
			manifestPath = filepath.Clean(resolveRelative(configDir, *rc.ManifestPath))
		}

		characters[cid] = CharacterSettings{
			AssetsDir:            assetsDir,
			ManifestPath:         manifestPath,
			Timezone:             tz,
			CooldownMinutes:      cooldown,
			TryOnMinutes:         tryOnMin,
			TryOnLimit:           tryOnLimit,
			PhotoWindowMinutes:   photoWindow,
			PhotoLimit:           photoLimit,
			OnboardingPhotoLimit: onboardingLimit,
		}
		charOrder = append(charOrder, cid)
	}
	sort.Strings(charOrder)

	owners := make(map[string]OwnerSettings, len(raw.Owners))
	for oid, ro := range raw.Owners {
		if !IdentifierRe.MatchString(oid) {
			return nil, fmt.Errorf("invalid owner_id: %q", oid)
		}
		if !EnvNameRe.MatchString(ro.TokenEnv) {
			return nil, fmt.Errorf("%s: invalid token_env %q", oid, ro.TokenEnv)
		}
		if len(ro.CharacterIDs) == 0 {
			return nil, fmt.Errorf("%s: character_ids must not be empty", oid)
		}
		cset := make(map[string]struct{}, len(ro.CharacterIDs))
		for _, cid := range ro.CharacterIDs {
			if !IdentifierRe.MatchString(cid) {
				return nil, fmt.Errorf("%s: invalid granted character_id %q", oid, cid)
			}
			if _, ok := characters[cid]; !ok {
				return nil, fmt.Errorf("%s: owner grants include unregistered characters", oid)
			}
			cset[cid] = struct{}{}
		}
		trusted := false
		if ro.TrustedLocalPaths != nil {
			trusted = *ro.TrustedLocalPaths
		}
		owners[oid] = OwnerSettings{
			TokenEnv:          ro.TokenEnv,
			CharacterIDs:      ro.CharacterIDs,
			TrustedLocalPaths: trusted,
			charSet:           cset,
		}
	}

	// V2 host adapter credentials (optional). Each host instance gets a
	// dedicated bearer token distinct from every owner token.
	v2Hosts := make(map[string]V2HostSettings, len(raw.V2Hosts))
	for hid, rh := range raw.V2Hosts {
		if !IdentifierRe.MatchString(hid) {
			return nil, fmt.Errorf("invalid v2 host_id: %q", hid)
		}
		if !EnvNameRe.MatchString(rh.TokenEnv) {
			return nil, fmt.Errorf("v2 host %s: invalid token_env %q", hid, rh.TokenEnv)
		}
		if rh.SubjectEnv == nil || strings.TrimSpace(*rh.SubjectEnv) == "" {
			return nil, fmt.Errorf("v2 host %s: subject_env is required", hid)
		}
		if !EnvNameRe.MatchString(*rh.SubjectEnv) {
			return nil, fmt.Errorf("v2 host %s: invalid subject_env %q", hid, *rh.SubjectEnv)
		}
		host := V2HostSettings{HostID: hid, TokenEnv: rh.TokenEnv}
		if rh.SubjectEnv != nil {
			host.SubjectEnv = *rh.SubjectEnv
		}
		v2Hosts[hid] = host
	}

	v2Managers := make(map[string]V2ManagerSettings, len(raw.V2Managers))
	for mid, rm := range raw.V2Managers {
		if !IdentifierRe.MatchString(mid) {
			return nil, fmt.Errorf("invalid v2 manager_id: %q", mid)
		}
		if !EnvNameRe.MatchString(rm.TokenEnv) {
			return nil, fmt.Errorf("v2 manager %s: invalid token_env %q", mid, rm.TokenEnv)
		}
		if !IdentifierRe.MatchString(rm.SpaceID) {
			return nil, fmt.Errorf("v2 manager %s: invalid space_id %q", mid, rm.SpaceID)
		}
		tokenFile := filepath.Join(configDir, "v2_manager.local.json")
		if strings.TrimSpace(rm.CredentialFile) != "" {
			tokenFile = filepath.Clean(resolveRelative(configDir, strings.TrimSpace(rm.CredentialFile)))
		}
		v2Managers[mid] = V2ManagerSettings{ManagerID: mid, TokenEnv: rm.TokenEnv, SpaceID: rm.SpaceID, TokenFile: tokenFile}
	}

	v2Generation := make(map[string]V2GenerationChannelSettings, len(raw.V2Generation))
	for ref, rc := range raw.V2Generation {
		if !IdentifierRe.MatchString(ref) {
			return nil, fmt.Errorf("invalid v2_generation profile ref: %q", ref)
		}
		baseURL := strings.TrimSpace(rc.BaseURL)
		if baseURL == "" || (!strings.HasPrefix(baseURL, "https://") && !strings.HasPrefix(baseURL, "http://")) {
			return nil, fmt.Errorf("v2_generation %s: base_url must be an http(s) URL", ref)
		}
		if strings.TrimSpace(rc.Model) == "" {
			return nil, fmt.Errorf("v2_generation %s: model is required", ref)
		}
		if !EnvNameRe.MatchString(rc.APIKeyEnv) {
			return nil, fmt.Errorf("v2_generation %s: invalid api_key_env %q", ref, rc.APIKeyEnv)
		}
		timeout := 30
		if rc.TimeoutSeconds != nil {
			timeout = *rc.TimeoutSeconds
		}
		if timeout < 1 || timeout > 300 {
			return nil, fmt.Errorf("v2_generation %s: timeout_seconds must be between 1 and 300", ref)
		}
		var unitUnits int64
		if rc.UnitPriceUnits != nil {
			if *rc.UnitPriceUnits < 0 {
				return nil, fmt.Errorf("v2_generation %s: unit_price_units must not be negative", ref)
			}
			unitUnits = *rc.UnitPriceUnits
		}
		v2Generation[ref] = V2GenerationChannelSettings{
			ProviderRef:    ref,
			BaseURL:        strings.TrimRight(baseURL, "/"),
			Model:          NormalizeGenerationModel(rc.Model),
			APIKeyEnv:      rc.APIKeyEnv,
			UnitPriceUnits: unitUnits,
			TimeoutSeconds: timeout,
		}
	}

	return &ServiceConfig{
		DataDir:            dataDir,
		Characters:         characters,
		CharacterOrder:     charOrder,
		Owners:             owners,
		V2Hosts:            v2Hosts,
		V2Managers:         v2Managers,
		V2Generation:       v2Generation,
		MediaSigningKeyEnv: signingKeyEnv,
		MediaURLTTLSeconds: ttl,
	}, nil
}

// ManagedPath safely joins path components inside DataDir, rejecting symlinks and traversal.
func (c *ServiceConfig) ManagedPath(parts ...string) (string, error) {
	return media.UnlinkedPath(c.DataDir, parts...)
}

// DefaultCharacterID returns the first registered character ID in deterministic sorted order.
func (c *ServiceConfig) DefaultCharacterID() string {
	if len(c.CharacterOrder) > 0 {
		return c.CharacterOrder[0]
	}
	return "dafeyu"
}

func resolveRelative(baseDir, target string) string {
	if filepath.IsAbs(target) {
		return target
	}
	return filepath.Join(baseDir, target)
}

// OwnerAuth performs constant-time bearer token lookup for configured owners.
type OwnerAuth struct {
	entries []authEntry
}

type authEntry struct {
	token   []byte
	ownerID string
}

// NewOwnerAuth loads and validates bearer tokens from environment variables for all owners.
func NewOwnerAuth(owners map[string]OwnerSettings) (*OwnerAuth, error) {
	seen := make(map[string]struct{}, len(owners))
	entries := make([]authEntry, 0, len(owners))
	for ownerID, owner := range owners {
		token := os.Getenv(owner.TokenEnv)
		if !isVisibleASCII(token) {
			return nil, fmt.Errorf("%s: supply a nonempty visible ASCII bearer token", owner.TokenEnv)
		}
		if _, dup := seen[token]; dup {
			return nil, errors.New("owner credentials must be distinct")
		}
		seen[token] = struct{}{}
		entries = append(entries, authEntry{
			token:   []byte(token),
			ownerID: ownerID,
		})
	}
	return &OwnerAuth{entries: entries}, nil
}

// Lookup returns the owner_id matching token using constant-time comparison, or "".
func (a *OwnerAuth) Lookup(token string) string {
	if token == "" {
		return ""
	}
	supplied := []byte(token)
	matched := ""
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			matched = entry.ownerID
		}
	}
	return matched
}

func isVisibleASCII(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

// HostAuth performs constant-time bearer token lookup for configured host
// adapter instances. Lookup returns the host_id and the stable subject digest
// (sha256 over host_id and subject material). Only the digest is returned so
// plaintext account identifiers never leave the config layer.
type HostAuth struct {
	entries []hostAuthEntry
}

type hostAuthEntry struct {
	token         []byte
	hostID        string
	subjectDigest string
}

// SubjectDigest computes the stable digest identifying one host account.
func SubjectDigest(hostID, subject string) string {
	h := sha256.New()
	h.Write([]byte(hostID))
	h.Write([]byte{0x00})
	h.Write([]byte(subject))
	return hex.EncodeToString(h.Sum(nil))
}

// NewHostAuth loads and validates bearer tokens from environment variables for
// all configured host adapter instances.
func NewHostAuth(hosts map[string]V2HostSettings) (*HostAuth, error) {
	seen := make(map[string]struct{}, len(hosts))
	entries := make([]hostAuthEntry, 0, len(hosts))
	for _, host := range hosts {
		token := os.Getenv(host.TokenEnv)
		if !isVisibleASCII(token) {
			return nil, fmt.Errorf("v2 host %s: supply a nonempty visible ASCII bearer token in %s", host.HostID, host.TokenEnv)
		}
		if _, dup := seen[token]; dup {
			return nil, errors.New("v2 host credentials must be distinct")
		}
		seen[token] = struct{}{}
		if host.SubjectEnv == "" {
			return nil, fmt.Errorf("v2 host %s: subject_env is required", host.HostID)
		}
		subject := os.Getenv(host.SubjectEnv)
		if strings.TrimSpace(subject) == "" {
			return nil, fmt.Errorf("v2 host %s: %s must hold a nonempty account subject", host.HostID, host.SubjectEnv)
		}
		entries = append(entries, hostAuthEntry{
			token:         []byte(token),
			hostID:        host.HostID,
			subjectDigest: SubjectDigest(host.HostID, subject),
		})
	}
	return &HostAuth{entries: entries}, nil
}

// Lookup returns the host_id and subject digest matching token using
// constant-time comparison, or "" when no host credential matches.
func (a *HostAuth) Lookup(token string) (string, string) {
	if token == "" {
		return "", ""
	}
	supplied := []byte(token)
	matchedID := ""
	matchedDigest := ""
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			matchedID = entry.hostID
			matchedDigest = entry.subjectDigest
		}
	}
	return matchedID, matchedDigest
}

// HasToken reports whether token matches any configured host credential.
func (a *HostAuth) HasToken(token string) bool {
	if token == "" {
		return false
	}
	supplied := []byte(token)
	found := 0
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			found = 1
		}
	}
	return found == 1
}

// ManagerIdentity is the resolved explicit V2 space management credential.
type ManagerIdentity struct {
	ManagerID string
	SpaceID   string
}

// ManagerAuth performs constant-time bearer token lookup for explicitly
// configured V2 managers. V1 owner credentials are never placed here by
// default.
type ManagerAuth struct {
	entries []managerAuthEntry
}

type managerAuthEntry struct {
	token     []byte
	managerID string
	spaceID   string
}

// loadManagerTokenFile reads the locally restricted management credential file
// written by legacy-album manager-init. It only accepts a regular file whose
// identity (manager_id, space_id, token_env) exactly matches the configured
// v2_managers entry, and never echoes the token in errors.
func loadManagerTokenFile(file, managerID, spaceID, tokenEnv string) (string, bool, error) {
	info, err := os.Lstat(file)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("inspect credential file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("credential file must be a regular file")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", false, fmt.Errorf("read credential file: %w", err)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	var cred struct {
		ManagerID string `json:"manager_id"`
		SpaceID   string `json:"space_id"`
		TokenEnv  string `json:"token_env"`
		Token     string `json:"token"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cred); err != nil {
		return "", false, errors.New("credential file is not valid JSON")
	}
	if cred.ManagerID != managerID || cred.SpaceID != spaceID || cred.TokenEnv != tokenEnv {
		return "", false, errors.New("credential file identity does not match v2_managers entry")
	}
	if !isVisibleASCII(cred.Token) {
		return "", false, errors.New("credential file token is invalid")
	}
	return cred.Token, true, nil
}

// ResolveManagerToken returns the configured manager bearer from the token
// environment variable, or from the local credential file when the variable is
// unset. Errors never contain the token value.
func ResolveManagerToken(mgr V2ManagerSettings) (string, error) {
	token := os.Getenv(mgr.TokenEnv)
	if !isVisibleASCII(token) && mgr.TokenFile != "" {
		fileToken, ok, err := loadManagerTokenFile(mgr.TokenFile, mgr.ManagerID, mgr.SpaceID, mgr.TokenEnv)
		if err != nil {
			return "", err
		}
		if ok {
			token = fileToken
		}
	}
	if !isVisibleASCII(token) {
		return "", fmt.Errorf("supply a nonempty visible ASCII bearer token in %s", mgr.TokenEnv)
	}
	return token, nil
}

// NewManagerAuth loads and validates dedicated V2 management bearer tokens.
// The process environment named by token_env takes precedence; when unset, Core
// reads the configured local credential file itself instead of relying on an
// adapter to inject the management bearer.
func NewManagerAuth(managers map[string]V2ManagerSettings) (*ManagerAuth, error) {
	seen := make(map[string]struct{}, len(managers))
	entries := make([]managerAuthEntry, 0, len(managers))
	for _, mgr := range managers {
		token, err := ResolveManagerToken(mgr)
		if err != nil {
			return nil, fmt.Errorf("v2 manager %s: %w", mgr.ManagerID, err)
		}
		if _, dup := seen[token]; dup {
			return nil, errors.New("v2 manager credentials must be distinct")
		}
		seen[token] = struct{}{}
		entries = append(entries, managerAuthEntry{
			token:     []byte(token),
			managerID: mgr.ManagerID,
			spaceID:   mgr.SpaceID,
		})
	}
	return &ManagerAuth{entries: entries}, nil
}

// Lookup returns the explicitly authorized V2 manager identity for token.
func (a *ManagerAuth) Lookup(token string) (ManagerIdentity, bool) {
	if token == "" {
		return ManagerIdentity{}, false
	}
	supplied := []byte(token)
	var matched ManagerIdentity
	found := false
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			matched = ManagerIdentity{ManagerID: entry.managerID, SpaceID: entry.spaceID}
			found = true
		}
	}
	return matched, found
}

// HasToken reports whether token matches any configured V2 manager credential.
func (a *ManagerAuth) HasToken(token string) bool {
	if token == "" {
		return false
	}
	supplied := []byte(token)
	found := 0
	for _, entry := range a.entries {
		if subtle.ConstantTimeCompare(supplied, entry.token) == 1 {
			found = 1
		}
	}
	return found == 1
}

// HasConfiguredSpace reports whether any explicit V2 manager is configured for
// the given space_id.
func (a *ManagerAuth) HasConfiguredSpace(spaceID string) bool {
	for _, entry := range a.entries {
		if entry.spaceID == spaceID {
			return true
		}
	}
	return false
}
