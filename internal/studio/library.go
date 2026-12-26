package studio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/replenish"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
)

var (
	unsafeAssetNameRe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]+`)
	safeTokenRe       = regexp.MustCompile(`[^A-Za-z0-9_\-]+`)
)

func filePreviewURL(path string) string {
	var mtime int64
	if info, err := os.Stat(path); err == nil {
		mtime = info.ModTime().UnixNano()
	}
	q := url.Values{}
	q.Set("path", path)
	q.Set("t", fmt.Sprintf("%d", mtime))
	return "/api/studio/file?" + q.Encode()
}

var localizedSceneNames = map[string]string{
	"living_room_afternoon":       "客厅午后",
	"study_desk_day":              "书桌傍晚",
	"bedroom_cozy_night":          "卧室柔光",
	"mirror_empty":                "全身镜空镜 · 日间",
	"balcony_evening":             "阳台 · 傍晚",
	"desk_evening":                "书桌 · 傍晚",
	"kitchen_evening":             "厨房 · 傍晚",
	"sofa_evening":                "客厅沙发 · 傍晚",
	"cam07_bedroom_wide":          "卧室全景 · 深夜",
	"cam08_bedroom_front":         "卧室正面 · 深夜",
	"cam09_bedroom_bedside":       "卧室床边 · 深夜",
	"cam13_balcony_rail":          "阳台栏杆 · 深夜",
	"cam18_kitchen_dining":        "餐厨空间 · 深夜",
	"entry_coat":                  "玄关衣帽架 · 深夜",
	"entry_sofa":                  "玄关与沙发 · 深夜",
	"entry_wide":                  "玄关全景 · 深夜",
	"sofa_front":                  "客厅沙发正面 · 深夜",
	"sofa_side":                   "客厅沙发侧面 · 深夜",
	"cam07_bedroom_wide_color":    "白模 · 卧室全景",
	"cam08_bedroom_front_color":   "白模 · 卧室正面",
	"cam09_bedroom_bedside_color": "白模 · 卧室床边",
	"cam10_bedroom_desk_color":    "白模 · 卧室书桌",
	"cam11_balcony_wide_color":    "白模 · 阳台全景",
	"cam12_balcony_seat_color":    "白模 · 阳台座椅",
	"cam13_balcony_rail_color":    "白模 · 阳台栏杆",
	"cam14_balcony_plants_color":  "白模 · 阳台绿植",
	"cam15_kitchen_wide_color":    "白模 · 厨房全景",
	"cam16_kitchen_stove_color":   "白模 · 厨房灶台",
	"cam17_kitchen_sink_color":    "白模 · 厨房水槽",
	"cam18_kitchen_dining_color":  "白模 · 餐厨空间",
}

func sceneDisplayName(stem string) string {
	trimmed := strings.TrimSpace(stem)
	if trimmed == "" {
		return trimmed
	}
	key := strings.ToLower(strings.ReplaceAll(trimmed, " ", "_"))
	if label, ok := localizedSceneNames[key]; ok {
		return label
	}
	return trimmed
}

// ScanLibraryPayload returns the /api/studio/library payload matching Python's scan_local_library.
func ScanLibraryPayload(paths config.LibraryPaths) map[string]any {
	lib := replenish.ScanLocalLibrary(paths)

	chars := make([]map[string]any, 0, len(lib.Characters))
	for i, c := range lib.Characters {
		chars = append(chars, map[string]any{
			"id":          fmt.Sprintf("local_char_%03d_%s", i, strings.TrimSuffix(c.Name, filepath.Ext(c.Name))),
			"name":        strings.TrimSuffix(c.Name, filepath.Ext(c.Name)),
			"path":        c.Path,
			"preview_url": filePreviewURL(c.Path),
			"category":    c.Category,
			"source":      "local",
		})
	}
	outfits := make([]map[string]any, 0, len(lib.Outfits))
	for i, o := range lib.Outfits {
		outfits = append(outfits, map[string]any{
			"id":          fmt.Sprintf("local_outfit_%03d_%s", i, strings.TrimSuffix(o.Name, filepath.Ext(o.Name))),
			"name":        strings.TrimSuffix(o.Name, filepath.Ext(o.Name)),
			"path":        o.Path,
			"preview_url": filePreviewURL(o.Path),
			"source":      "local",
		})
	}
	scenes := make([]map[string]any, 0, len(lib.Scenes))
	for i, s := range lib.Scenes {
		purpose := "daily"
		if s.Category == "try_on" {
			purpose = "try_on"
		}
		stem := strings.TrimSuffix(s.Name, filepath.Ext(s.Name))
		scenes = append(scenes, map[string]any{
			"id":          fmt.Sprintf("local_scene_%03d_%s", i, stem),
			"name":        sceneDisplayName(stem),
			"path":        s.Path,
			"preview_url": filePreviewURL(s.Path),
			"category":    s.Category,
			"time_slot":   s.TimeSlot,
			"purpose":     purpose,
			"scene_tag":   s.SceneTag,
			"source":      "local",
		})
	}

	var whitebox []map[string]any
	if paths.WhiteboxDir != "" {
		if entries, err := os.ReadDir(paths.WhiteboxDir); err == nil {
			for i, e := range entries {
				if e.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if _, ok := media.SupportedImageTypes[ext]; !ok {
					continue
				}
				abs, err := filepath.Abs(filepath.Join(paths.WhiteboxDir, e.Name()))
				if err != nil {
					continue
				}
				wbStem := strings.TrimSuffix(e.Name(), ext)
				item := map[string]any{
					"id":          fmt.Sprintf("local_wb_%03d_%s", i, wbStem),
					"name":        sceneDisplayName(wbStem),
					"path":        abs,
					"preview_url": filePreviewURL(abs),
					"category":    "whitebox",
					"source":      "local",
				}
				whitebox = append(whitebox, item)
				scenes = append(scenes, item)
			}
		}
	}
	if whitebox == nil {
		whitebox = []map[string]any{}
	}

	dirStatus := func(raw string, count int) map[string]any {
		exists := false
		if raw != "" {
			if info, err := os.Stat(raw); err == nil && info.IsDir() {
				exists = true
			}
		}
		return map[string]any{"configured": raw != "", "exists": exists, "count": count}
	}

	targetExists := false
	targetHasManifest := false
	targetCount := 0
	if paths.TargetAssetsDir != "" {
		if info, err := os.Stat(paths.TargetAssetsDir); err == nil && info.IsDir() {
			targetExists = true
			mPath := filepath.Join(paths.TargetAssetsDir, "manifest.json")
			if rawM, err := os.ReadFile(mPath); err == nil {
				targetHasManifest = true
				rawM = bytes.TrimPrefix(rawM, []byte{0xEF, 0xBB, 0xBF})
				var mf assets.ManifestFile
				if json.Unmarshal(rawM, &mf) == nil {
					targetCount = len(mf.Items)
				}
			}
		}
	}

	return map[string]any{
		"paths": map[string]string{
			"characters_dir":    paths.CharactersDir,
			"scenes_dir":        paths.ScenesDir,
			"whitebox_dir":      paths.WhiteboxDir,
			"outfits_dir":       paths.OutfitsDir,
			"target_assets_dir": paths.TargetAssetsDir,
		},
		"status": map[string]any{
			"characters_dir": dirStatus(paths.CharactersDir, len(chars)),
			"scenes_dir":     dirStatus(paths.ScenesDir, len(lib.Scenes)),
			"whitebox_dir":   dirStatus(paths.WhiteboxDir, len(whitebox)),
			"outfits_dir":    dirStatus(paths.OutfitsDir, len(outfits)),
			"target_assets_dir": map[string]any{
				"configured":   paths.TargetAssetsDir != "",
				"exists":       targetExists,
				"count":        targetCount,
				"has_manifest": targetHasManifest,
			},
		},
		"characters": chars,
		"scenes":     scenes,
		"whitebox":   whitebox,
		"outfits":    outfits,
		"counts": map[string]int{
			"characters": len(chars),
			"scenes":     len(scenes),
			"whitebox":   len(whitebox),
			"outfits":    len(outfits),
		},
	}
}

func uniqueDestPath(dir, stem, ext string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	cand := filepath.Join(dir, stem+ext)
	if _, err := os.Stat(cand); os.IsNotExist(err) {
		return cand, nil
	}
	for idx := 2; ; idx++ {
		cand = filepath.Join(dir, fmt.Sprintf("%s_%02d%s", stem, idx, ext))
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand, nil
		}
	}
}

// PublishToReferenceLibrary copies a validated image into characters/outfits/scenes reference library.
func PublishToReferenceLibrary(sourcePath, targetDir, targetKind, assetName, timeSlot string) (map[string]any, error) {
	val := imagegen.ValidateImageFile(sourcePath)
	if !val.Valid {
		return nil, fmt.Errorf("待加入的图片未通过格式完整性校验。")
	}
	ext := strings.ToLower(filepath.Ext(sourcePath))
	if _, ok := media.SupportedImageTypes[ext]; !ok {
		return nil, fmt.Errorf("待加入的图片文件不存在或格式不支持。")
	}
	info, err := os.Stat(targetDir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("目标素材库目录不存在：%s", targetDir)
	}
	safeName := strings.Trim(unsafeAssetNameRe.ReplaceAllString(strings.TrimSpace(assetName), "_"), " ._")
	stem := safeName
	if stem == "" {
		stem = strings.TrimSuffix(filepath.Base(sourcePath), filepath.Ext(sourcePath))
	}
	destDir := targetDir
	if targetKind == "scenes" {
		slot := strings.ToLower(strings.TrimSpace(timeSlot))
		if slot != "evening" && slot != "late_night" {
			slot = "day"
		}
		destDir = filepath.Join(targetDir, slot)
	}
	destPath, err := uniqueDestPath(destDir, stem, ext)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return nil, err
	}
	if err := media.WriteBytesAtomic(destPath, data); err != nil {
		return nil, err
	}
	rel, _ := filepath.Rel(targetDir, destPath)
	return map[string]any{
		"ok":          true,
		"target_kind": targetKind,
		"dest_path":   destPath,
		"rel_path":    filepath.ToSlash(rel),
		"name":        strings.TrimSuffix(filepath.Base(destPath), ext),
	}, nil
}

// PublishLifeParams configures publishing a generated image into a life assets library.
type PublishLifeParams struct {
	SourcePath      string
	TargetAssetsDir string
	CharacterID     string
	OwnerID         string
	Mode            string
	Room            string
	TimeSlot        string
	Outfit          string
	SceneTag        string
	Activity        string
	Keywords        []string
	OutfitName      string
	OutfitType      string
}

// PublishToAssetsLibrary copies a validated image into target_assets_dir and atomically updates manifest.json.
func PublishToAssetsLibrary(p PublishLifeParams) (map[string]any, error) {
	val := imagegen.ValidateImageFile(p.SourcePath)
	if !val.Valid {
		return nil, fmt.Errorf("待入库的图片未通过格式完整性校验。")
	}
	ext := strings.ToLower(filepath.Ext(p.SourcePath))
	if _, ok := media.SupportedImageTypes[ext]; !ok {
		return nil, fmt.Errorf("待入库的图片文件不存在或格式不支持。")
	}
	info, err := os.Stat(p.TargetAssetsDir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("目标素材库目录不存在：%s", p.TargetAssetsDir)
	}

	normCID := strings.ToLower(safeToken(p.CharacterID, "dafeyu"))
	normMode := "daily"
	if strings.EqualFold(strings.TrimSpace(p.Mode), "try_on") {
		normMode = "try_on"
	}
	normRoom := safeToken(p.Room, "home")
	normSlot := strings.ToLower(strings.TrimSpace(p.TimeSlot))
	if normSlot != "day" && normSlot != "evening" && normSlot != "late_night" {
		normSlot = "day"
	}
	normOutfit := safeToken(p.Outfit, "casual")
	normScene := taxonomy.NormalizeSceneTag(safeToken(p.SceneTag, "sofa"))
	if normMode == "try_on" {
		normScene = "mirror"
	}
	mediaType := "image"
	if ext == ".gif" {
		mediaType = "gif"
	}

	srcStem := strings.TrimSuffix(filepath.Base(p.SourcePath), filepath.Ext(p.SourcePath))
	var destDir, destPath string
	if normMode == "try_on" {
		destDir = filepath.Join(p.TargetAssetsDir, "try_on")
		destPath, err = uniqueDestPath(destDir, normOutfit, ext)
	} else {
		destDir = filepath.Join(p.TargetAssetsDir, normRoom, normSlot, normOutfit)
		baseStem := safeToken(fmt.Sprintf("%s_%s_%s", normSlot, normScene, srcStem), srcStem)
		destPath, err = uniqueDestPath(destDir, baseStem, ext)
	}
	if err != nil {
		return nil, err
	}

	rawImg, err := os.ReadFile(p.SourcePath)
	if err != nil {
		return nil, err
	}
	if err := media.WriteBytesAtomic(destPath, rawImg); err != nil {
		return nil, err
	}
	relNative, err := filepath.Rel(p.TargetAssetsDir, destPath)
	if err != nil {
		return nil, err
	}
	relPosix := filepath.ToSlash(relNative)

	manifestPath := filepath.Join(p.TargetAssetsDir, "manifest.json")
	var mf assets.ManifestFile
	if rawM, err := os.ReadFile(manifestPath); err == nil {
		rawM = bytes.TrimPrefix(rawM, []byte{0xEF, 0xBB, 0xBF})
		if err := json.Unmarshal(rawM, &mf); err != nil {
			return nil, fmt.Errorf("无法解析目标素材库 manifest.json：%w", err)
		}
	}
	if mf.Version == "" {
		mf.Version = "1.0"
	}

	existingIDs := make(map[string]bool, len(mf.Items))
	for _, it := range mf.Items {
		existingIDs[it.ID] = true
	}
	destStem := strings.TrimSuffix(filepath.Base(destPath), ext)
	baseID := fmt.Sprintf("%s_%s_%s_%s", normRoom, normSlot, normOutfit, destStem)
	if normMode == "try_on" {
		baseID = "try_on_" + destStem
	}
	itemID := baseID
	for idx := 2; existingIDs[itemID]; idx++ {
		itemID = fmt.Sprintf("%s_%02d", baseID, idx)
	}

	var cleanKeywords []string
	for _, kw := range p.Keywords {
		if k := strings.TrimSpace(kw); k != "" {
			cleanKeywords = append(cleanKeywords, k)
		}
	}
	cleanActivity := strings.TrimSpace(p.Activity)
	if cleanActivity == "" {
		if normMode == "try_on" {
			label := strings.TrimSpace(p.OutfitName)
			if label == "" {
				label = normOutfit
			}
			cleanActivity = fmt.Sprintf("全身镜试穿展示，%s。", label)
		} else {
			cleanActivity = fmt.Sprintf("在%s（%s）的日常生活照。", normRoom, normScene)
		}
	}
	source := "studio"
	if strings.HasPrefix(srcStem, "dsh_image_gen_") {
		source = "dsh-image-gen"
	}
	tags := []string{normRoom, normSlot, normOutfit, mediaType}
	if normMode == "try_on" {
		tags = []string{"mirror", "try_on"}
	}

	entry := assets.ManifestEntry{
		ID:          itemID,
		CharacterID: normCID,
		RelPath:     relPosix,
		Source:      source,
		MediaType:   mediaType,
		Room:        normRoom,
		TimeSlot:    normSlot,
		Outfit:      normOutfit,
		SceneTag:    normScene,
		Activity:    cleanActivity,
		Tags:        tags,
		Guests:      []string{},
		EventTag:    "",
		Keywords:    cleanKeywords,
		OutfitName:  strings.TrimSpace(p.OutfitName),
		OwnerID:     strings.TrimSpace(p.OwnerID),
	}
	if normMode == "try_on" {
		entry.Mode = "try_on"
		ot := strings.TrimSpace(p.OutfitType)
		if ot == "" {
			ot = "try_on_only"
		}
		entry.OutfitType = ot
	} else if strings.TrimSpace(p.OutfitType) != "" {
		entry.OutfitType = strings.TrimSpace(p.OutfitType)
	}

	mf.Items = append(mf.Items, entry)
	mf.GeneratedAt = time.Now().Format(time.RFC3339)
	if err := assets.WriteManifestAtomic(manifestPath, mf); err != nil {
		return nil, err
	}

	return map[string]any{
		"ok":            true,
		"item":          entry,
		"dest_path":     destPath,
		"manifest_path": manifestPath,
		"total_items":   len(mf.Items),
	}, nil
}

func safeToken(v, fallback string) string {
	cleaned := strings.Trim(safeTokenRe.ReplaceAllString(strings.TrimSpace(v), "_"), "_")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}
