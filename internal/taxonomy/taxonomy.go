// Package taxonomy provides canonical scene_tag definitions, aliases, and fallback chains.
package taxonomy

import (
	"regexp"
	"strings"
)

// CanonicalSceneTags lists the canonical scene_tag values in priority order.
var CanonicalSceneTags = []string{
	"balcony",
	"kitchen",
	"sofa",
	"bed",
	"desk",
	"mirror",
	"gaming",
	"chores",
	"default",
}

// SceneTagAliases maps normalized alias tokens to canonical scene_tag values.
var SceneTagAliases = map[string]string{
	// balcony (includes legacy window_outdoor)
	"balcony":        "balcony",
	"window_outdoor": "balcony",
	"window":         "balcony",
	"outdoor":        "balcony",
	"outside":        "balcony",
	"street":         "balcony",
	"park":           "balcony",
	"atrium":         "balcony",
	"阳台":             "balcony",
	"窗边":             "balcony",
	"窗外":             "balcony",
	"窗户":             "balcony",
	"户外":             "balcony",
	"出门":             "balcony",
	// kitchen (includes dining)
	"kitchen":   "kitchen",
	"dining":    "kitchen",
	"table":     "kitchen",
	"cooking":   "kitchen",
	"cook":      "kitchen",
	"breakfast": "kitchen",
	"dinner":    "kitchen",
	"noodle":    "kitchen",
	"coffee":    "kitchen",
	"tea":       "kitchen",
	"厨房":        "kitchen",
	"餐桌":        "kitchen",
	"做饭":        "kitchen",
	"煮":         "kitchen",
	"夜宵":        "kitchen",
	"咖啡":        "kitchen",
	// sofa (includes living_room)
	"sofa":        "sofa",
	"living_room": "sofa",
	"living":      "sofa",
	"couch":       "sofa",
	"tv":          "sofa",
	"cat":         "sofa",
	"lounge":      "sofa",
	"沙发":          "sofa",
	"客厅":          "sofa",
	"撸猫":          "sofa",
	"看番":          "sofa",
	// bed (includes bedroom / wake_up)
	"bed":     "bed",
	"bedroom": "bed",
	"wake_up": "bed",
	"wakeup":  "bed",
	"sleep":   "bed",
	"pajama":  "bed",
	"lamp":    "bed",
	"pillow":  "bed",
	"wash":    "bed",
	"床":       "bed",
	"卧室":      "bed",
	"起床":      "bed",
	"被窝":      "bed",
	"睡衣":      "bed",
	"洗漱":      "bed",
	"台灯":      "bed",
	// desk (includes study / reading / writing)
	"desk":     "desk",
	"study":    "desk",
	"reading":  "desk",
	"writing":  "desk",
	"computer": "desk",
	"pc":       "desk",
	"screen":   "desk",
	"console":  "desk",
	"work":     "desk",
	"书桌":       "desk",
	"学习":       "desk",
	"办公":       "desk",
	"电脑":       "desk",
	"中控台":      "desk",
	"工作台":      "desk",
	"打卡":       "desk",
	// mirror (includes try_on / dressing)
	"mirror":   "mirror",
	"try_on":   "mirror",
	"dressing": "mirror",
	"试衣镜":      "mirror",
	"全身镜":      "mirror",
	"对镜":       "mirror",
	"试穿":       "mirror",
	// gaming
	"gaming":  "gaming",
	"game":    "gaming",
	"gamepad": "gaming",
	"游戏":      "gaming",
	"打游戏":     "gaming",
	"手柄":      "gaming",
	// chores
	"chores":    "chores",
	"cleaning":  "chores",
	"housework": "chores",
	"家务":        "chores",
	"打扫":        "chores",
	"收拾":        "chores",
	// default
	"default": "default",
}

// SceneFallbackChains maps each canonical scene_tag to its ordered fallback chain.
var SceneFallbackChains = map[string][]string{
	"balcony": {"balcony", "sofa", "default"},
	"kitchen": {"kitchen", "sofa", "default"},
	"desk":    {"desk", "sofa", "default"},
	"gaming":  {"gaming", "desk", "sofa", "default"},
	"chores":  {"chores", "sofa", "kitchen", "default"},
	"sofa":    {"sofa", "default"},
	"bed":     {"bed", "sofa", "default"},
	"mirror":  {"mirror", "default"},
	"default": {"default"},
}

