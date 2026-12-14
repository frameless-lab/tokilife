// Package config loads and validates Core service configuration, owner authentication, and local Studio settings.
package config

import (
	"bytes"
	"crypto/subtle"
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

// ServiceConfig is the validated runtime configuration for Core HTTP Service.
type ServiceConfig struct {
	DataDir            string
	Characters         map[string]CharacterSettings
	CharacterOrder     []string
	Owners             map[string]OwnerSettings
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

type rawServiceSettings struct {
	DataDir            string                          `json:"data_dir"`
	MediaSigningKeyEnv *string                         `json:"media_signing_key_env"`
	MediaURLTTLSeconds *int                            `json:"media_url_ttl_seconds"`
	Characters         map[string]rawCharacterSettings `json:"characters"`
	Owners             map[string]rawOwnerSettings     `json:"owners"`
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

	return &ServiceConfig{
		DataDir:            dataDir,
		Characters:         characters,
		CharacterOrder:     charOrder,
		Owners:             owners,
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
