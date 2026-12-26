// Package wardrobe implements pure visual wardrobe lookup and temporary try-on preview selection.
// It no longer owns life-state fields, formal outfit changes, schedules, or persona prompts.
package wardrobe

import (
	"math"
	"math/rand"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
)

// EvalConfig supplies the subset of LifeConfig needed by wardrobe evaluation.
type EvalConfig struct {
	TryOnMinutes       int
	TryOnLimit         int
	DefaultCharacterID string
}

var (
	excludeLoungeRe = regexp.MustCompile(`(?:不要|别穿|不想穿|不是|别选|别换|别来|换掉|排除).{0,4}(?:睡衣|居家服|家居服|居家|家居)|太居家|像睡衣|太像睡衣`)
	excludeOutingRe = regexp.MustCompile(`(?:不要|别穿|不想穿|不是|别选|别换|别来|太).{0,4}(?:正式|出门装|外出装|约会装)`)
	excludeCasualRe = regexp.MustCompile(`(?:不要|别穿|不想穿|不是|别选|别换|别来|太).{0,4}(?:日常装|休闲装|随便)`)
	outingPosRe     = regexp.MustCompile(`出门|逛街|约会|出去玩|出去逛|见人|正式|外出`)
	loungeRe        = regexp.MustCompile(`睡衣|居家|家居|在家穿|睡觉|舒服点|软乎乎`)
	casualRe        = regexp.MustCompile(`日常|休闲|随便穿|轻便`)

	wardrobeDetectRe = regexp.MustCompile(`衣橱|有哪些衣服|有什么衣服|哪些穿搭`)
	wearDetectRe     = regexp.MustCompile(`今天就穿|就穿这套|正式换上`)
	tryOnDetectRe    = regexp.MustCompile(`试穿|穿给我看看|试一件|换一件看看|换一套看看|换套看看|试一下.{0,12}(?:裙|衣|套|装|服|袍)|对镜试衣`)

	specificTryOnRe = regexp.MustCompile(`(?:试穿|试一下).+|.+穿给我看看`)
	openTryOnRe     = regexp.MustCompile(`随机|随便|换一|任意|试穿一下[吧呀！!。]*$|试穿一件[吧呀！!。]*$|试一件[吧呀！!。]*$|^(?:给|让)?我?穿给我看看[吧呀！!。]*$`)
)

// specificGarments lists concrete garment nouns used to reject unknown try-on requests.
var specificGarments = []string{
	"旗袍", "宇航服", "汉服", "婚纱", "泳衣", "泳装", "比基尼", "校服", "水手服", "jk", "lolita", "洛丽塔",
	"女仆装", "女仆", "和服", "浴衣", "西装", "礼服", "晚礼服", "燕尾服", "风衣", "大衣", "羽绒服", "夹克",
	"皮衣", "卫衣", "毛衣", "针织衫", "衬衫", "衬衣", "连衣裙", "长裙", "短裙", "百褶裙", "半身裙",
	"牛仔裤", "背带裤", "运动服", "冲锋衣", "马甲", "开衫", "斗篷", "披风", "制服", "cosplay", "cos",
	"古装", "唐装", "中山装",
}

var aliasNegationPrefixes = []string{"不要", "别穿", "不想穿", "不是", "别选", "别换", "像", "太像"}
var garmentNegationPrefixes = []string{"不要", "别穿", "不想穿", "不是", "别选", "别换"}

var occasionAliases = map[string]string{
	"outing": "outing",
	"外出":     "outing",
	"出门":     "outing",
	"约会":     "outing",
	"lounge": "lounge",
	"居家":     "lounge",
	"睡衣":     "lounge",
	"casual": "casual",
	"日常":     "casual",
	"休闲":     "casual",
}

