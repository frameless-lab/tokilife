package legacyalbum

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
)

// TargetReport is the read-only view of the V2 target and mapping risks.
type TargetReport struct {
	ManagerConfigured  bool          `json:"manager_configured"`
	ManagerID          string        `json:"manager_id,omitempty"`
	SpaceID            string        `json:"space_id,omitempty"`
	ManagerFile        string        `json:"manager_file,omitempty"`
	CoreHealth         string        `json:"core_health"`
	ManagerAuth        string        `json:"manager_auth"`
	Action             string        `json:"action"`
	CharacterID        string        `json:"character_id,omitempty"`
	AlbumID            string        `json:"album_id,omitempty"`
	DisplayName        string        `json:"display_name,omitempty"`
	AlbumName          string        `json:"album_name,omitempty"`
	Mode               string        `json:"mode,omitempty"`
	Timezone           string        `json:"timezone,omitempty"`
	ExistingCharacters int           `json:"existing_characters"`
	Blockers           []string      `json:"blockers,omitempty"`
	Characters         []V2Character `json:"characters,omitempty"`
}

func credentialPathFor(flagValue, configPath string) string {
	if strings.TrimSpace(flagValue) != "" {
		return flagValue
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		abs = configPath
	}
	return filepath.Join(filepath.Dir(abs), managerFileName)
}

func managerConfigEntries(cfg *config.ServiceConfig) []string {
	out := make([]string, 0, len(cfg.V2Managers))
	for id := range cfg.V2Managers {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func identityMatchesConfig(cfg *config.ServiceConfig, id ManagerIdentity) bool {
	entry, ok := cfg.V2Managers[id.ManagerID]
	if !ok {
		return false
	}
	return entry.TokenEnv == id.TokenEnv && entry.SpaceID == id.SpaceID
}

func loadManagerState(cfg *config.ServiceConfig, credPath string) (id ManagerIdentity, present bool, configured bool, err error) {
	raw, rerr := os.ReadFile(credPath)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return ManagerIdentity{}, false, false, nil
		}
		return ManagerIdentity{}, false, false, fmt.Errorf("manager credential file unavailable: %w", rerr)
	}
	id, perr := parseManagerIdentity(raw)
	if perr != nil {
		return ManagerIdentity{}, true, false, perr
	}
	return id, true, identityMatchesConfig(cfg, id), nil
}

func requireManager(cfg *config.ServiceConfig, credPath string) (ManagerIdentity, error) {
	if len(cfg.V2Managers) == 0 {
		return ManagerIdentity{}, errors.New("manager_not_configured: run `legacy-album manager-init` and restart Core first")
	}
	id, present, configured, err := loadManagerState(cfg, credPath)
	if err != nil {
		return ManagerIdentity{}, fmt.Errorf("manager_not_configured: %w", err)
	}
	if !present {
		return ManagerIdentity{}, errors.New("manager_not_configured: local manager credential file is missing; run `legacy-album manager-init`")
	}
	if !configured {
		return ManagerIdentity{}, errors.New("manager_not_configured: manager credential file does not match v2_managers in config")
	}
	return id, nil
}

func findCharacter(chars []V2Character, id string) *V2Character {
	for i := range chars {
		if chars[i].CharacterID == id {
			return &chars[i]
		}
	}
	return nil
}

// explainedByOtherSources maps target character ids already recorded in other
// source characters' local state. Those characters are not "unknown ownership".
func explainedByOtherSources(cfg *config.ServiceConfig, currentSource string) map[string]string {
	out := map[string]string{}
	for _, ch := range cfg.CharacterOrder {
		if ch == currentSource {
			continue
		}
		if st, ok, err := LoadState(cfg, ch); err == nil && ok && st.Target.CharacterID != "" {
			out[st.Target.CharacterID] = ch
		}
	}
	return out
}

func unexplainedCharacters(chars []V2Character, explained map[string]string) []V2Character {
	var out []V2Character
	for _, ch := range chars {
		if _, ok := explained[ch.CharacterID]; ok {
			continue
		}
		out = append(out, ch)
	}
	return out
}

