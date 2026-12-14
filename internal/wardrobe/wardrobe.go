// Package wardrobe implements try-on intent detection, occasion filtering, unknown garment blocking, and fitting fatigue rules.
package wardrobe

import (
	"fmt"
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

// ResolveOccasionPreferences splits occasion intent into (include, exclude) sets.
func ResolveOccasionPreferences(occasion, text, sceneHint, slot string) (map[string]bool, map[string]bool) {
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
		if normScene == "bed" || slot == "late_night" {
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

// Wearable returns true if the asset represents a daily wearable outfit for the given slot.
func Wearable(item assets.Asset, slot string) bool {
	return !IsPreview(item) &&
		item.Mode != "reference" &&
		!assets.IsEventAsset(item) &&
		item.OutfitType == "daily" &&
		item.TimeSlot == slot &&
		item.Room == "home" &&
		item.MediaType == "image"
}

// Fact constructs a standard non-image wardrobe/state result map.
func Fact(state map[string]any, slot, mode, reason string, extra map[string]any) map[string]any {
	guidance := map[string]string{
		"fitting_request":    "本轮涉及试穿，画面以试穿工具返回的信息为准。",
		"limit_reached":      "本次不附图。按角色性格自然婉拒这次试穿，顺着话题聊，不约定下次时间。",
		"outfit_unavailable": "本次不附图。自然询问想看哪一款，不虚构换衣过程、故障或发图承诺。",
		"scene_unavailable":  "本次不附图。顺着最新聊的话题自然文字接话，严禁提及拍照失败、手机、相机、衣柜或不出画。",
	}
	promptCtx, ok := guidance[reason]
	if !ok {
		promptCtx = "本次不附图。" + reason
	}
	dailyOutfit, _ := state["daily_outfit"].(string)
	currentRoom, _ := state["current_room"].(string)
	if currentRoom == "" {
		currentRoom = "home"
	}
	res := map[string]any{
		"ok":                   true,
		"mode":                 mode,
		"reason":               reason,
		"should_send_image":    false,
		"is_sticky":            false,
		"daily_outfit":         dailyOutfit,
		"time_slot":            slot,
		"scene_tag":            "",
		"item_id":              "",
		"media_path":           nil,
		"raw_media_path":       nil,
		"media_type":           "image",
		"activity":             "",
		"room":                 currentRoom,
		"active_event":         state["active_event"],
		"prompt_context":       promptCtx,
		"changes_daily_outfit": false,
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
	return ""
}

// Detect classifies natural-language text into "wardrobe", "wear", "try_on", or "daily".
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

// Evaluate runs wardrobe/try_on/wear evaluation matching core/wardrobe.py:evaluate.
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
	fatigue := count
	if fatigue > 3 {
		fatigue = 3
	}
	quota := map[string]any{
		"attempt_count": count,
		"remaining":     remaining,
		"fatigue_level": fatigue,
		"limit_reached": count >= limit,
	}

	daily := make(map[string]string)
	var dailyOrder []string
	for _, x := range items {
		if Wearable(x, slot) {
			name := x.OutfitName
			if name == "" {
				name = x.Outfit
			}
			if _, exists := daily[x.Outfit]; !exists {
				dailyOrder = append(dailyOrder, x.Outfit)
			}
			daily[x.Outfit] = name
		}
	}
	mirrorIDs := make(map[string]bool)
	for _, x := range previews {
		mirrorIDs[x.Outfit] = true
	}
	var both []string
	for _, oid := range dailyOrder {
		if mirrorIDs[oid] {
			both = append(both, daily[oid])
		}
	}

	if mode == "wardrobe" {
		optionsMap := make(map[string]map[string]any)
		var optionOrder []string
		for _, x := range previews {
			oid := x.Outfit
			cat := ClassifyOutfit(x)
			name := x.OutfitName
			if name == "" {
				name = oid
			}
			if _, exists := optionsMap[oid]; !exists {
				optionOrder = append(optionOrder, oid)
			}
			_, canWear := daily[oid]
			optionsMap[oid] = map[string]any{
				"id":        oid,
				"name":      name,
				"can_wear":  canWear,
				"is_lounge": cat == "lounge",
				"occasion":  cat,
			}
		}
		outfitsList := make([]map[string]any, 0, len(optionOrder))
		var outingNames, loungeNames, allNames []string
		for _, oid := range optionOrder {
			opt := optionsMap[oid]
			outfitsList = append(outfitsList, opt)
			name := opt["name"].(string)
			allNames = append(allNames, name)
			if opt["is_lounge"].(bool) {
				loungeNames = append(loungeNames, name)
			} else {
				outingNames = append(outingNames, name)
			}
		}
		extra := cloneMap(quota)
		extra["outfits"] = outfitsList
		extra["wearable"] = daily
		result := Fact(state, slot, mode, "wardrobe", extra)

		var parts []string
		parts = append(parts, "本次不附图。")
		if len(outingNames) > 0 {
			parts = append(parts, "外出穿搭可试穿："+strings.Join(outingNames, "、")+"。")
		}
		if len(loungeNames) > 0 {
			parts = append(parts, "居家/睡衣可试穿："+strings.Join(loungeNames, "、")+"。")
		}
		if len(outingNames) == 0 && len(loungeNames) == 0 {
			parts = append(parts, "可试穿："+strings.Join(allNames, "、")+"。")
		}
		if len(both) > 0 && count < limit {
			parts = append(parts, "可以先展示再选作今天穿搭的有"+strings.Join(both, "、")+"。")
		}
		if len(dailyOrder) > 0 {
			dailyNames := make([]string, 0, len(dailyOrder))
			for _, oid := range dailyOrder {
				dailyNames = append(dailyNames, daily[oid])
			}
			parts = append(parts, "日常可选"+strings.Join(dailyNames, "、")+"。只回答所问，不主动承诺拍照。")
		}
		result["prompt_context"] = strings.Join(parts, "")
		return result
	}

	if mode == "try_on" && count >= limit && !resend {
		retryAfter := int(math.Floor(history[len(history)-limit].At + window - now + 0.999))
		if retryAfter < 1 {
			retryAfter = 1
		}
		extra := cloneMap(quota)
		extra["retry_after_seconds"] = retryAfter
		return Fact(state, slot, mode, "limit_reached", extra)
	}

	randomRequest := hint == "随机" || hint == "random" || hint == "换一件"
	if randomRequest {
		hint = ""
	}
	if hint == "这套" || hint == "上一套" || hint == "这套衣服" || hint == "刚才那套" ||
		(mode == "wear" && hint == "" && strings.Contains(text, "这套")) {
		if len(history) == 0 {
			return Fact(state, slot, mode, "outfit_unavailable", quota)
		}
		hint = history[len(history)-1].Outfit
	}

	oid := ""
	if hint != "" {
		oid = Resolve(items, hint)
	}

	if hint == "" && !resend && !randomRequest {
		type aliasMatch struct {
			size   int
			outfit string
		}
		var matches []aliasMatch
		lowText := strings.ToLower(text)
		for _, x := range items {
			candidates := make([]string, 0, 1+len(x.Aliases))
			candidates = append(candidates, x.Outfit)
			candidates = append(candidates, x.Aliases...)
			for _, a := range candidates {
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
				return Fact(state, slot, mode, "outfit_unavailable", quota)
			}
			for id := range ids {
				oid = id
			}
		} else if mode == "wear" && len(history) > 0 && text == "" {
			oid = history[len(history)-1].Outfit
		} else if mode == "try_on" {
			// Priority 2: explicit unknown garment noun -> honest outfit_unavailable.
			if hasPositiveSpecificGarment(text) {
				return Fact(state, slot, mode, "outfit_unavailable", quota)
			}
			// Priority 3: occasion / exclusion preference -> proceed to filtered pool.
			textInc, textExc := ResolveOccasionPreferences(occasion, text, "", "")
			if len(textInc) == 0 && len(textExc) == 0 {
				// Priority 4 vs unknown specific description: open requests proceed, specific unknowns reject.
				if specificTryOnRe.MatchString(text) && !openTryOnRe.MatchString(text) {
					return Fact(state, slot, mode, "outfit_unavailable", quota)
				}
			}
		}
	}

	if mode == "wear" {
		dailyName, isDaily := daily[oid]
		if !isDaily {
			result := Fact(state, slot, mode, "outfit_unavailable", nil)
			if mirrorIDs[oid] {
				ctx := "本次不附图。接住对方的喜欢，按角色偏好自然表达今天想穿别的。不描述尝试失败，不编造故障，不宣称已选定。"
				if len(both) > 0 && count < limit {
					ctx += "若提议先看再决定，只从这些款式选：" + strings.Join(both, "、") + "。"
				} else {
					ctx += "聊当下的穿搭感受，不主动提议再试或拍照。"
				}
				result["prompt_context"] = ctx
			}
			return result
		}
		result := Fact(state, slot, mode, "outfit_selected", map[string]any{"outfit_id": oid})
		if allow {
			prevDaily, _ := state["daily_outfit"].(string)
			changed := prevDaily != oid
			result["changes_daily_outfit"] = changed
			if changed {
				state["daily_outfit"] = oid
				state["sticky_state"] = nil
				state["current_room"] = "home"
				state["last_mode"] = "daily"
			}
			result["daily_outfit"] = oid
			result["prompt_context"] = fmt.Sprintf("本次不附图。今天选定了%s。", dailyName)
		} else {
			result["reason"] = "not_applied"
		}
		return result
	}

	// mode == "try_on"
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
		for _, x := range previews {
			if x.Outfit == oid {
				pool = append(pool, x)
			}
		}
	} else {
		used := make(map[string]bool, len(history))
		for _, e := range history {
			used[e.Outfit] = true
		}
		for _, x := range previews {
			if !used[x.Outfit] {
				pool = append(pool, x)
			}
		}
		if len(pool) == 0 {
			pool = append(pool, previews...)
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
		if len(incOcc) == 0 && len(excOcc) == 0 && len(history) > 0 {
			if rawRem, ok := state["last_try_on_occasion"].(string); ok {
				if rem, ok := occasionAliases[strings.ToLower(strings.TrimSpace(rawRem))]; ok {
					incOcc[rem] = true
				}
			}
		}
		if len(excOcc) > 0 {
			var kept []assets.Asset
			for _, x := range pool {
				if !excOcc[ClassifyOutfit(x)] {
					kept = append(kept, x)
				}
			}
			pool = kept
			if len(pool) == 0 {
				for _, x := range previews {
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

		primaryOccasion := ""
		for _, o := range []string{"outing", "lounge", "casual"} {
			if incOcc[o] {
				primaryOccasion = o
				break
			}
		}
		if primaryOccasion == "" && excOcc["lounge"] && !excOcc["outing"] {
			primaryOccasion = "outing"
		}
		if primaryOccasion != "" && allow {
			state["last_try_on_occasion"] = primaryOccasion
		}
	}

	if len(pool) == 0 {
		result := Fact(state, slot, mode, "outfit_unavailable", quota)
		if !resend {
			if dailyName, ok := daily[oid]; ok {
				result["prompt_context"] = fmt.Sprintf(
					"本次不附图。可以聊聊%s，问对方今天想不想选它。不声称已换上，不编造故障或承诺试拍。",
					dailyName,
				)
			}
		}
		return result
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
	var context string
	if !allow {
		context = "本次不附图。自然接话，不声称已经拍照或发图。"
	} else if resend {
		context = "重发之前的试穿照，沿用原来的画面。" + pic.Activity
	} else {
		var mood string
		switch n {
		case 1:
			mood = "可以期待对方的评价。"
		case 2:
			mood = "可以轻松调侃或比较两套的风格。"
		default:
			mood = "可以稍显疲惫，也可以继续聊衣服本身。"
		}
		context = fmt.Sprintf(
			"%s 围绕眼前的穿搭和对方的话自然互动。%s语气随角色和上下文自由选择，不主动安排后续，也不提前拒绝未提出的请求。",
			pic.Activity, mood,
		)
	}

	remAfter := limit - n
	if remAfter < 0 {
		remAfter = 0
	}
	fatAfter := n
	if fatAfter > 3 {
		fatAfter = 3
	}
	result := Fact(state, slot, mode, "preview", map[string]any{
		"outfit_id":     pic.Outfit,
		"resend":        resend,
		"attempt_count": n,
		"remaining":     remAfter,
		"fatigue_level": fatAfter,
		"limit_reached": false,
	})
	result["item_id"] = pic.ID
	result["scene_tag"] = "mirror"
	result["activity"] = pic.Activity
	result["room"] = pic.Room
	result["should_send_image"] = allow
	if allow {
		result["media_path"] = pic.AbsPath
	} else {
		result["media_path"] = nil
	}
	result["prompt_context"] = context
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
