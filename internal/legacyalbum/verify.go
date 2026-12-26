package legacyalbum

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
)

// VerifyResult is the evidence that the stored album and files match the plan.
type VerifyResult struct {
	OK               bool           `json:"ok"`
	CharacterID      string         `json:"character_id,omitempty"`
	AlbumID          string         `json:"album_id,omitempty"`
	ReadyItems       int            `json:"ready_items"`
	VerifiedItems    int            `json:"verified_items"`
	UniqueVersions   int            `json:"unique_versions"`
	Daily            int            `json:"daily"`
	TryOn            int            `json:"try_on"`
	Pending          int            `json:"pending"`
	Excluded         int            `json:"excluded"`
	Rejected         int            `json:"rejected"`
	Conflicts        int            `json:"conflict"`
	SharingEnabled   bool           `json:"sharing_enabled"`
	GenerationActive bool           `json:"generation_active"`
	Bindings         int            `json:"bindings"`
	Issues           []string       `json:"issues,omitempty"`
	Items            []VerifiedItem `json:"items,omitempty"`
}

// VerifiedItem is per-item evidence for the acceptance record.
type VerifiedItem struct {
	ItemID        string `json:"item_id"`
	VersionID     string `json:"version_id"`
	SHA256        string `json:"sha256"`
	Purpose       string `json:"purpose"`
	VisualSummary string `json:"visual_summary"`
	FieldsOK      bool   `json:"fields_ok"`
	OriginalOK    bool   `json:"original_ok"`
	StoredOK      bool   `json:"stored_ok"`
}

func criteriaForItem(it ItemPlan) SearchCriteria {
	c := SearchCriteria{
		SceneTag:  it.SceneTag,
		Room:      it.Room,
		TimeSlot:  it.TimeSlot,
		OutfitID:  it.OutfitID,
		View:      it.View,
		MediaType: it.MediaType,
	}
	if len(it.Tags) > 0 {
		c.Tags = append([]string(nil), it.Tags...)
	}
	return c
}