// targetDecision is the single target determination shared by preview and
// apply so both agree on blockers before any write.
type targetDecision struct {
	Action      string
	CharacterID string
	DisplayName string
	AlbumID     string
	Mapped      bool
	Blockers    []string
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// appendAlbumPolicyBlockers re-reads the current album policy and live grants
// for an album already owned by this upgrade. Sharing, generation or any active
// grant blocks appending; nothing is silently disabled or revoked.
func appendAlbumPolicyBlockers(ctx context.Context, client *Client, me *MeResponse, charID, albumID string) []string {
	var out []string
	info, err := client.GetAlbum(ctx, charID, "")
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == 404 {
			return []string{"album_not_readable"}
		}
		return []string{"album_policy_unreadable"}
	}
	if info.AlbumID != albumID || info.CharacterID != charID {
		out = append(out, "mapped_album_mismatch")
	}
	if info.Mode != "" && info.Mode != "standalone" {
		out = append(out, "album_mode_not_standalone:"+info.Mode)
	}
	if info.Configured.Sharing.Enabled {
		out = append(out, "sharing_enabled")
	}
	if info.Configured.Generation.AgentEnabled {
		out = append(out, "generation_enabled")
	}
	for _, b := range me.Bindings {
		for _, g := range b.Grants {
			if g.AlbumID == albumID && strings.TrimSpace(g.RevokedAt) == "" {
				out = append(out, "active_grant_exists:"+b.BindingID)
			}
		}
	}
	return uniqueSorted(out)
}

func decideTarget(ctx context.Context, cfg *config.ServiceConfig, client *Client, id ManagerIdentity, me *MeResponse, plan *CharacterPlan, st *State, mapChar string) targetDecision {
	mapChar = strings.TrimSpace(mapChar)
	dec := targetDecision{Action: "blocked", DisplayName: plan.DisplayName}
	if me.Identity.ManagerID != "" && me.Identity.ManagerID != id.ManagerID {
		dec.Blockers = append(dec.Blockers, "manager_identity_mismatch")
	}
	if len(me.Identity.SpaceIDs) > 0 && !containsString(me.Identity.SpaceIDs, id.SpaceID) {
		dec.Blockers = append(dec.Blockers, "manager_space_mismatch")
	}
	if len(dec.Blockers) > 0 {
		return dec
	}

	if st != nil && st.Target.CharacterID != "" {
		mappedID := st.Target.CharacterID
		dec.CharacterID = mappedID
		dec.Action = "resume_mapped_album"
		if mapChar != "" && mapChar != mappedID {
			dec.Blockers = append(dec.Blockers, "map_character_conflicts_with_mapping")
		}
		if st.Target.ManagerID != "" && st.Target.ManagerID != id.ManagerID {
			dec.Blockers = append(dec.Blockers, "mapped_manager_mismatch")
		}
		if st.Target.SpaceID != "" && st.Target.SpaceID != id.SpaceID {
			dec.Blockers = append(dec.Blockers, "mapped_space_mismatch")
		}
		ch := findCharacter(me.Characters, mappedID)
		if ch == nil {
			dec.Blockers = append(dec.Blockers, "mapped_character_missing")
			dec.Action = "blocked"
			return dec
		}
		if ch.SpaceID != "" && ch.SpaceID != id.SpaceID {
			dec.Blockers = append(dec.Blockers, "mapped_character_space_mismatch")
		}
		if ch.DisplayName != st.Target.DisplayName {
			dec.Blockers = append(dec.Blockers, "mapped_character_mismatch")
		}
		dec.DisplayName = ch.DisplayName
		if st.Target.AlbumID != "" {
			if ch.AlbumID == nil || *ch.AlbumID != st.Target.AlbumID {
				dec.Blockers = append(dec.Blockers, "mapped_album_mismatch")
				dec.Action = "blocked"
				return dec
			}
			dec.AlbumID = *ch.AlbumID
			dec.Blockers = append(dec.Blockers, appendAlbumPolicyBlockers(ctx, client, me, ch.CharacterID, dec.AlbumID)...)
			if len(dec.Blockers) > 0 {
				dec.Action = "blocked"
			}
			return dec
		}
		if ch.AlbumID != nil {
			dec.AlbumID = *ch.AlbumID
			dec.Action = "resume_album_receipt_check"
			dec.Blockers = append(dec.Blockers, appendAlbumPolicyBlockers(ctx, client, me, ch.CharacterID, dec.AlbumID)...)
		} else {
			dec.Action = "resume_create_album"
		}
		if len(dec.Blockers) > 0 {
			dec.Action = "blocked"
		}
		return dec
	}

	explained := explainedByOtherSources(cfg, plan.SourceCharacter)
	if mapChar != "" {
		if src, inUse := explained[mapChar]; inUse {
			dec.Blockers = append(dec.Blockers, "mapped_character_belongs_to_source:"+src)
			return dec
		}
		ch := findCharacter(me.Characters, mapChar)
		if ch == nil {
			dec.Blockers = append(dec.Blockers, "mapped_character_not_found")
			return dec
		}
		dec.CharacterID = ch.CharacterID
		dec.DisplayName = ch.DisplayName
		if ch.SpaceID != "" && ch.SpaceID != id.SpaceID {
			dec.Blockers = append(dec.Blockers, "mapped_character_space_mismatch")
			return dec
		}
		if ch.DisplayName != plan.DisplayName {
			dec.Blockers = append(dec.Blockers, "mapped_character_name_mismatch")
			return dec
		}
		if ch.AlbumID != nil {
			dec.Blockers = append(dec.Blockers, "existing_album_conflict")
			return dec
		}
		dec.Action = "adopt_character_and_create_album"
		dec.Mapped = true
		return dec
	}

	unexplained := unexplainedCharacters(me.Characters, explained)
	if len(unexplained) == 0 {
		dec.Action = "create_character_and_album"
		return dec
	}
	dec.Blockers = append(dec.Blockers, "existing_v2_characters_require_mapping")
	return dec
}

