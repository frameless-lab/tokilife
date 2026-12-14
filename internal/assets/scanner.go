package assets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
)

var nonAssetIDRe = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

// MakeAssetID derives a deterministic snake_case ID from a POSIX relative path.
func MakeAssetID(relPath string) string {
	noExt := relPath
	if idx := strings.LastIndex(relPath, "."); idx > 0 {
		noExt = relPath[:idx]
	}
	cleaned := strings.ToLower(strings.Trim(nonAssetIDRe.ReplaceAllString(noExt, "_"), "_"))
	if cleaned == "" {
		return "asset_item"
	}
	return cleaned
}

// MakeDefaultActivity generates a fallback activity description from path metadata.
func MakeDefaultActivity(room, timeSlot, outfit, stem string) string {
	readable := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(stem, "_", " "), "-", " "))
	return fmt.Sprintf("%s (%s, %s): %s", room, timeSlot, outfit, readable)
}

func loadExistingManifest(path string) (ManifestFile, map[string]ManifestEntry, map[string]bool) {
	var prev ManifestFile
	existingByRel := make(map[string]ManifestEntry)
	previewPaths := make(map[string]bool)

	raw, err := os.ReadFile(path)
	if err != nil {
		return prev, existingByRel, previewPaths
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if err := json.Unmarshal(raw, &prev); err != nil {
		return ManifestFile{}, existingByRel, previewPaths
	}
	for _, it := range prev.Items {
		rel := strings.TrimSpace(it.RelPath)
		if rel == "" {
			continue
		}
		existingByRel[rel] = it
		if it.Mode == "try_on" {
			previewPaths[rel] = true
		}
	}
	for _, it := range prev.TryOnItems {
		rel := strings.TrimSpace(it.RelPath)
		if rel == "" {
			continue
		}
		existingByRel[rel] = it
		previewPaths[rel] = true
	}
	return prev, existingByRel, previewPaths
}

// ScanDirectory scans assetsDir and atomically writes manifest.json to outPath,
// preserving all existing metadata and unknown custom fields.
func ScanDirectory(assetsDir, outPath string) (ManifestFile, error) {
	info, err := os.Stat(assetsDir)
	if err != nil || !info.IsDir() {
		return ManifestFile{}, fmt.Errorf("素材根目录不存在: %s", assetsDir)
	}

	prevManifest, existingByRel, previewPaths := loadExistingManifest(outPath)
	excluded := make(map[string]bool, len(prevManifest.ExcludedPaths))
	for _, p := range prevManifest.ExcludedPaths {
		excluded[p] = true
	}

	var files []string
	err = filepath.WalkDir(assetsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if _, ok := media.SupportedImageTypes[ext]; ok {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return ManifestFile{}, err
	}
	sort.Strings(files)

	items := make([]ManifestEntry, 0, len(files))
	for _, filePath := range files {
		relNative, err := filepath.Rel(assetsDir, filePath)
		if err != nil {
			continue
		}
		relPosix := filepath.ToSlash(relNative)
		if excluded[relPosix] {
			continue
		}
		parts := strings.Split(relPosix, "/")
		prev, hasPrev := existingByRel[relPosix]

		ext := strings.ToLower(filepath.Ext(filePath))
		mediaType := "image"
		if ext == ".gif" {
			mediaType = "gif"
		}
		stem := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))

		isTryOnDir := len(parts) >= 2 && strings.EqualFold(parts[0], "try_on")
		isTryOnItem := isTryOnDir || previewPaths[relPosix] || (hasPrev && prev.Mode == "try_on")
		if isTryOnItem {
			outfit := strings.TrimSpace(prev.Outfit)
			if outfit == "" {
				if isTryOnDir && len(parts) >= 3 {
					outfit = parts[1]
				} else {
					outfit = stem
				}
			}
			outfitLabel := strings.TrimSpace(prev.OutfitName)
			if outfitLabel == "" {
				outfitLabel = outfit
			}
			activity := strings.TrimSpace(prev.Activity)
			if activity == "" {
				activity = fmt.Sprintf("全身镜试穿展示，%s。", outfitLabel)
			}
			tags := cleanStrings(prev.Tags)
			if len(tags) == 0 {
				tags = []string{"mirror", "try_on"}
			}
			id := strings.TrimSpace(prev.ID)
			if id == "" {
				id = "try_on_" + MakeAssetID(stem)
			}
			room := strings.TrimSpace(prev.Room)
			if room == "" {
				room = "home"
			}
			sceneTag := strings.TrimSpace(prev.SceneTag)
			if sceneTag == "" {
				sceneTag = "mirror"
			}
			outfitType := strings.TrimSpace(prev.OutfitType)
			if outfitType == "" {
				outfitType = "try_on_only"
			}
			timeSlot := NormalizeTimeSlot(prev.TimeSlot)
			if strings.TrimSpace(prev.TimeSlot) == "" {
				timeSlot = "day"
			}

			merged := prev // Preserves Extra, Occasion, OwnerID, Source, Aliases, OutfitName, CharacterID, etc.
			merged.ID = id
			merged.RelPath = relPosix
			merged.MediaType = mediaType
			merged.Room = room
			merged.TimeSlot = timeSlot
			merged.Outfit = outfit
			merged.SceneTag = sceneTag
			merged.Activity = activity
			merged.Tags = tags
			merged.Guests = cleanStrings(prev.Guests)
			merged.EventTag = strings.TrimSpace(prev.EventTag)
			merged.Keywords = cleanStrings(prev.Keywords)
			merged.Mode = "try_on"
			merged.OutfitType = outfitType
			items = append(items, merged)
			continue
		}

		if len(parts) < 4 {
			continue
		}

		room := parts[0]
		timeSlot := NormalizeTimeSlot(parts[1])
		detectedEventTag := ""
		var outfit string
		if parts[2] == "_events" && len(parts) >= 5 {
			detectedEventTag = strings.TrimSpace(parts[3])
			if len(parts) >= 6 {
				outfit = parts[4]
			} else if strings.TrimSpace(prev.Outfit) != "" {
				outfit = strings.TrimSpace(prev.Outfit)
			} else {
				outfit = "event_default"
			}
		} else {
			outfit = parts[2]
		}

		activity := strings.TrimSpace(prev.Activity)
		if activity == "" {
			activity = MakeDefaultActivity(room, timeSlot, outfit, stem)
		}
		tags := cleanStrings(prev.Tags)
		if len(tags) == 0 {
			tags = []string{room, timeSlot, outfit, mediaType}
		}
		sceneTag := strings.TrimSpace(prev.SceneTag)
		if sceneTag == "" {
			inferArgs := make([]string, 0, 2+len(tags))
			inferArgs = append(inferArgs, relPosix, activity)
			inferArgs = append(inferArgs, tags...)
			sceneTag = taxonomy.InferSceneTag("default", inferArgs...)
		}
		eventTag := detectedEventTag
		if eventTag == "" {
			eventTag = strings.TrimSpace(prev.EventTag)
		}
		id := strings.TrimSpace(prev.ID)
		if id == "" {
			id = MakeAssetID(relPosix)
		}

		merged := prev // Non-destructive merge preserving all custom & Extra fields.
		merged.ID = id
		merged.RelPath = relPosix
		merged.MediaType = mediaType
		merged.Room = room
		merged.TimeSlot = timeSlot
		merged.Outfit = outfit
		merged.SceneTag = sceneTag
		merged.Activity = activity
		merged.Tags = tags
		merged.Guests = cleanStrings(prev.Guests)
		merged.EventTag = eventTag
		merged.Keywords = cleanStrings(prev.Keywords)
		items = append(items, merged)
	}

	var excludedSorted []string
	if len(excluded) > 0 {
		for p := range excluded {
			excludedSorted = append(excludedSorted, p)
		}
		sort.Strings(excludedSorted)
	}

	payload := ManifestFile{
		Version:       "1.0",
		GeneratedAt:   time.Now().Format(time.RFC3339),
		ExcludedPaths: excludedSorted,
		Items:         items,
		Extra:         prevManifest.Extra,
	}
	if err := WriteManifestAtomic(outPath, payload); err != nil {
		return ManifestFile{}, err
	}
	return payload, nil
}