// HasNegatedTerm checks whether text contains any prefix within maxGapRunes before term (case-insensitive).
// Pure rune-based implementation avoids RE2 lookaround limitations.
func HasNegatedTerm(text string, prefixes []string, term string, maxGapRunes int) bool {
	if text == "" || term == "" {
		return false
	}
	lowText := strings.ToLower(text)
	lowTerm := strings.ToLower(term)
	offset := 0
	for {
		idx := strings.Index(lowText[offset:], lowTerm)
		if idx < 0 {
			return false
		}
		absIdx := offset + idx
		before := lowText[:absIdx]
		for _, pref := range prefixes {
			lowPref := strings.ToLower(pref)
			pIdx := strings.LastIndex(before, lowPref)
			if pIdx >= 0 {
				gapStr := before[pIdx+len(lowPref):]
				if utf8.RuneCountInString(gapStr) <= maxGapRunes {
					return true
				}
			}
		}
		offset = absIdx + len(lowTerm)
	}
}

// hasPositiveSpecificGarment returns true if text mentions a specific garment noun not negated by a prefix.
func hasPositiveSpecificGarment(text string) bool {
	low := strings.ToLower(text)
	matchedAny := false
	for _, g := range specificGarments {
		if strings.Contains(low, g) {
			matchedAny = true
			if HasNegatedTerm(text, garmentNegationPrefixes, g, 4) {
				return false
			}
		}
	}
	return matchedAny
}

// ClassifyOutfit returns the normalized occasion category: "outing", "lounge", or "casual".
func ClassifyOutfit(item assets.Asset) string {
	if explicit, ok := occasionAliases[strings.ToLower(strings.TrimSpace(item.Occasion))]; ok {
		return explicit
	}
	parts := []string{item.Outfit, item.OutfitName}
	parts = append(parts, item.Aliases...)
	parts = append(parts, item.Tags...)
	hay := strings.ToLower(strings.Join(parts, " "))
	for _, kw := range []string{"pajama", "sleep", "睡衣"} {
		if strings.Contains(hay, kw) {
			return "lounge"
		}
	}
	for _, kw := range []string{"home_casual", "居家休闲", "居家装", "casual", "日常"} {
		if strings.Contains(hay, kw) {
			return "casual"
		}
	}
	for _, kw := range []string{"lounge", "居家", "家居"} {
		if strings.Contains(hay, kw) {
			return "lounge"
		}
	}
	return "outing"
}

// ResolveOccasionPreferences splits occasional intent into (include, exclude) sets.
// The slot argument is retained for API compatibility but is intentionally ignored:
// wall-clock time must not infer user/character preferences or schedules.
func ResolveOccasionPreferences(occasion, text, sceneHint, slot string) (map[string]bool, map[string]bool) {
	_ = slot
	include := make(map[string]bool)
	exclude := make(map[string]bool)

	if explicit, ok := occasionAliases[strings.ToLower(strings.TrimSpace(occasion))]; ok {
		include[explicit] = true
	}

	cleaned := text
	for _, rule := range []struct {
		re  *regexp.Regexp
		cat string
	}{
		{excludeLoungeRe, "lounge"},
		{excludeOutingRe, "outing"},
		{excludeCasualRe, "casual"},
	} {
		if rule.re.MatchString(cleaned) {
			exclude[rule.cat] = true
			cleaned = rule.re.ReplaceAllString(cleaned, " ")
		}
	}

	if outingPosRe.MatchString(cleaned) && !exclude["outing"] {
		include["outing"] = true
	}
	if loungeRe.MatchString(cleaned) && !exclude["lounge"] {
		include["lounge"] = true
	}
	if casualRe.MatchString(cleaned) && !exclude["casual"] {
		include["casual"] = true
	}

	if len(include) == 0 && len(exclude) == 0 {
		normScene := ""
		if sceneHint != "" {
			normScene = taxonomy.NormalizeSceneTag(sceneHint, "")
		}
		if normScene == "bed" {
			include["lounge"] = true
		} else if normScene == "balcony" {
			include["outing"] = true
		}
	}
	return include, exclude
}

// ResolveOccasion resolves the primary occasion preference ("outing", "lounge", "casual", or "").
func ResolveOccasion(occasion, text, sceneHint, slot string) string {
	include, exclude := ResolveOccasionPreferences(occasion, text, sceneHint, slot)
	for _, preferred := range []string{"outing", "lounge", "casual"} {
		if include[preferred] {
			return preferred
		}
	}
	if exclude["lounge"] && !exclude["outing"] {
		return "outing"
	}
	return ""
}