func inspectTarget(ctx context.Context, cfg *config.ServiceConfig, plan *CharacterPlan, st *State, credPath, baseURL, mapChar string) *TargetReport {
	rep := &TargetReport{
		ManagerFile: credPath,
		CoreHealth:  "unreachable",
		ManagerAuth: "unconfigured",
		Action:      "blocked",
		DisplayName: plan.DisplayName,
		AlbumName:   plan.DisplayName,
		Mode:        "standalone",
	}
	if cs, ok := cfg.Characters[plan.SourceCharacter]; ok && cs.Timezone != "" {
		rep.Timezone = cs.Timezone
	} else {
		rep.Timezone = "Asia/Shanghai"
	}
	if baseURL == "" {
		baseURL = "http://127.0.0.1:7866"
	}
	healthClient := NewClient(baseURL, "")
	rep.CoreHealth = healthClient.Reachable(ctx)
	id, _, configured, lerr := loadManagerState(cfg, credPath)
	rep.ManagerConfigured = configured && lerr == nil
	if lerr == nil && configured {
		rep.ManagerID, rep.SpaceID = id.ManagerID, id.SpaceID
	}
	if !rep.ManagerConfigured {
		rep.Blockers = append(rep.Blockers, "manager_not_configured")
		if lerr != nil {
			rep.Blockers = append(rep.Blockers, "manager_credential_invalid")
		}
		return rep
	}
	client := NewClient(baseURL, id.Token)
	me, err := client.GetMe(ctx)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 401 || apiErr.Status == 403) {
			rep.ManagerAuth = "unauthorized"
			rep.Blockers = append(rep.Blockers, "manager_unauthorized")
		} else {
			rep.ManagerAuth = "unreachable"
			rep.Blockers = append(rep.Blockers, "core_unreachable")
		}
		return rep
	}
	rep.ManagerAuth = "ok"
	rep.Characters = me.Characters
	rep.ExistingCharacters = len(me.Characters)

	dec := decideTarget(ctx, cfg, client, id, me, plan, st, mapChar)
	rep.Action = dec.Action
	if dec.CharacterID != "" {
		rep.CharacterID = dec.CharacterID
	}
	if dec.DisplayName != "" {
		rep.DisplayName = dec.DisplayName
	}
	if dec.AlbumID != "" {
		rep.AlbumID = dec.AlbumID
	}
	rep.Blockers = append(rep.Blockers, dec.Blockers...)
	return rep
}

// InspectTarget is the read-only exported wrapper around inspectTarget for
// management console previews. It performs no writes and preserves all CLI
// safety contracts.
func InspectTarget(ctx context.Context, cfg *config.ServiceConfig, plan *CharacterPlan, st *State, credPath, baseURL, mapChar string) *TargetReport {
	return inspectTarget(ctx, cfg, plan, st, credPath, baseURL, mapChar)
}
