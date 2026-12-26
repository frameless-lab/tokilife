package replenish

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
)

// LocalRefItem represents a discovered character, outfit, or scene plate reference file.
type LocalRefItem struct {
	Name     string
	Path     string
	Category string
	TimeSlot string
	SceneTag string
}

// LocalLibrary holds scanned local reference files for replenishment.
type LocalLibrary struct {
	Characters []LocalRefItem
	Outfits    []LocalRefItem
	Scenes     []LocalRefItem
}

type tryOnTimeRule struct {
	slot      string
	substring string
	re        *regexp.Regexp
}

var compiledTryOnTimeRules = func() []tryOnTimeRule {
	groups := []struct {
		slot     string
		keywords []string
	}{
		{"late_night", []string{"late_night", "latenight", "midnight", "night", "深夜", "夜"}},
		{"evening", []string{"evening", "dusk", "sunset", "傍晚", "黄昏"}},
		{"day", []string{"daytime", "morning", "afternoon", "day", "日间", "白天"}},
	}
	var rules []tryOnTimeRule
	for _, group := range groups {
		for _, kw := range group.keywords {
			if kw == "深夜" || kw == "傍晚" || kw == "黄昏" || kw == "日间" || kw == "白天" {
				rules = append(rules, tryOnTimeRule{slot: group.slot, substring: kw})
				continue
			}
			rules = append(rules, tryOnTimeRule{
				slot: group.slot,
				re:   regexp.MustCompile(`(?:^|[_\-\s])` + regexp.QuoteMeta(kw) + `(?:$|[_\-\s])`),
			})
		}
	}
	return rules
}()

func inferTryOnTimeSlot(stem string) string {
	low := strings.ToLower(stem)
	for _, rule := range compiledTryOnTimeRules {
		if rule.substring != "" {
			if strings.Contains(low, rule.substring) {
				return rule.slot
			}
			continue
		}
		if rule.re.MatchString(low) {
			return rule.slot
		}
	}
	return "any"
}

func inferCharacterCategory(path string) string {
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if strings.Contains(stem, "face") || strings.Contains(stem, "portrait") || strings.Contains(stem, "正脸") {
		return "face"
	}
	if strings.Contains(stem, "nobg") || strings.Contains(stem, "transparent") || strings.Contains(stem, "立绘") {
		return "fullbody"
	}
	return "character"
}

func scanFlatImages(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if _, ok := media.SupportedImageTypes[ext]; !ok {
			continue
		}
		abs, err := filepath.Abs(filepath.Join(dir, e.Name()))
		if err == nil {
			out = append(out, abs)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(filepath.Base(out[i])) < strings.ToLower(filepath.Base(out[j]))
	})
	return out
}

// ScanLocalLibrary discovers local characters, outfits, and scene plates matching tools/studio_webui/library.py.
func ScanLocalLibrary(paths config.LibraryPaths) LocalLibrary {
	var lib LocalLibrary

	for _, p := range scanFlatImages(paths.CharactersDir) {
		lib.Characters = append(lib.Characters, LocalRefItem{
			Name:     filepath.Base(p),
			Path:     p,
			Category: inferCharacterCategory(p),
		})
	}
	for _, p := range scanFlatImages(paths.OutfitsDir) {
		lib.Outfits = append(lib.Outfits, LocalRefItem{
			Name: filepath.Base(p),
			Path: p,
		})
	}
	lib.Scenes = scanScenesDir(paths.ScenesDir)
	return lib
}

func scanScenesDir(dir string) []LocalRefItem {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}
	var items []LocalRefItem
	seen := make(map[string]bool)

	// 1. Optional plates.json
	platesFile := filepath.Join(dir, "plates.json")
	if raw, err := os.ReadFile(platesFile); err == nil {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
		var entries []map[string]any
		if json.Unmarshal(raw, &entries) == nil {
			for _, entry := range entries {
				rel, _ := entry["image"].(string)
				rel = strings.TrimSpace(rel)
				if rel == "" {
					continue
				}
				cand, err := filepath.Abs(filepath.Join(dir, filepath.FromSlash(rel)))
				if err != nil {
					continue
				}
				st, err := os.Stat(cand)
				if err != nil || st.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(cand))
				if _, ok := media.SupportedImageTypes[ext]; !ok {
					continue
				}
				key := strings.ToLower(filepath.ToSlash(cand))
				if seen[key] {
					continue
				}
				seen[key] = true

				purpose, _ := entry["purpose"].(string)
				purpose = strings.ToLower(strings.TrimSpace(purpose))
				folder := strings.ToLower(filepath.Base(filepath.Dir(filepath.FromSlash(rel))))
				rawSceneTag, _ := entry["scene_tag"].(string)
				stem := strings.TrimSuffix(filepath.Base(cand), filepath.Ext(cand))
				sceneTag := taxonomy.NormalizeSceneTag(rawSceneTag, "")
				if sceneTag == "" {
					sceneTag = taxonomy.InferSceneTag("", stem)
				}
				isTryOn := purpose == "try_on" || folder == "try_on" || sceneTag == "mirror"
				defaultSlot := "day"
				if isTryOn {
					defaultSlot = "any"
				} else if folder == "evening" || folder == "late_night" {
					defaultSlot = folder
				}
				explicitSlot := ""
				if t, ok := entry["time"].(string); ok && strings.TrimSpace(t) != "" {
					explicitSlot = strings.ToLower(strings.TrimSpace(t))
				} else if ts, ok := entry["time_slot"].(string); ok && strings.TrimSpace(ts) != "" {
					explicitSlot = strings.ToLower(strings.TrimSpace(ts))
				}
				timeSlot := explicitSlot
				if timeSlot == "" {
					timeSlot = defaultSlot
				}
				category := timeSlot
				if isTryOn {
					category = "try_on"
					sceneTag = "mirror"
				}
				items = append(items, LocalRefItem{
					Name:     filepath.Base(cand),
					Path:     cand,
					Category: category,
					TimeSlot: timeSlot,
					SceneTag: sceneTag,
				})
			}
		}
	}

	// 2. Subdirectories: day/, evening/, late_night/, try_on/
	for _, sub := range []string{"day", "evening", "late_night", "try_on"} {
		subDir := filepath.Join(dir, sub)
		for _, cand := range scanFlatImages(subDir) {
			key := strings.ToLower(filepath.ToSlash(cand))
			if seen[key] {
				continue
			}
			seen[key] = true
			stem := strings.TrimSuffix(filepath.Base(cand), filepath.Ext(cand))
			sceneTag := taxonomy.InferSceneTag("", stem)
			isTryOn := sub == "try_on" || sceneTag == "mirror"
			category := sub
			timeSlot := sub
			if isTryOn {
				category = "try_on"
				sceneTag = "mirror"
				if sub == "try_on" {
					timeSlot = inferTryOnTimeSlot(stem)
				} else {
					timeSlot = sub
				}
			}
			items = append(items, LocalRefItem{
				Name:     filepath.Base(cand),
				Path:     cand,
				Category: category,
				TimeSlot: timeSlot,
				SceneTag: sceneTag,
			})
		}
	}

	return items
}