// ScanCharacter scans a configured character's original or generated media into the managed manifest path.
func ScanCharacter(cfg *config.ServiceConfig, characterID string, generated bool) (int, error) {
	charCfg, ok := cfg.Characters[characterID]
	if !ok {
		return 0, fmt.Errorf("scan character is not registered: %s", characterID)
	}
	var source, destination string
	var err error
	if generated {
		source, err = cfg.ManagedPath("generated", characterID)
		if err != nil {
			return 0, err
		}
		destination, err = media.UnlinkedPath(source, "manifest.json")
		if err != nil {
			return 0, err
		}
	} else {
		source = charCfg.AssetsDir
		destination, err = cfg.ManagedPath("manifests", characterID+".json")
		if err != nil {
			return 0, err
		}
	}

	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return 0, err
	}
	previous := destination
	if !generated && !isRegularFile(destination) {
		if charCfg.ManifestPath != "" {
			previous = charCfg.ManifestPath
		} else {
			previous = filepath.Join(source, "manifest.json")
		}
	}

	_, existingByRel, _ := loadExistingManifest(previous)

	stageDir, err := os.MkdirTemp(filepath.Dir(destination), "scan-stage-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(stageDir)

	draftPath := filepath.Join(stageDir, "manifest.json")
	if isRegularFile(previous) {
		if data, err := os.ReadFile(previous); err == nil {
			_ = os.WriteFile(draftPath, data, 0o644)
		}
	}

	scanned, err := ScanDirectory(source, draftPath)
	if err != nil {
		return 0, err
	}

	safeItems := make([]ManifestEntry, 0, len(scanned.Items))
	for _, item := range scanned.Items {
		if _, ok := media.ResolveMedia(source, item.RelPath); !ok {
			continue
		}
		if prior, ok := existingByRel[item.RelPath]; ok {
			delete(existingByRel, item.RelPath)
			// Preserve prior registered metadata while keeping Extra merged.
			if prior.ID != "" {
				item.ID = prior.ID
			}
			if prior.CharacterID != "" {
				item.CharacterID = prior.CharacterID
			}
			if prior.Room != "" {
				item.Room = prior.Room
			}
			if prior.TimeSlot != "" {
				item.TimeSlot = prior.TimeSlot
			}
			if prior.Activity != "" {
				item.Activity = prior.Activity
			}
			if prior.Outfit != "" {
				item.Outfit = prior.Outfit
			}
			if prior.SceneTag != "" {
				item.SceneTag = prior.SceneTag
			}
			if len(prior.Tags) > 0 {
				item.Tags = prior.Tags
			}
			item.Guests = prior.Guests
			item.EventTag = prior.EventTag
			item.Keywords = prior.Keywords
			if prior.Mode != "" {
				item.Mode = prior.Mode
			}
			if prior.OutfitType != "" {
				item.OutfitType = prior.OutfitType
			}
			if prior.OutfitName != "" {
				item.OutfitName = prior.OutfitName
			}
			if prior.Occasion != "" {
				item.Occasion = prior.Occasion
			}
			if prior.OwnerID != "" {
				item.OwnerID = prior.OwnerID
			}
			if len(prior.Aliases) > 0 {
				item.Aliases = prior.Aliases
			}
			if prior.Source != "" {
				item.Source = prior.Source
			}
			if len(prior.Extra) > 0 {
				if item.Extra == nil {
					item.Extra = make(map[string]json.RawMessage)
				}
				for k, v := range prior.Extra {
					item.Extra[k] = v
				}
			}
		}
		safeItems = append(safeItems, item)
	}

	// Preserve registered files outside the scanner's standard directory layout if they still resolve.
	var leftoverKeys []string
	for rel := range existingByRel {
		leftoverKeys = append(leftoverKeys, rel)
	}
	sort.Strings(leftoverKeys)
	for _, rel := range leftoverKeys {
		if _, ok := media.ResolveMedia(source, rel); ok {
			safeItems = append(safeItems, existingByRel[rel])
		}
	}

	var dailyItems, tryOnItems []ManifestEntry
	for _, it := range safeItems {
		if it.Mode == "try_on" {
			tryOnItems = append(tryOnItems, it)
		} else {
			dailyItems = append(dailyItems, it)
		}
	}
	scanned.Items = dailyItems
	scanned.TryOnItems = tryOnItems
	if err := WriteManifestAtomic(destination, scanned); err != nil {
		return 0, err
	}
	return len(scanned.Items), nil
}