// SceneKeywordGroup pairs a canonical scene_tag with its ordered heuristic keywords.
type SceneKeywordGroup struct {
	Tag      string
	Keywords []string
}

// SceneTagKeywords defines the ordered heuristic matching table.
var SceneTagKeywords = []SceneKeywordGroup{
	{Tag: "mirror", Keywords: []string{"mirror", "dressing", "试衣镜", "全身镜", "对镜"}},
	{Tag: "gaming", Keywords: []string{"gaming", "gamepad", "打游戏", "游戏", "手柄"}},
	{Tag: "chores", Keywords: []string{"chores", "cleaning", "housework", "家务", "打扫", "收拾"}},
	{Tag: "bed", Keywords: []string{"bedroom", "bed", "wake_up", "sleep", "pajama", "lamp", "pillow", "wash", "床", "被窝", "卧室", "起床", "睡衣", "洗漱", "台灯"}},
	{Tag: "desk", Keywords: []string{"desk", "study", "reading", "writing", "computer", "pc", "screen", "console", "work", "书桌", "电脑", "中控台", "工作台", "打卡", "学习", "办公"}},
	{Tag: "kitchen", Keywords: []string{"kitchen", "dining", "cooking", "cook", "noodle", "coffee", "tea", "breakfast", "dinner", "厨房", "餐桌", "煮", "夜宵", "咖啡", "做饭"}},
	{Tag: "sofa", Keywords: []string{"sofa", "living_room", "living", "couch", "tv", "cat", "lounge", "沙发", "客厅", "撸猫", "看番"}},
	{Tag: "balcony", Keywords: []string{"balcony", "window_outdoor", "window", "outdoor", "street", "park", "atrium", "outside", "窗", "阳台", "户外", "出门", "大厅", "街"}},
}

var sepRe = regexp.MustCompile(`[\s\-]+`)

// NormalizeSceneTag normalizes a raw scene tag or alias to its canonical scene_tag.
func NormalizeSceneTag(raw string, defaultTag ...string) string {
	def := "default"
	if len(defaultTag) > 0 {
		def = defaultTag[0]
	}
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return def
	}
	lower := strings.ToLower(cleaned)
	key := sepRe.ReplaceAllString(lower, "_")
	if canonical, ok := SceneTagAliases[key]; ok {
		return canonical
	}
	if canonical, ok := SceneTagAliases[lower]; ok {
		return canonical
	}
	return key
}

// SceneFallbackChain returns the ordered fallback scene tags starting from the normalized tag.
func SceneFallbackChain(tag string) []string {
	canonical := NormalizeSceneTag(tag)
	if chain, ok := SceneFallbackChains[canonical]; ok {
		out := make([]string, len(chain))
		copy(out, chain)
		return out
	}
	return []string{canonical, "sofa", "default"}
}

// InferSceneTag heuristically infers a canonical scene_tag from path/activity/tag text.
func InferSceneTag(defaultTag string, texts ...string) string {
	if defaultTag == "" {
		defaultTag = "default"
	}
	var nonEmpty []string
	for _, t := range texts {
		if t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	haystack := strings.ToLower(strings.Join(nonEmpty, " "))
	if strings.TrimSpace(haystack) == "" {
		return defaultTag
	}
	for _, group := range SceneTagKeywords {
		for _, kw := range group.Keywords {
			if strings.Contains(haystack, kw) {
				return group.Tag
			}
		}
	}
	return defaultTag
}

// GapKey builds the canonical deduplication and in-flight lookup key shared by server and replenish.
func GapKey(characterID, ownerID, mode, timeSlot, sceneTag, outfit string) string {
	normScene := NormalizeSceneTag(sceneTag)
	if mode == "try_on" {
		normScene = "mirror"
	}
	return strings.Join([]string{characterID, ownerID, mode, timeSlot, normScene, outfit}, "|")
}