// IsPreview returns true if the asset is a try-on preview item.
func IsPreview(item assets.Asset) bool {
	if item.Mode == "try_on" {
		return true
	}
	for _, t := range item.Tags {
		if t == "try_on" {
			return true
		}
	}
	return false
}

// HasDailyPhoto reports material coverage: whether a normal (non-preview, non-reference,
// non-event) photo exists for this outfit. It is a catalog fact, never a character ability
// or willingness claim.
func HasDailyPhoto(item assets.Asset) bool {
	return !IsPreview(item) &&
		item.Mode != "reference" &&
		item.OutfitType != "try_on_only" &&
		!assets.IsEventAsset(item) &&
		strings.TrimSpace(item.Outfit) != ""
}

func displayOutfitName(item assets.Asset) string {
	if strings.TrimSpace(item.OutfitName) != "" {
		return item.OutfitName
	}
	return item.Outfit
}

// Fact constructs a standard non-image wardrobe/visual result map with no life facts
// and no persona/tone prompt. Messages only state verifiable facts.
func Fact(mode, reason string, extra map[string]any) map[string]any {
	messages := map[string]string{
		"fitting_request":         "当前为试穿查询，不发送生活照。",
		"limit_reached":           "本次试穿次数已达上限。",
		"outfit_unavailable":      "未找到符合该穿搭的可用照片。",
		"scene_unavailable":       "未找到符合条件的照片。",
		"wardrobe":                "已返回衣橱素材覆盖。",
		"preview":                 "已选择试穿照。",
		"life_simulation_removed": "生活模拟已移除，本次无作用。",
	}
	msg, ok := messages[reason]
	if !ok {
		msg = "本次未选择照片。"
	}
	res := map[string]any{
		"ok":                   true,
		"mode":                 mode,
		"reason":               reason,
		"should_send_image":    false,
		"is_sticky":            false,
		"resend":               false,
		"daily_outfit":         "",
		"time_slot":            "",
		"scene_tag":            "",
		"item_id":              "",
		"media_path":           nil,
		"raw_media_path":       nil,
		"media_type":           "image",
		"activity":             "",
		"room":                 "",
		"active_event":         nil,
		"prompt_context":       "",
		"changes_daily_outfit": false,
		"message":              msg,
	}
	for k, v := range extra {
		res[k] = v
	}
	return res
}

// Resolve resolves an outfit hint by exact outfit ID or unique outfit_name/alias match (case-insensitive).
func Resolve(items []assets.Asset, hint string) string {
	key := strings.ToLower(strings.TrimSpace(hint))
	if key == "" {
		return ""
	}
	for _, item := range items {
		if strings.EqualFold(key, item.Outfit) {
			return item.Outfit
		}
	}
	found := make(map[string]struct{})
	for _, item := range items {
		if strings.EqualFold(key, item.OutfitName) {
			found[item.Outfit] = struct{}{}
			continue
		}
		for _, a := range item.Aliases {
			if strings.EqualFold(key, a) {
				found[item.Outfit] = struct{}{}
				break
			}
		}
	}
	if len(found) == 1 {
		for oid := range found {
			return oid
		}
	}
	if len(found) > 1 {
		return ""
	}
	// Unique name substring fallback (e.g. "风衣" -> "卡其风衣") for natural visual queries.
	if utf8.RuneCountInString(key) >= 2 {
		subFound := make(map[string]struct{})
		for _, item := range items {
			if item.OutfitName != "" && strings.Contains(strings.ToLower(item.OutfitName), key) {
				subFound[item.Outfit] = struct{}{}
			}
		}
		if len(subFound) == 1 {
			for oid := range subFound {
				return oid
			}
		}
	}
	return ""
}