// VerifyUpgrade checks the real Core database and stored media through admin
// read routes only (R01/R04/R09/R17) and re-hashes local originals.
func VerifyUpgrade(ctx context.Context, cfg *config.ServiceConfig, client *Client, plan *CharacterPlan, st *State) (*VerifyResult, error) {
	res := &VerifyResult{ReadyItems: len(plan.ReadyItems()), Daily: plan.DailyReady, TryOn: plan.TryOnReady,
		Pending: plan.Pending, Excluded: plan.Excluded, Rejected: plan.Rejected, Conflicts: plan.Conflict}
	switch {
	case !plan.ManifestReadable:
		res.Issues = append(res.Issues, "manifest_unreadable")
	case !plan.ManifestValid:
		res.Issues = append(res.Issues, "manifest_invalid")
	case plan.EntryCount == 0:
		res.Issues = append(res.Issues, "manifest_empty")
	}
	if st == nil || st.Target.CharacterID == "" || st.Target.AlbumID == "" {
		res.Issues = append(res.Issues, "mapping_missing")
		res.OK = false
		return res, nil
	}
	res.CharacterID = st.Target.CharacterID
	res.AlbumID = st.Target.AlbumID
	albumID := st.Target.AlbumID

	me, err := client.GetMe(ctx)
	if err != nil {
		return nil, err
	}
	var char *V2Character
	for i := range me.Characters {
		if me.Characters[i].CharacterID == st.Target.CharacterID {
			char = &me.Characters[i]
			break
		}
	}
	if char == nil {
		res.Issues = append(res.Issues, "target_character_missing")
	} else if char.AlbumID == nil || *char.AlbumID != albumID {
		res.Issues = append(res.Issues, "target_album_mismatch")
	}
	res.Bindings = len(me.Bindings)
	for _, b := range me.Bindings {
		for _, g := range b.Grants {
			if g.AlbumID == albumID && g.RevokedAt == "" {
				res.Issues = append(res.Issues, "unexpected_grant:"+b.BindingID)
			}
		}
	}

	info, err := client.GetAlbum(ctx, st.Target.CharacterID, "")
	if err != nil {
		if apiErr, ok := err.(*APIError); ok && apiErr.Status == 404 {
			res.Issues = append(res.Issues, "album_not_readable")
			res.OK = false
			return res, nil
		}
		return nil, err
	}
	res.SharingEnabled = info.Configured.Sharing.Enabled
	res.GenerationActive = info.Configured.Generation.AgentEnabled
	expectedTZ := "Asia/Shanghai"
	if cs, ok := cfg.Characters[plan.SourceCharacter]; ok && cs.Timezone != "" {
		expectedTZ = cs.Timezone
	}
	if info.CharacterID != st.Target.CharacterID {
		res.Issues = append(res.Issues, "album_character_mismatch")
	}
	if info.AlbumID != albumID {
		res.Issues = append(res.Issues, "album_id_mismatch")
	}
	if info.Mode != "standalone" {
		res.Issues = append(res.Issues, "album_mode_not_standalone:"+info.Mode)
	}
	if info.Timezone != expectedTZ {
		res.Issues = append(res.Issues, "album_timezone_mismatch")
	}
	if info.Configured.Sharing.Enabled {
		res.Issues = append(res.Issues, "sharing_enabled")
	}
	if info.Configured.Generation.AgentEnabled {
		res.Issues = append(res.Issues, "generation_enabled")
	}

	// Day usage check: imports must not create deliveries or generations.
	if loc, lerr := time.LoadLocation(info.Timezone); lerr == nil {
		dayInfo, derr := client.GetAlbum(ctx, st.Target.CharacterID, time.Now().In(loc).Format("2006-01-02"))
		if derr != nil {
			res.Issues = append(res.Issues, "usage_view_unavailable")
		} else if dayInfo.Usage == nil {
			res.Issues = append(res.Issues, "usage_missing")
		} else {
			if dayInfo.Usage.GenerationCount != 0 || dayInfo.Usage.EstimatedUnits != 0 {
				res.Issues = append(res.Issues, fmt.Sprintf("generation_usage=%d/%d", dayInfo.Usage.GenerationCount, dayInfo.Usage.EstimatedUnits))
			}
			for _, kind := range []string{"daily", "try_on"} {
				w, ok := dayInfo.Usage.ShareWindows[kind]
				if !ok {
					res.Issues = append(res.Issues, "share_window_missing:"+kind)
					continue
				}
				if w.Used != 0 || w.ActiveReservations != 0 || w.EffectiveDeliveries != 0 {
					res.Issues = append(res.Issues, fmt.Sprintf("share_usage:%s=%d/%d/%d", kind, w.Used, w.ActiveReservations, w.EffectiveDeliveries))
				}
			}
		}
	}

	// Build expected unique versions from ready items and local state.
	ready := plan.ReadyItems()
	expected := make(map[string]ItemPlan)
	for _, it := range ready {
		rec, ok := st.Items[it.ItemID]
		if !ok || rec.VersionID == "" {
			res.Issues = append(res.Issues, "missing_import_record:"+it.ItemID)
			continue
		}
		if rec.SHA256 != it.SHA256 {
			res.Issues = append(res.Issues, "recorded_sha_mismatch:"+it.ItemID)
			continue
		}
		if prev, dup := expected[rec.VersionID]; dup {
			if prev.VisualSummary != it.VisualSummary || prev.Purpose != it.Purpose {
				res.Issues = append(res.Issues, "reused_version_metadata_mismatch:"+it.ItemID)
			}
			continue
		}
		expected[rec.VersionID] = it
	}
	res.UniqueVersions = len(expected)

	// Browse all current formal photos per purpose and compare the exact set.
	seen := make(map[string]SearchItem)
	for _, purpose := range []string{PurposeDaily, PurposeTryOn} {
		cursor := ""
		for page := 0; page < 100; page++ {
			resp, serr := client.Search(ctx, albumID, SearchRequest{Purpose: purpose, History: "any", Limit: 10, Cursor: cursor})
			if serr != nil {
				return nil, serr
			}
			for _, item := range resp.Items {
				if item.Availability != "current" {
					res.Issues = append(res.Issues, "non_current_asset:"+item.VersionID)
				}
				if item.Revision != 1 {
					res.Issues = append(res.Issues, fmt.Sprintf("unexpected_revision:%s=%d", item.VersionID, item.Revision))
				}
				if item.History != "unshared" {
					res.Issues = append(res.Issues, "asset_history_not_unshared:"+item.VersionID)
				}
				exp, ok := expected[item.VersionID]
				if !ok {
					res.Issues = append(res.Issues, "unexpected_asset:"+item.VersionID)
				} else {
					if exp.Purpose != purpose {
						res.Issues = append(res.Issues, "asset_purpose_mismatch:"+exp.ItemID)
					}
					if item.VisualSummary != exp.VisualSummary {
						res.Issues = append(res.Issues, "summary_mismatch:"+exp.ItemID)
					}
				}
				if _, dup := seen[item.VersionID]; dup {
					res.Issues = append(res.Issues, "duplicate_visible_version:"+item.VersionID)
				}
				seen[item.VersionID] = item
			}
			if resp.NextCursor == "" {
				break
			}
			cursor = resp.NextCursor
		}
	}
	versionIDs := make([]string, 0, len(expected))
	for vid := range expected {
		versionIDs = append(versionIDs, vid)
		if _, ok := seen[vid]; !ok {
			res.Issues = append(res.Issues, "missing_asset:"+expected[vid].ItemID)
		}
	}
	sort.Strings(versionIDs)

	// Per-item field and media verification.
	itemVerified := map[string]bool{}
	itemChecks := map[string]*VerifiedItem{}
	for _, it := range ready {
		if rec, ok := st.Items[it.ItemID]; ok && rec.VersionID != "" {
			itemChecks[it.ItemID] = &VerifiedItem{ItemID: it.ItemID, VersionID: rec.VersionID, SHA256: it.SHA256, Purpose: it.Purpose, VisualSummary: it.VisualSummary}
		}
	}
	for _, it := range ready {
		rec, ok := st.Items[it.ItemID]
		if !ok || rec.VersionID == "" {
			continue
		}
		if _, present := seen[rec.VersionID]; !present {
			continue
		}
		if rec.SHA256 != it.SHA256 {
			continue
		}
		if !verifyItemFields(ctx, client, albumID, it, rec.VersionID) {
			res.Issues = append(res.Issues, "fields_mismatch:"+it.ItemID)
			continue
		}
		if c := itemChecks[it.ItemID]; c != nil {
			c.FieldsOK = true
		}
		// Re-hash the original file to prove it was not modified or re-encoded.
		data, rerr := os.ReadFile(it.AbsPath)
		if rerr != nil {
			res.Issues = append(res.Issues, "original_unreadable:"+it.ItemID)
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != it.SHA256 {
			res.Issues = append(res.Issues, "original_changed:"+it.ItemID)
			continue
		}
		if c := itemChecks[it.ItemID]; c != nil {
			c.OriginalOK = true
		}
		itemVerified[it.ItemID] = true
	}
	res.VerifiedItems = len(itemVerified)

	// R17 preview bytes must match the original SHA-256 for every version.
	mediaOK := map[string]bool{}
	for _, vid := range versionIDs {
		it := expected[vid]
		headerSha, body, merr := client.PreviewMedia(ctx, albumID, vid)
		if merr != nil {
			res.Issues = append(res.Issues, "media_unavailable:"+it.ItemID)
			continue
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != it.SHA256 || headerSha != it.SHA256 {
			res.Issues = append(res.Issues, "stored_media_sha_mismatch:"+it.ItemID)
			continue
		}
		if it.Size > 0 && int64(len(body)) != it.Size {
			res.Issues = append(res.Issues, "stored_media_size_mismatch:"+it.ItemID)
			continue
		}
		mediaOK[vid] = true
		if c := itemChecks[it.ItemID]; c != nil {
			c.StoredOK = true
		}
	}
	if len(mediaOK) != len(versionIDs) {
		res.Issues = append(res.Issues, "media_verification_incomplete")
	}

	if res.Pending > 0 || res.Rejected > 0 || res.Conflicts > 0 {
		res.Issues = append(res.Issues, fmt.Sprintf("plan_incomplete:pending=%d rejected=%d conflict=%d", res.Pending, res.Rejected, res.Conflicts))
	}
	for _, it := range plan.Items {
		if it.Status == StatusPending {
			res.Issues = append(res.Issues, "pending_item:"+it.ItemID+":"+it.Reason)
		}
	}
	itemIDs := make([]string, 0, len(itemChecks))
	for id := range itemChecks {
		itemIDs = append(itemIDs, id)
	}
	sort.Strings(itemIDs)
	for _, id := range itemIDs {
		res.Items = append(res.Items, *itemChecks[id])
	}
	res.Issues = uniqueSorted(res.Issues)
	res.OK = len(res.Issues) == 0 && res.VerifiedItems == res.ReadyItems && len(mediaOK) == len(versionIDs)
	return res, nil
}

func verifyItemFields(ctx context.Context, client *Client, albumID string, it ItemPlan, versionID string) bool {
	criteria := criteriaForItem(it)
	cursor := ""
	for page := 0; page < 20; page++ {
		resp, err := client.Search(ctx, albumID, SearchRequest{
			Must: &criteria, Purpose: it.Purpose, History: "any", Limit: 10, Cursor: cursor,
		})
		if err != nil {
			return false
		}
		for _, item := range resp.Items {
			if item.VersionID == versionID {
				return true
			}
		}
		if resp.NextCursor == "" {
			return false
		}
		cursor = resp.NextCursor
	}
	return false
}

func uniqueSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	sort.Strings(in)
	out := in[:1]
	for _, s := range in[1:] {
		if s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

func formatIssues(issues []string) string {
	if len(issues) == 0 {
		return ""
	}
	if len(issues) > 8 {
		return strings.Join(issues[:8], "; ") + fmt.Sprintf(" (+%d more)", len(issues)-8)
	}
	return strings.Join(issues, "; ")
}
