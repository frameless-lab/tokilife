package assets

import (
	"math/rand"
	"strings"
)

// IsChibi returns true if an asset is a chibi/Q-version asset.
func IsChibi(item Asset) bool {
	if strings.HasPrefix(strings.ToLower(item.Outfit), "chibi_") {
		return true
	}
	for _, t := range item.Tags {
		if strings.EqualFold(t, "chibi") {
			return true
		}
	}
	return false
}

// IsGIF returns true if an asset is a GIF animation.
func IsGIF(item Asset) bool {
	return item.MediaType == "gif" || strings.HasSuffix(strings.ToLower(item.RelPath), ".gif")
}

// MatchesAssetKeywords returns true if userText contains any keyword configured on this asset.
func MatchesAssetKeywords(item Asset, userText string) bool {
	textLow := strings.ToLower(strings.TrimSpace(userText))
	if textLow == "" {
		return false
	}
	for _, kw := range item.Keywords {
		k := strings.ToLower(strings.TrimSpace(kw))
		if k != "" && strings.Contains(textLow, k) {
			return true
		}
	}
	return false
}

// IsEventAsset returns true if an asset belongs to a guest visit or special event pool.
func IsEventAsset(item Asset) bool {
	return len(item.Guests) > 0 || item.EventTag != ""
}

// FilterEventAssets returns assets matching the specified event_tag, guests, room, and/or time_slot.
func FilterEventAssets(items []Asset, eventTag string, guests []string, room, timeSlot string) []Asset {
	guestSet := make(map[string]struct{}, len(guests))
	for _, g := range guests {
		if cleaned := strings.TrimSpace(g); cleaned != "" {
			guestSet[cleaned] = struct{}{}
		}
	}
	var matched []Asset
	for _, it := range items {
		if !IsEventAsset(it) {
			continue
		}
		if eventTag != "" && it.EventTag != eventTag {
			continue
		}
		if len(guestSet) > 0 {
			hasOverlap := false
			for _, g := range it.Guests {
				if _, ok := guestSet[g]; ok {
					hasOverlap = true
					break
				}
			}
			if !hasOverlap {
				continue
			}
		}
		if room != "" && it.Room != room {
			continue
		}
		if timeSlot != "" && it.TimeSlot != timeSlot {
			continue
		}
		matched = append(matched, it)
	}
	return matched
}

// SamePhotoSetup checks whether two assets share the same room/time_slot/outfit/scene_tag/media_type/event/guests/chibi setup.
func SamePhotoSetup(item, anchor Asset) bool {
	if item.Room != anchor.Room ||
		item.TimeSlot != anchor.TimeSlot ||
		item.Outfit != anchor.Outfit ||
		item.SceneTag != anchor.SceneTag ||
		item.MediaType != anchor.MediaType ||
		item.EventTag != anchor.EventTag {
		return false
	}
	if !stringSetEqual(item.Guests, anchor.Guests) || IsChibi(item) != IsChibi(anchor) {
		return false
	}
	anchorScene := anchor.SceneTag
	if anchorScene == "" {
		anchorScene = "default"
	}
	if anchorScene == "default" {
		return anchor.Activity != "" && item.Activity == anchor.Activity
	}
	return true
}

func stringSetEqual(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	sa := make(map[string]struct{}, len(a))
	for _, s := range a {
		sa[s] = struct{}{}
	}
	sb := make(map[string]struct{}, len(b))
	for _, s := range b {
		sb[s] = struct{}{}
	}
	if len(sa) != len(sb) {
		return false
	}
	for k := range sa {
		if _, ok := sb[k]; !ok {
			return false
		}
	}
	return true
}

func pickRandomAsset(pool []Asset, rng *rand.Rand) Asset {
	if len(pool) == 1 {
		return pool[0]
	}
	if rng != nil {
		return pool[rng.Intn(len(pool))]
	}
	return pool[rand.Intn(len(pool))]
}