// ResolveFromText extracts an explicit outfit condition from natural language.
// matched=true with outfit!="" means a unique visual outfit condition was found.
// unavailable=true means the text named a garment/outfit that is not uniquely available
// and must be a miss rather than silently falling back to another outfit.
func ResolveFromText(items []assets.Asset, text string) (outfit string, matched bool, unavailable bool) {
	if strings.TrimSpace(text) == "" {
		return "", false, false
	}
	type aliasMatch struct {
		size   int
		outfit string
	}
	var matches []aliasMatch
	lowText := strings.ToLower(text)
	for _, x := range items {
		if strings.TrimSpace(x.Outfit) == "" {
			continue
		}
		candidates := make([]string, 0, 2+len(x.Aliases))
		candidates = append(candidates, x.Outfit, x.OutfitName)
		candidates = append(candidates, x.Aliases...)
		for _, a := range candidates {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			runeLen := utf8.RuneCountInString(a)
			if runeLen < 2 {
				continue
			}
			if strings.Contains(lowText, strings.ToLower(a)) && !HasNegatedTerm(text, aliasNegationPrefixes, a, 4) {
				matches = append(matches, aliasMatch{size: runeLen, outfit: x.Outfit})
			}
		}
	}
	if len(matches) > 0 {
		longest := 0
		for _, m := range matches {
			if m.size > longest {
				longest = m.size
			}
		}
		ids := make(map[string]struct{})
		for _, m := range matches {
			if m.size == longest {
				ids[m.outfit] = struct{}{}
			}
		}
		if len(ids) != 1 {
			return "", false, true
		}
		for id := range ids {
			return id, true, false
		}
	}
	// Concrete garment nouns ("风衣", "睡衣", ...) may refer to a catalog outfit by
	// containing name even when the full outfit_name is not spoken verbatim.
	outfitKeywords := append(append([]string{}, specificGarments...), "睡衣", "居家服", "家居服")
	var keywordMatches []aliasMatch
	for _, kw := range outfitKeywords {
		lowKw := strings.ToLower(kw)
		if lowKw == "" || !strings.Contains(lowText, lowKw) {
			continue
		}
		if HasNegatedTerm(text, aliasNegationPrefixes, kw, 4) {
			continue
		}
		ids := make(map[string]struct{})
		for _, x := range items {
			if strings.TrimSpace(x.Outfit) == "" {
				continue
			}
			parts := append([]string{x.Outfit, x.OutfitName}, x.Aliases...)
			hay := strings.ToLower(strings.Join(parts, " "))
			if strings.Contains(hay, lowKw) {
				ids[x.Outfit] = struct{}{}
			}
		}
		for id := range ids {
			keywordMatches = append(keywordMatches, aliasMatch{size: utf8.RuneCountInString(lowKw), outfit: id})
		}
	}
	if len(keywordMatches) > 0 {
		longest := 0
		for _, m := range keywordMatches {
			if m.size > longest {
				longest = m.size
			}
		}
		ids := make(map[string]struct{})
		for _, m := range keywordMatches {
			if m.size == longest {
				ids[m.outfit] = struct{}{}
			}
		}
		if len(ids) != 1 {
			return "", true, true
		}
		for id := range ids {
			return id, true, false
		}
	}
	if hasPositiveSpecificGarment(text) {
		return "", true, true
	}
	return "", false, false
}

// Detect classifies natural-language text into "wardrobe", "wear", "try_on", or "daily".
// The legacy "wear" classification is retained solely so callers can return a recognizable
// no-op result; it must never modify life state.
func Detect(text string) string {
	if wardrobeDetectRe.MatchString(text) {
		return "wardrobe"
	}
	if wearDetectRe.MatchString(text) {
		return "wear"
	}
	if tryOnDetectRe.MatchString(text) {
		return "try_on"
	}
	return "daily"
}

type fittingEvent struct {
	At     float64
	Outfit string
	Path   string
}

func extractFittings(state map[string]any, now, window float64) []fittingEvent {
	if state == nil {
		return nil
	}
	rawList, ok := state["fittings"]
	if !ok || rawList == nil {
		return nil
	}
	var out []fittingEvent
	switch list := rawList.(type) {
	case []any:
		for _, elem := range list {
			m, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			at := toFloat64(m["at"])
			if at > now-window {
				outfit, _ := m["outfit"].(string)
				path, _ := m["path"].(string)
				out = append(out, fittingEvent{At: at, Outfit: outfit, Path: path})
			}
		}
	case []map[string]any:
		for _, m := range list {
			at := toFloat64(m["at"])
			if at > now-window {
				outfit, _ := m["outfit"].(string)
				path, _ := m["path"].(string)
				out = append(out, fittingEvent{At: at, Outfit: outfit, Path: path})
			}
		}
	}
	return out
}