// PickCompanionPhoto stays in the same shot setup without cross-scene fallback.
func PickCompanionPhoto(items []Asset, anchor Asset, sentPaths, recentPaths []string, rng *rand.Rand) *Asset {
	sentSet := toSet(sentPaths)
	recentSet := toSet(recentPaths)

	var candidates []Asset
	for _, item := range items {
		if _, sent := sentSet[item.AbsPath]; sent {
			continue
		}
		if item.ID == anchor.ID {
			continue
		}
		if SamePhotoSetup(item, anchor) {
			candidates = append(candidates, item)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	var fresh []Asset
	for _, item := range candidates {
		if _, rec := recentSet[item.AbsPath]; !rec {
			fresh = append(fresh, item)
		}
	}
	pool := fresh
	if len(pool) == 0 {
		pool = candidates
	}
	picked := pickRandomAsset(pool, rng)
	return &picked
}

// PickOptions holds all parameters for PickAsset.
type PickOptions struct {
	Room                   string
	TimeSlot               string
	DailyOutfit            string
	CharacterID            string
	RecentPaths            []string
	RecentSceneTags        []string
	PreferChibi            bool
	PreferGIF              bool
	PreferPhoto            bool
	SceneHint              string
	OutfitHint             string
	SoftGIF                bool
	ExcludeItemID          string
	AllowCrossRoomFallback bool
	ActiveEventTag         string
	ActiveGuests           []string
	UserText               string
	RNG                    *rand.Rand
}

func pickFromTiers(tiers [][]Asset, recentSet map[string]struct{}, recentSceneTags []string, rng *rand.Rand) *Asset {
	var tier []Asset
	for _, t := range tiers {
		if len(t) > 0 {
			tier = t
			break
		}
	}
	if len(tier) == 0 {
		return nil
	}

	lastTag := ""
	if len(recentSceneTags) > 0 {
		lastTag = recentSceneTags[len(recentSceneTags)-1]
	}
	recentTagSet := make(map[string]struct{})
	start := len(recentSceneTags) - 2
	if start < 0 {
		start = 0
	}
	for _, t := range recentSceneTags[start:] {
		if t != "" {
			recentTagSet[t] = struct{}{}
		}
	}

	var fresh []Asset
	for _, it := range tier {
		if _, rec := recentSet[it.AbsPath]; !rec {
			fresh = append(fresh, it)
		}
	}
	pool := fresh
	if len(pool) == 0 {
		pool = tier
	}

	var unseen, different []Asset
	for _, it := range pool {
		st := it.SceneTag
		if st == "" {
			st = "default"
		}
		if _, seen := recentTagSet[st]; !seen {
			unseen = append(unseen, it)
		}
		if st != lastTag {
			different = append(different, it)
		}
	}
	if len(unseen) > 0 {
		picked := pickRandomAsset(unseen, rng)
		return &picked
	}
	if len(different) > 0 {
		picked := pickRandomAsset(different, rng)
		return &picked
	}
	picked := pickRandomAsset(pool, rng)
	return &picked
}

// PickAsset selects an asset using 3-tier progressive fallback with strict normal/event pool isolation.
func PickAsset(items []Asset, opts PickOptions) *Asset {
	if opts.CharacterID != "" {
		targetCID := strings.TrimSpace(opts.CharacterID)
		filtered := make([]Asset, 0, len(items))
		for _, it := range items {
			cid := strings.TrimSpace(it.CharacterID)
			if cid == "" {
				cid = DefaultCharacterID
			}
			if cid == targetCID {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	if len(items) == 0 {
		return nil
	}

	recentSet := toSet(opts.RecentPaths)
	sceneHistory := cleanStrings(opts.RecentSceneTags)
	hasActiveEvent := opts.ActiveEventTag != "" || len(opts.ActiveGuests) > 0

	var pool []Asset
	if hasActiveEvent {
		pool = FilterEventAssets(items, opts.ActiveEventTag, opts.ActiveGuests, "", "")
		if len(pool) == 0 && opts.ActiveEventTag != "" {
			pool = FilterEventAssets(items, opts.ActiveEventTag, nil, "", "")
		}
	} else {
		for _, it := range items {
			if !IsEventAsset(it) {
				pool = append(pool, it)
			}
		}
	}

	// Exclude try_on and reference assets.
	var dailyPool []Asset
	for _, it := range pool {
		if it.Mode == "try_on" || it.Mode == "reference" || it.OutfitType == "try_on_only" || hasTag(it, "try_on") {
			continue
		}
		dailyPool = append(dailyPool, it)
	}
	pool = dailyPool
	if len(pool) == 0 {
		return nil
	}

	var roomPool []Asset
	for _, it := range pool {
		if it.Room == opts.Room {
			roomPool = append(roomPool, it)
		}
	}
	if len(roomPool) == 0 && opts.AllowCrossRoomFallback {
		roomPool = pool
	}
	if len(roomPool) == 0 {
		return nil
	}

	var matchingSlot, matchingOutfit []Asset
	for _, it := range roomPool {
		if it.TimeSlot == opts.TimeSlot {
			matchingSlot = append(matchingSlot, it)
			if it.Outfit == opts.DailyOutfit {
				matchingOutfit = append(matchingOutfit, it)
			}
		}
	}
	if !opts.PreferChibi && !hasActiveEvent {
		if len(matchingOutfit) > 0 {
			roomPool = matchingOutfit
		} else if len(matchingSlot) > 0 {
			roomPool = matchingSlot
		}
	}

	hasGIFInMatchingOutfit := false
	for _, it := range matchingOutfit {
		if IsGIF(it) {
			hasGIFInMatchingOutfit = true
			break
		}
	}
	if opts.PreferPhoto && !(opts.SoftGIF && hasGIFInMatchingOutfit) {
		var nonGIF []Asset
		for _, it := range roomPool {
			if !IsGIF(it) {
				nonGIF = append(nonGIF, it)
			}
		}
		if len(nonGIF) > 0 {
			roomPool = nonGIF
		}
	}
	if opts.ExcludeItemID != "" {
		var without []Asset
		for _, it := range roomPool {
			if it.ID != opts.ExcludeItemID {
				without = append(without, it)
			}
		}
		if len(without) > 0 {
			roomPool = without
		}
	}

	var intentTiers [][]Asset

	if opts.UserText != "" {
		var kwHits []Asset
		for _, it := range roomPool {
			if MatchesAssetKeywords(it, opts.UserText) {
				kwHits = append(kwHits, it)
			}
		}
		if len(kwHits) > 0 {
			if opts.PreferGIF {
				var kwGIFSlot []Asset
				for _, it := range kwHits {
					if IsGIF(it) && it.TimeSlot == opts.TimeSlot {
						kwGIFSlot = append(kwGIFSlot, it)
					}
				}
				intentTiers = append(intentTiers, kwGIFSlot)
			}
			var kwSlot []Asset
			for _, it := range kwHits {
				if it.TimeSlot == opts.TimeSlot {
					kwSlot = append(kwSlot, it)
				}
			}
			intentTiers = append(intentTiers, kwSlot, kwHits)
		}
	}

	if opts.PreferGIF {
		var gifSlot, gifAll []Asset
		for _, it := range roomPool {
			if IsGIF(it) {
				gifAll = append(gifAll, it)
				if it.TimeSlot == opts.TimeSlot {
					gifSlot = append(gifSlot, it)
				}
			}
		}
		intentTiers = append(intentTiers, gifSlot, gifAll)
	}
	if opts.PreferChibi {
		var chibiSlot, chibiAll []Asset
		for _, it := range roomPool {
			if IsChibi(it) {
				chibiAll = append(chibiAll, it)
				if it.TimeSlot == opts.TimeSlot {
					chibiSlot = append(chibiSlot, it)
				}
			}
		}
		intentTiers = append(intentTiers, chibiSlot, chibiAll)
	}

	if opts.PreferChibi || hasActiveEvent {
		var slotOutfit, slotOnly []Asset
		for _, it := range roomPool {
			if it.TimeSlot == opts.TimeSlot {
				slotOnly = append(slotOnly, it)
				if it.Outfit == opts.DailyOutfit {
					slotOutfit = append(slotOutfit, it)
				}
			}
		}
		intentTiers = append(intentTiers, slotOutfit, slotOnly)
	}

	tiers := append(intentTiers, roomPool)

	if opts.SceneHint != "" || opts.OutfitHint != "" || opts.SoftGIF {
		var firstTier []Asset
		for _, t := range tiers {
			if len(t) > 0 {
				firstTier = t
				break
			}
		}
		var candidates []Asset
		for _, it := range firstTier {
			if it.TimeSlot == opts.TimeSlot && it.Outfit == opts.DailyOutfit {
				candidates = append(candidates, it)
			}
		}
		if opts.SoftGIF {
			var gifs []Asset
			for _, it := range candidates {
				if IsGIF(it) {
					gifs = append(gifs, it)
				}
			}
			if len(gifs) > 0 {
				candidates = gifs
			}
		}
		if opts.SceneHint != "" {
			var matched []Asset
			for _, it := range candidates {
				if it.SceneTag == opts.SceneHint {
					matched = append(matched, it)
				}
			}
			if len(matched) > 0 {
				candidates = matched
			}
		}
		if opts.OutfitHint != "" {
			var matched []Asset
			for _, it := range candidates {
				if it.Outfit == opts.OutfitHint {
					matched = append(matched, it)
				}
			}
			if len(matched) > 0 {
				candidates = matched
			}
		}
		if len(candidates) > 0 {
			tiers = [][]Asset{candidates}
		}
	}

	return pickFromTiers(tiers, recentSet, sceneHistory, opts.RNG)
}

func hasTag(it Asset, target string) bool {
	for _, t := range it.Tags {
		if t == target {
			return true
		}
	}
	return false
}

func toSet(items []string) map[string]struct{} {
	s := make(map[string]struct{}, len(items))
	for _, v := range items {
		s[v] = struct{}{}
	}
	return s
}