// RecordPreview appends a confirmed try-on preview to state["fittings"] and marks last_mode = "try_on".
func RecordPreview(state map[string]any, now float64, outfit, path string, window float64) {
	history := extractFittings(state, now, window)
	events := make([]any, 0, len(history)+1)
	for _, e := range history {
		events = append(events, map[string]any{"at": e.At, "outfit": e.Outfit, "path": e.Path})
	}
	events = append(events, map[string]any{"at": now, "outfit": outfit, "path": path})
	state["fittings"] = events
	state["last_mode"] = "try_on"
}

// Evaluate runs pure visual wardrobe lookup / try-on preview selection.
// It never reads or writes life-state fields (daily_outfit, current_room, active_event,
// sticky_state, last_try_on_occasion) and never emits persona/mood prompts.
func Evaluate(
	state map[string]any,
	items []assets.Asset,
	slot, mode, hint, text string,
	now float64,
	cfg EvalConfig,
	allow, resend bool,
	occasion, sceneHint, characterID string,
	rng *rand.Rand,
) map[string]any {
	_ = slot
	if characterID != "" {
		targetCID := strings.TrimSpace(characterID)
		defaultCID := cfg.DefaultCharacterID
		if defaultCID == "" {
			defaultCID = assets.DefaultCharacterID
		}
		var filtered []assets.Asset
		for _, x := range items {
			cid := strings.TrimSpace(x.CharacterID)
			if cid == "" {
				cid = defaultCID
			}
			if cid == targetCID {
				filtered = append(filtered, x)
			}
		}
		items = filtered
	}

	var previews []assets.Asset
	for _, x := range items {
		if IsPreview(x) && !assets.IsEventAsset(x) && x.MediaType == "image" && x.SceneTag == "mirror" {
			previews = append(previews, x)
		}
	}
	sceneFilter := strings.TrimSpace(sceneHint)
	if sceneFilter != "" {
		sceneFilter = taxonomy.NormalizeSceneTag(sceneFilter, "")
	}
	scenePreviews := previews
	if sceneFilter != "" {
		scenePreviews = nil
		for _, x := range previews {
			if taxonomy.NormalizeSceneTag(x.SceneTag, "default") == sceneFilter {
				scenePreviews = append(scenePreviews, x)
			}
		}
	}

	tryOnMinutes := cfg.TryOnMinutes
	if tryOnMinutes <= 0 {
		tryOnMinutes = 120
	}
	limit := cfg.TryOnLimit
	if limit <= 0 {
		limit = 3
	}
	window := float64(tryOnMinutes * 60)
	history := extractFittings(state, now, window)
	count := len(history)
	remaining := limit - count
	if remaining < 0 {
		remaining = 0
	}
	quota := map[string]any{
		"attempt_count": count,
		"remaining":     remaining,
		"limit_reached": count >= limit,
	}

	// Material coverage across the whole catalog: counts describe photos, never willingness.
	dailyCounts := make(map[string]int)
	dailyNames := make(map[string]string)
	var dailyOrder []string
	dailyPhotoTotal := 0
	for _, x := range items {
		if !HasDailyPhoto(x) {
			continue
		}
		dailyPhotoTotal++
		if _, exists := dailyNames[x.Outfit]; !exists {
			dailyOrder = append(dailyOrder, x.Outfit)
			dailyNames[x.Outfit] = displayOutfitName(x)
		}
		dailyCounts[x.Outfit]++
	}
	tryOnCounts := make(map[string]int)
	for _, x := range previews {
		tryOnCounts[x.Outfit]++
	}
	tryOnOutfitTotal := 0
	for oid := range tryOnCounts {
		if strings.TrimSpace(oid) != "" {
			tryOnOutfitTotal++
		}
	}

	if mode == "wardrobe" {
		optionsMap := make(map[string]map[string]any)
		var optionOrder []string
		for _, x := range previews {
			oid := x.Outfit
			cat := ClassifyOutfit(x)
			name := displayOutfitName(x)
			if _, exists := optionsMap[oid]; !exists {
				optionOrder = append(optionOrder, oid)
			}
			optionsMap[oid] = map[string]any{
				"id":            oid,
				"name":          name,
				"is_lounge":     cat == "lounge",
				"occasion":      cat,
				"try_on_photos": tryOnCounts[oid],
				"daily_photos":  dailyCounts[oid],
				"has_daily":     dailyCounts[oid] > 0,
			}
		}
		// Keep daily-only outfits visible as catalog coverage too.
		for _, oid := range dailyOrder {
			if _, exists := optionsMap[oid]; exists {
				continue
			}
			first := assets.Asset{Outfit: oid, OutfitName: dailyNames[oid]}
			for _, x := range items {
				if x.Outfit == oid && HasDailyPhoto(x) {
					first = x
					break
				}
			}
			cat := ClassifyOutfit(first)
			optionOrder = append(optionOrder, oid)
			optionsMap[oid] = map[string]any{
				"id":            oid,
				"name":          dailyNames[oid],
				"is_lounge":     cat == "lounge",
				"occasion":      cat,
				"try_on_photos": tryOnCounts[oid],
				"daily_photos":  dailyCounts[oid],
				"has_daily":     dailyCounts[oid] > 0,
			}
		}
		outfitsList := make([]map[string]any, 0, len(optionOrder))
		for _, oid := range optionOrder {
			outfitsList = append(outfitsList, optionsMap[oid])
		}
		extra := cloneMap(quota)
		extra["outfits"] = outfitsList
		// Compatibility map: outfits covered by daily photo material. This is material
		// coverage, not a character ability or formal outfit selection.
		extra["wearable"] = dailyNames
		extra["material_coverage"] = map[string]any{
			"daily_photos":   dailyPhotoTotal,
			"try_on_outfits": tryOnOutfitTotal,
		}
		return Fact(mode, "wardrobe", extra)
	}

	// Legacy formal wear mode is a no-op; keep the response recognizable per old protocol.
	if mode == "wear" {
		return Fact("wear", "life_simulation_removed", map[string]any{
			"changes_daily_outfit": false,
		})
	}

	if mode == "try_on" && count >= limit && !resend {
		retryAfter := int(math.Floor(history[len(history)-limit].At + window - now + 0.999))
		if retryAfter < 1 {
			retryAfter = 1
		}
		extra := cloneMap(quota)
		extra["retry_after_seconds"] = retryAfter
		return Fact("try_on", "limit_reached", extra)
	}
	if mode == "try_on" && !resend && sceneFilter != "" && len(scenePreviews) == 0 {
		return Fact("try_on", "scene_unavailable", quota)
	}

	randomRequest := hint == "随机" || hint == "random" || hint == "换一件"
	if randomRequest {
		hint = ""
	}
	if hint == "这套" || hint == "上一套" || hint == "这套衣服" || hint == "刚才那套" {
		if len(history) == 0 {
			return Fact("try_on", "outfit_unavailable", quota)
		}
		hint = history[len(history)-1].Outfit
	}

	oid := ""
	if hint != "" {
		oid = Resolve(items, hint)
	}

	if hint == "" && !resend && !randomRequest {
		if matchedOutfit, matched, unavailable := ResolveFromText(items, text); matched {
			if unavailable || matchedOutfit == "" {
				return Fact(mode, "outfit_unavailable", quota)
			}
			if mode == "try_on" {
				oid = matchedOutfit
			}
		} else if mode == "try_on" {
			// Unknown specific garment nouns are honest misses; open requests proceed to pool.
			if hasPositiveSpecificGarment(text) {
				return Fact(mode, "outfit_unavailable", quota)
			}
			textInc, textExc := ResolveOccasionPreferences(occasion, text, "", "")
			if len(textInc) == 0 && len(textExc) == 0 {
				if specificTryOnRe.MatchString(text) && !openTryOnRe.MatchString(text) {
					return Fact(mode, "outfit_unavailable", quota)
				}
			}
		}
	}

	if mode != "try_on" {
		return Fact(mode, "outfit_unavailable", quota)
	}

	var pool []assets.Asset
	if resend {
		if len(history) > 0 {
			lastPath := history[len(history)-1].Path
			for _, x := range previews {
				if x.AbsPath == lastPath {
					pool = append(pool, x)
				}
			}
		}
	} else if hint != "" || oid != "" {
		for _, x := range scenePreviews {
			if x.Outfit == oid {
				pool = append(pool, x)
			}
		}
	} else {
		used := make(map[string]bool, len(history))
		for _, e := range history {
			used[e.Outfit] = true
		}
		for _, x := range scenePreviews {
			if !used[x.Outfit] {
				pool = append(pool, x)
			}
		}
		if len(pool) == 0 {
			pool = append(pool, scenePreviews...)
		}
		if len(history) > 0 {
			lastOutfit := history[len(history)-1].Outfit
			var diff []assets.Asset
			for _, x := range pool {
				if x.Outfit != lastOutfit {
					diff = append(diff, x)
				}
			}
			if len(diff) > 0 {
				pool = diff
			}
		}

		incOcc, excOcc := ResolveOccasionPreferences(occasion, text, sceneHint, slot)
		if len(excOcc) > 0 {
			var kept []assets.Asset
			for _, x := range pool {
				if !excOcc[ClassifyOutfit(x)] {
					kept = append(kept, x)
				}
			}
			pool = kept
			if len(pool) == 0 {
				for _, x := range scenePreviews {
					if !excOcc[ClassifyOutfit(x)] {
						pool = append(pool, x)
					}
				}
				if len(history) > 0 && len(pool) > 1 {
					lastOutfit := history[len(history)-1].Outfit
					var diff []assets.Asset
					for _, x := range pool {
						if x.Outfit != lastOutfit {
							diff = append(diff, x)
						}
					}
					if len(diff) > 0 {
						pool = diff
					}
				}
			}
		}
		if len(pool) > 0 && len(incOcc) > 0 {
			if incOcc["outing"] {
				outingPool := filterByOccasion(pool, "outing")
				if len(outingPool) == 0 {
					outingPool = filterExcludeOccasion(pool, "lounge")
				}
				if len(outingPool) > 0 {
					pool = outingPool
				}
			} else if incOcc["lounge"] {
				if loungePool := filterByOccasion(pool, "lounge"); len(loungePool) > 0 {
					pool = loungePool
				}
			} else if incOcc["casual"] {
				casualPool := filterByOccasion(pool, "casual")
				if len(casualPool) == 0 {
					casualPool = filterExcludeOccasion(pool, "lounge")
				}
				if len(casualPool) > 0 {
					pool = casualPool
				}
			}
		}
	}

	if len(pool) == 0 {
		return Fact("try_on", "outfit_unavailable", quota)
	}

	var pic assets.Asset
	if len(pool) == 1 {
		pic = pool[0]
	} else if rng != nil {
		pic = pool[rng.Intn(len(pool))]
	} else {
		pic = pool[rand.Intn(len(pool))]
	}

	n := count
	if allow && !resend {
		n++
	}
	remAfter := limit - n
	if remAfter < 0 {
		remAfter = 0
	}
	message := "已选择试穿照。"
	if resend {
		message = "已选择上一张试穿照用于重发。"
	}
	result := Fact("try_on", "preview", map[string]any{
		"outfit_id":     pic.Outfit,
		"resend":        resend,
		"attempt_count": n,
		"remaining":     remAfter,
		"limit_reached": false,
		"message":       message,
	})
	result["item_id"] = pic.ID
	result["scene_tag"] = "mirror"
	result["activity"] = pic.Activity
	result["room"] = pic.Room
	result["time_slot"] = pic.TimeSlot
	result["media_type"] = pic.MediaType
	result["should_send_image"] = allow
	if allow {
		result["media_path"] = pic.AbsPath
	} else {
		result["media_path"] = nil
	}
	return result
}

func filterByOccasion(pool []assets.Asset, target string) []assets.Asset {
	var out []assets.Asset
	for _, x := range pool {
		if ClassifyOutfit(x) == target {
			out = append(out, x)
		}
	}
	return out
}

func filterExcludeOccasion(pool []assets.Asset, excluded string) []assets.Asset {
	var out []assets.Asset
	for _, x := range pool {
		if ClassifyOutfit(x) != excluded {
			out = append(out, x)
		}
	}
	return out
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func toFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}
