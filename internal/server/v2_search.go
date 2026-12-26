package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

type v2SearchCriteria struct {
	SceneTag  *string  `json:"scene_tag,omitempty"`
	Room      *string  `json:"room,omitempty"`
	TimeSlot  *string  `json:"time_slot,omitempty"`
	OutfitID  *string  `json:"outfit_id,omitempty"`
	View      *string  `json:"view,omitempty"`
	MediaType *string  `json:"media_type,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Keywords  []string `json:"keywords,omitempty"`
}

type v2RecallBody struct {
	DeliveryID *string           `json:"delivery_id,omitempty"`
	Latest     *bool             `json:"latest,omitempty"`
	Clues      *v2SearchCriteria `json:"clues,omitempty"`
	VersionID  *string           `json:"version_id,omitempty"`
}

type v2SearchBody struct {
	SessionRef        *string           `json:"session_ref,omitempty"`
	Must              *v2SearchCriteria `json:"must,omitempty"`
	Prefer            *v2SearchCriteria `json:"prefer,omitempty"`
	History           *string           `json:"history,omitempty"`
	Purpose           *string           `json:"purpose,omitempty"`
	Limit             *int              `json:"limit,omitempty"`
	Cursor            *string           `json:"cursor,omitempty"`
	AllowAlternatives *bool             `json:"allow_alternatives,omitempty"`
	Recall            *v2RecallBody     `json:"recall,omitempty"`
	VersionID         *string           `json:"version_id,omitempty"`
}

type normalizedCriteria struct {
	SceneTag  string   `json:"scene_tag,omitempty"`
	Room      string   `json:"room,omitempty"`
	TimeSlot  string   `json:"time_slot,omitempty"`
	OutfitID  string   `json:"outfit_id,omitempty"`
	View      string   `json:"view,omitempty"`
	MediaType string   `json:"media_type,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Keywords  []string `json:"keywords,omitempty"`
}

func normalizeCriteria(c *v2SearchCriteria, prefix string) (*normalizedCriteria, *v2RequestError) {
	if c == nil {
		return nil, nil
	}
	out := &normalizedCriteria{}
	strField := func(p *string, field string, maxLen int) (string, *v2RequestError) {
		if p == nil {
			return "", nil
		}
		v := strings.TrimSpace(*p)
		if v == "" || len(v) > maxLen || strings.ContainsRune(v, '\x00') {
			return "", requestErr(http.StatusUnprocessableEntity, "invalid_argument", field, "must be a nonempty bounded string")
		}
		return v, nil
	}
	var rerr *v2RequestError
	if out.SceneTag, rerr = strField(c.SceneTag, prefix+".scene_tag", 128); rerr != nil {
		return nil, rerr
	}
	if out.Room, rerr = strField(c.Room, prefix+".room", 128); rerr != nil {
		return nil, rerr
	}
	if out.TimeSlot, rerr = strField(c.TimeSlot, prefix+".time_slot", 128); rerr != nil {
		return nil, rerr
	}
	if out.OutfitID, rerr = strField(c.OutfitID, prefix+".outfit_id", 128); rerr != nil {
		return nil, rerr
	}
	if out.View, rerr = strField(c.View, prefix+".view", 16); rerr != nil {
		return nil, rerr
	}
	if out.View != "" && out.View != "mirror" && out.View != "selfie" && out.View != "pov" {
		return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".view", "must be mirror, selfie or pov")
	}
	if out.MediaType, rerr = strField(c.MediaType, prefix+".media_type", 16); rerr != nil {
		return nil, rerr
	}
	if out.MediaType != "" && out.MediaType != "image" && out.MediaType != "gif" {
		return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".media_type", "must be image or gif")
	}
	if len(c.Tags) > 0 {
		if len(c.Tags) > 20 {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".tags", "too many tags")
		}
		seen := map[string]struct{}{}
		for _, raw := range c.Tags {
			t := strings.TrimSpace(raw)
			if t == "" || len(t) > 64 || strings.ContainsRune(t, '\x00') {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".tags", "invalid tag")
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			out.Tags = append(out.Tags, t)
		}
		sort.Strings(out.Tags)
	}
	if len(c.Keywords) > 0 {
		if len(c.Keywords) > 20 {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".keywords", "too many keywords")
		}
		seen := map[string]struct{}{}
		for _, raw := range c.Keywords {
			k := strings.TrimSpace(raw)
			if k == "" || len(k) > 128 || strings.ContainsRune(k, '\x00') {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", prefix+".keywords", "invalid keyword")
			}
			lower := strings.ToLower(k)
			if _, ok := seen[lower]; ok {
				continue
			}
			seen[lower] = struct{}{}
			out.Keywords = append(out.Keywords, k)
		}
	}
	return out, nil
}

type v2SearchQuery struct {
	SessionRef        string
	AlbumID           string
	Principal         string
	Purpose           string
	History           string
	Limit             int
	AllowAlternatives bool
	Must              *normalizedCriteria
	Prefer            *normalizedCriteria
	Recall            *v2RecallBody
	RecallClues       *normalizedCriteria
	VersionID         string
}

func parseSearchQuery(body *v2SearchBody, albumID, principal string) (*v2SearchQuery, *v2RequestError) {
	q := &v2SearchQuery{AlbumID: albumID, Principal: principal, Purpose: "daily", History: "any", Limit: 3}
	if body.SessionRef != nil {
		ref, ok := validOpaqueDeliveryString(strings.TrimSpace(*body.SessionRef), 256, true)
		if !ok || ref == "" {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "session_ref", "invalid session reference")
		}
		q.SessionRef = ref
	}
	if body.Purpose != nil {
		p := strings.TrimSpace(*body.Purpose)
		if p != "daily" && p != "try_on" {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "purpose", "must be daily or try_on")
		}
		q.Purpose = p
	}
	if body.History != nil {
		h := strings.TrimSpace(*body.History)
		if h != "any" && h != "unshared" && h != "shared" {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "history", "must be any, unshared or shared")
		}
		q.History = h
	}
	if body.Limit != nil {
		if *body.Limit < 1 || *body.Limit > 10 {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "limit", "must be between 1 and 10")
		}
		q.Limit = *body.Limit
	}
	if body.AllowAlternatives != nil {
		q.AllowAlternatives = *body.AllowAlternatives
	}
	var rerr *v2RequestError
	if q.Must, rerr = normalizeCriteria(body.Must, "must"); rerr != nil {
		return nil, rerr
	}
	if q.Prefer, rerr = normalizeCriteria(body.Prefer, "prefer"); rerr != nil {
		return nil, rerr
	}
	if body.Recall != nil {
		rec := body.Recall
		if rec.DeliveryID != nil {
			id := strings.TrimSpace(*rec.DeliveryID)
			if id == "" || len(id) > 128 || strings.ContainsAny(id, " /\x00") {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "recall.delivery_id", "invalid delivery id")
			}
			rec.DeliveryID = &id
		}
		if rec.VersionID != nil {
			vid := strings.TrimSpace(*rec.VersionID)
			if vid == "" || len(vid) > 128 || strings.ContainsAny(vid, " /\x00") {
				return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "recall.version_id", "invalid version id")
			}
			rec.VersionID = &vid
		}
		cluesProvided := rec.Clues != nil
		if rec.Clues != nil {
			clues, cerr := normalizeCriteria(rec.Clues, "recall.clues")
			if cerr != nil {
				return nil, cerr
			}
			q.RecallClues = clues
		}
		locators := 0
		if rec.DeliveryID != nil {
			locators++
		}
		if rec.Latest != nil && *rec.Latest {
			locators++
		}
		if rec.VersionID != nil {
			locators++
		}
		if cluesProvided {
			locators++
		}
		if locators > 1 {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "recall", "choose one of delivery_id, latest, version_id or clues")
		}
		rec.Clues = nil
		q.Recall = rec
	}
	if body.VersionID != nil {
		vid := strings.TrimSpace(*body.VersionID)
		if vid == "" || len(vid) > 128 || strings.ContainsAny(vid, " /\x00") {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "version_id", "invalid version id")
		}
		if q.Recall != nil && q.Recall.VersionID != nil && *q.Recall.VersionID != vid {
			return nil, requestErr(http.StatusUnprocessableEntity, "invalid_argument", "version_id", "conflicting version ids")
		}
		q.VersionID = vid
	}
	if q.Recall != nil && q.Recall.VersionID != nil {
		q.VersionID = *q.Recall.VersionID
	}
	return q, nil
}

var chineseActionPrefixes = []string{
	"正在", "想要", "想看", "一张", "拿着", "端着", "举着", "捧着", "穿着", "戴着", "盖着",
	"坐在", "躺在", "靠在", "站在", "看着", "拍了", "喝着", "吃着", "抱着", "提着",
	"喝", "吃", "拿", "端", "举", "捧", "穿", "戴", "盖", "坐", "躺", "靠", "站", "看", "拍", "抱", "提", "在",
}

func isKeywordSeparator(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case ',', '，', '、', '·', '/', '|', ';', '；', '+', '-', '_', '（', '）', '(', ')', '：', ':', '。', '！', '!', '？', '?':
		return true
	}
	return false
}

func splitKeywordTokens(raw string) []string {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(raw)), isKeywordSeparator)
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func corpusContains(summaryLower string, tagsLower []string, needle string) bool {
	if needle == "" {
		return false
	}
	if strings.Contains(summaryLower, needle) {
		return true
	}
	for _, t := range tagsLower {
		if strings.Contains(t, needle) {
			return true
		}
	}
	return false
}

func stripChineseActionPrefix(token string) string {
	for _, prefix := range chineseActionPrefixes {
		if strings.HasPrefix(token, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(token, prefix))
			if utf8.RuneCountInString(rest) >= 2 {
				return rest
			}
		}
	}
	return ""
}

// scoreSingleKeyword evaluates one search keyword against an asset's summary
// and tags. It supports exact match, multi-word splitting on spaces/punctuation,
// Chinese action-verb prefix stripping (e.g. "喝热饮" -> "热饮"), reverse tag
// containment, and lightweight beverage/cup clue fallback.
func scoreSingleKeyword(summaryLower string, tagsLower []string, rawKeyword string) (bool, int) {
	needle := strings.ToLower(strings.TrimSpace(rawKeyword))
	if needle == "" {
		return false, 0
	}
	if corpusContains(summaryLower, tagsLower, needle) {
		return true, 10
	}
	tokens := splitKeywordTokens(needle)
	if len(tokens) == 0 {
		return false, 0
	}
	totalScore := 0
	matchedTokens := 0
	for _, tok := range tokens {
		tokScore := 0
		if corpusContains(summaryLower, tagsLower, tok) {
			tokScore = 6
		} else if hasCJK(tok) {
			if stripped := stripChineseActionPrefix(tok); stripped != "" && corpusContains(summaryLower, tagsLower, stripped) {
				tokScore = 5
			}
			if tokScore == 0 {
				for _, t := range tagsLower {
					if utf8.RuneCountInString(t) >= 2 && hasCJK(t) && strings.Contains(tok, t) {
						tokScore = 4
						break
					}
				}
			}
			// Beverage/drinking phrase tolerance: e.g. "喝热饮" can match assets tagged "杯"/"热饮"/"咖啡"/"奶茶".
			if tokScore == 0 && (strings.Contains(tok, "热饮") || strings.Contains(tok, "喝") || strings.Contains(tok, "饮") || strings.Contains(tok, "咖啡") || strings.Contains(tok, "奶茶") || strings.Contains(tok, "茶")) {
				for _, clue := range []string{"热饮", "咖啡", "奶茶", "杯子", "马克杯", "举杯", "杯"} {
					if corpusContains(summaryLower, tagsLower, clue) {
						tokScore = 2
						break
					}
				}
			}
		}
		if tokScore > 0 {
			matchedTokens++
			totalScore += tokScore
		}
	}
	if matchedTokens == 0 {
		return false, 0
	}
	if matchedTokens == len(tokens) && len(tokens) > 1 {
		totalScore += 4
	}
	return true, totalScore
}

// evaluateCriteria returns whether every criterion is proven by the asset,
// the objective evidence matched, the missing descriptors and whether any
// required condition was unknown rather than explicitly contradicted.
func evaluateCriteria(a *v2store.AssetRow, c *normalizedCriteria) (matched []string, missing []string, satisfied bool, unknown bool) {
	matched, missing, satisfied, unknown, _ = evaluateCriteriaScored(a, c)
	return matched, missing, satisfied, unknown
}

func evaluateCriteriaScored(a *v2store.AssetRow, c *normalizedCriteria) (matched []string, missing []string, satisfied bool, unknown bool, keywordScore int) {
	matched = []string{}
	missing = []string{}
	if c == nil {
		return matched, missing, true, false, 0
	}
	checkScalar := func(field, want string, actual string, present bool) {
		if want == "" {
			return
		}
		if !present || strings.TrimSpace(actual) == "" {
			unknown = true
			missing = append(missing, field+":"+want)
			return
		}
		if actual == want {
			matched = append(matched, actual)
		} else {
			missing = append(missing, field+":"+want)
		}
	}
	checkScalar("scene_tag", c.SceneTag, a.SceneTag.String, a.SceneTag.Valid)
	checkScalar("room", c.Room, a.Room.String, a.Room.Valid)
	checkScalar("time_slot", c.TimeSlot, a.TimeSlot.String, a.TimeSlot.Valid)
	checkScalar("outfit_id", c.OutfitID, a.OutfitID.String, a.OutfitID.Valid)
	checkScalar("view", c.View, a.View.String, a.View.Valid)
	checkScalar("media_type", c.MediaType, a.MediaType, true)
	assetTags := map[string]struct{}{}
	for _, t := range a.Tags {
		assetTags[t] = struct{}{}
	}
	for _, t := range c.Tags {
		if _, ok := assetTags[t]; ok {
			matched = append(matched, t)
		} else {
			missing = append(missing, "tag:"+t)
		}
	}
	if len(c.Keywords) > 0 {
		summaryLower := strings.ToLower(a.VisualSummary)
		tagsLower := make([]string, 0, len(a.Tags))
		for _, t := range a.Tags {
			tagsLower = append(tagsLower, strings.ToLower(t))
		}
		for _, kw := range c.Keywords {
			found, score := scoreSingleKeyword(summaryLower, tagsLower, kw)
			if found {
				matched = append(matched, kw)
				keywordScore += score
			} else {
				if strings.TrimSpace(a.VisualSummary) == "" && len(a.Tags) == 0 {
					unknown = true
				}
				missing = append(missing, "keyword:"+kw)
			}
		}
	}
	satisfied = len(missing) == 0
	return matched, missing, satisfied, unknown, keywordScore
}

func criteriaDescriptors(c *normalizedCriteria) []string {
	if c == nil {
		return nil
	}
	var out []string
	if c.SceneTag != "" {
		out = append(out, "scene_tag:"+c.SceneTag)
	}
	if c.Room != "" {
		out = append(out, "room:"+c.Room)
	}
	if c.TimeSlot != "" {
		out = append(out, "time_slot:"+c.TimeSlot)
	}
	if c.OutfitID != "" {
		out = append(out, "outfit_id:"+c.OutfitID)
	}
	if c.View != "" {
		out = append(out, "view:"+c.View)
	}
	if c.MediaType != "" {
		out = append(out, "media_type:"+c.MediaType)
	}
	for _, t := range c.Tags {
		out = append(out, "tag:"+t)
	}
	for _, k := range c.Keywords {
		out = append(out, "keyword:"+k)
	}
	return out
}

func historyRank(h string) int {
	switch h {
	case "unshared":
		return 0
	case "unknown":
		return 1
	default:
		return 2
	}
}

func candidateItem(a *v2store.AssetRow, history string, matched []string, admin bool) map[string]any {
	if matched == nil {
		matched = []string{}
	}
	item := map[string]any{
		"photo_id":       a.PhotoID,
		"version_id":     a.VersionID,
		"visual_summary": a.VisualSummary,
		"matched":        matched,
		"history":        history,
	}
	if admin {
		item["revision"] = a.Revision
		item["availability"] = a.Availability
		item["purpose"] = a.Purpose
		if a.ReferenceKind.Valid && a.ReferenceKind.String != "" {
			item["reference_kind"] = a.ReferenceKind.String
		}
		if a.CharacterNote.Valid && a.CharacterNote.String != "" {
			item["character_note"] = a.CharacterNote.String
		}
	}
	return item
}

func (v *V2Service) shareabilityFor(album *v2store.CharacterRow, kind string, rows []v2store.DeliveryRow) map[string]any {
	if album == nil || !album.SharingEnabled {
		return map[string]any{"state": "blocked", "reasons": []string{"sharing_paused"}}
	}
	now := v.nowMs()
	var limit, windowMin int
	if kind == "try_on" {
		limit, windowMin = int(album.SharingTryOnLimit), int(album.SharingTryOnWindowMin)
	} else {
		limit, windowMin = int(album.SharingDailyLimit), int(album.SharingDailyWindowMin)
	}
	usage := v2store.ComputeShareWindow(rows, kind, limit, windowMin, now)
	if usage.Limit > 0 && usage.Used >= usage.Limit {
		view := map[string]any{"state": "blocked", "reasons": []string{"share_limit"}}
		if usage.NextEligibleMs > now {
			view["retry_at"] = msToRFC3339(usage.NextEligibleMs)
		}
		return view
	}
	return map[string]any{"state": "allowed", "reasons": []string{}}
}

type searchCandidate struct {
	row          *v2store.AssetRow
	history      string
	matched      []string
	missing      []string
	exact        bool
	unknown      bool
	preferHit    int
	keywordScore int
}

func matchCount(c *normalizedCriteria, a *v2store.AssetRow) int {
	if c == nil {
		return 0
	}
	matched, _, _, _ := evaluateCriteria(a, c)
	// Prefer conditions only count proven matches; missing/unknown add nothing.
	return len(matched)
}

type searchCursor struct {
	V       int    `json:"v"`
	AlbumID string `json:"a"`
	Scope   string `json:"s"`
	Offset  int    `json:"o"`
}

func encodeCursor(albumID, scope string, offset int) string {
	b, _ := json.Marshal(searchCursor{V: 1, AlbumID: albumID, Scope: scope, Offset: offset})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw, albumID, scope string) (int, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, false
	}
	var c searchCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return 0, false
	}
	if c.V != 1 || c.AlbumID != albumID || c.Scope != scope || c.Offset < 0 {
		return 0, false
	}
	return c.Offset, true
}

func isReferenceLikeAsset(a *v2store.AssetRow) bool {
	if a == nil {
		return false
	}
	if a.Purpose == "reference" {
		return true
	}
	if a.ReferenceKind.Valid && strings.TrimSpace(a.ReferenceKind.String) != "" {
		return true
	}
	if a.Purpose != "daily" {
		return false
	}
	if a.SceneTag.Valid {
		switch strings.ToLower(strings.TrimSpace(a.SceneTag.String)) {
		case "portrait_anchor", "fullbody_transparent":
			return true
		}
	}
	for _, tag := range a.Tags {
		switch strings.ToLower(strings.TrimSpace(tag)) {
		case "portrait_anchor", "fullbody_transparent":
			return true
		}
	}
	summary := strings.TrimSpace(a.VisualSummary)
	if summary != "" {
		lower := strings.ToLower(summary)
		if strings.Contains(lower, "portrait_anchor") || strings.Contains(lower, "fullbody_transparent") {
			return true
		}
		if strings.HasPrefix(summary, "正脸锚图") || strings.HasPrefix(summary, "全身透明立绘") {
			return true
		}
	}
	return false
}

func isFormalCurrent(a *v2store.AssetRow) bool {
	return a.Availability == "current" && (a.Purpose == "daily" || a.Purpose == "try_on") && !isReferenceLikeAsset(a)
}

func (v *V2Service) handleSearchPhotos(w http.ResponseWriter, r *http.Request) {
	v2RequestID(w)
	id, ok := v2ReadyGate(v, w, r)
	if !ok {
		return
	}
	albumID := r.PathValue("album_id")
	album, ok := v.authorizePhotoAlbum(w, id, albumID, "read")
	if !ok {
		return
	}
	var body v2SearchBody
	admin := id.kind == "admin"
	if admin {
		raw, ok := readV2BodyBytes(w, r, 128<<10)
		if !ok {
			return
		}
		if len(raw) > 0 {
			var rawKeys map[string]json.RawMessage
			if err := json.Unmarshal(raw, &rawKeys); err == nil {
				if _, hasProjection := rawKeys["projection"]; hasProjection {
					v.handleSearchCharacterPackProjection(w, id, album, albumID, raw, rawKeys)
					return
				}
			}
			// Preserve exact readV2Body error semantics (e.g. "trailing data" for {}{}).
			if !decodeStrictV2JSON(w, raw, &body) {
				return
			}
		}
	} else {
		if !readV2Body(w, r, &body, 128<<10) {
			return
		}
	}
	query, rerr := parseSearchQuery(&body, albumID, id.principalKey())
	if rerr != nil {
		rerr.write(w)
		return
	}
	if body.Cursor != nil && query.Recall == nil && query.VersionID == "" {
		// validated on decode below
	}

	assets, err := v.store.ListAssetsByAlbum(album.OwnerID, album.CharacterID, albumID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	deliveries, err := v.store.ListDeliveriesByAlbum(album.OwnerID, albumID)
	if err != nil {
		writeV2Error(w, http.StatusInternalServerError, "internal_error")
		return
	}
	visibleCount := 0
	for i := range assets {
		if isFormalCurrent(&assets[i]) {
			visibleCount++
		}
	}
	// Sharing limits use the whole album. Only history and recall are session-specific.
	shareability := v.shareabilityFor(album, query.Purpose, deliveries)
	if !admin && query.SessionRef != "" {
		scoped := deliveries[:0]
		for _, d := range deliveries {
			if d.SessionRef.Valid && d.SessionRef.String == query.SessionRef {
				scoped = append(scoped, d)
			}
		}
		deliveries = scoped
	}

	if query.Recall != nil || query.VersionID != "" {
		data := v.searchRecall(query, album, assets, deliveries, visibleCount, admin, shareability, id)
		writeV2JSON(w, http.StatusOK, v2Envelope{Data: data})
		return
	}

	// Main read-only search. No writes, no reservations, no side effects.
	var candidates []searchCandidate
	var visibleCandidates int
	for i := range assets {
		a := &assets[i]
		if a.Availability != "current" || a.Purpose != query.Purpose {
			continue
		}
		if a.Purpose != "daily" && a.Purpose != "try_on" {
			continue
		}
		if isReferenceLikeAsset(a) {
			continue
		}
		hist := v2store.HistoryForVersion(deliveries, a.VersionID)
		if query.History == "unshared" && hist != "unshared" {
			continue
		}
		if query.History == "shared" && hist != "shared" {
			continue
		}
		visibleCandidates++
		matched, missing, satisfied, unknown, kwScore := evaluateCriteriaScored(a, query.Must)
		candidates = append(candidates, searchCandidate{
			row: a, history: hist, matched: matched, missing: missing,
			exact: satisfied, unknown: unknown,
			preferHit:    matchCount(query.Prefer, a),
			keywordScore: kwScore,
		})
	}

	var exact []searchCandidate
	for _, c := range candidates {
		if c.exact {
			exact = append(exact, c)
		}
	}
	sort.SliceStable(exact, func(i, j int) bool {
		if exact[i].keywordScore != exact[j].keywordScore {
			return exact[i].keywordScore > exact[j].keywordScore
		}
		if exact[i].preferHit != exact[j].preferHit {
			return exact[i].preferHit > exact[j].preferHit
		}
		if historyRank(exact[i].history) != historyRank(exact[j].history) {
			return historyRank(exact[i].history) < historyRank(exact[j].history)
		}
		return exact[i].row.VersionID < exact[j].row.VersionID
	})

	match := "none"
	anyUnknown := false
	for _, c := range candidates {
		if c.exact {
			match = "exact"
			break
		}
		if c.unknown {
			anyUnknown = true
		}
	}
	if match != "exact" && len(candidates) > 0 && anyUnknown {
		match = "insufficient_evidence"
	} else if match != "exact" {
		match = "none"
	}

	missing := []string{}
	if match != "exact" && query.Must != nil {
		for _, desc := range criteriaDescriptors(query.Must) {
			anySat := false
			for _, c := range candidates {
				if !containsString(c.missing, desc) {
					anySat = true
					break
				}
			}
			if !anySat {
				missing = append(missing, desc)
			}
		}
	}

	// Cursor binds album, caller scope and normalized filters.
	scopeSeed := struct {
		SessionRef string              `json:"s,omitempty"`
		Principal  string              `json:"p"`
		Purpose    string              `json:"u"`
		History    string              `json:"h"`
		Must       *normalizedCriteria `json:"m"`
		Prefer     *normalizedCriteria `json:"r"`
		AllowAlt   bool                `json:"aa"`
	}{query.SessionRef, query.Principal, query.Purpose, query.History, query.Must, query.Prefer, query.AllowAlternatives}
	scopeHash := v2store.Fingerprint("SEARCH", albumID, canonicalJSON(scopeSeed), "")
	offset := 0
	if body.Cursor != nil && strings.TrimSpace(*body.Cursor) != "" {
		decoded, okCursor := decodeCursor(strings.TrimSpace(*body.Cursor), albumID, scopeHash)
		if !okCursor {
			writeV2Error(w, http.StatusConflict, "stale_cursor")
			return
		}
		offset = decoded
	}
	nextCursor := ""
	end := offset + query.Limit
	if offset > len(exact) {
		offset = len(exact)
	}
	if end > len(exact) {
		end = len(exact)
	} else if end < len(exact) {
		nextCursor = encodeCursor(albumID, scopeHash, end)
	}
	page := exact[offset:end]
	items := make([]map[string]any, 0, len(page))
	for i := range page {
		items = append(items, candidateItem(page[i].row, page[i].history, page[i].matched, admin))
	}

	alternatives := []map[string]any{}
	if query.AllowAlternatives && len(items) == 0 {
		var alts []searchCandidate
		for _, c := range candidates {
			if !c.exact {
				alts = append(alts, c)
			}
		}
		sort.SliceStable(alts, func(i, j int) bool {
			if len(alts[i].matched) != len(alts[j].matched) {
				return len(alts[i].matched) > len(alts[j].matched)
			}
			if alts[i].keywordScore != alts[j].keywordScore {
				return alts[i].keywordScore > alts[j].keywordScore
			}
			if alts[i].preferHit != alts[j].preferHit {
				return alts[i].preferHit > alts[j].preferHit
			}
			if historyRank(alts[i].history) != historyRank(alts[j].history) {
				return historyRank(alts[i].history) < historyRank(alts[j].history)
			}
			return alts[i].row.VersionID < alts[j].row.VersionID
		})
		if len(alts) > query.Limit {
			alts = alts[:query.Limit]
		}
		for i := range alts {
			item := candidateItem(alts[i].row, alts[i].history, alts[i].matched, admin)
			item["differences"] = alts[i].missing
			alternatives = append(alternatives, item)
		}
	}

	writeV2JSON(w, http.StatusOK, v2Envelope{Data: map[string]any{
		"match":         match,
		"items":         items,
		"visible_count": visibleCount,
		"alternatives":  alternatives,
		"missing":       missing,
		"shareability":  shareability,
		"next_cursor":   nextCursor,
	}})
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func effectiveDeliveryTime(d *v2store.DeliveryRow) int64 {
	if t, ok := d.EffectiveDeliveryTime(); ok {
		return t
	}
	if d.UpdatedMs > 0 {
		return d.UpdatedMs
	}
	return d.CreatedMs
}

func (v *V2Service) canResendDelivery(d *v2store.DeliveryRow, asset *v2store.AssetRow,
	deliveries []v2store.DeliveryRow, album *v2store.CharacterRow, id *v2Identity, now int64) bool {
	if d == nil || asset == nil || album == nil || id == nil || id.kind != "host" || id.binding == nil {
		return false
	}
	if !album.SharingEnabled {
		return false
	}
	if d.BindingID != id.binding.BindingID {
		return false
	}
	if d.Kind != "daily" && d.Kind != "try_on" {
		return false
	}
	if !d.IsEffectiveDelivery() {
		return false
	}
	if !d.SessionRef.Valid || d.SessionRef.String == "" {
		return false
	}
	if asset.VersionID != d.VersionID || asset.Purpose != d.Kind || isReferenceLikeAsset(asset) {
		return false
	}
	if asset.Availability != "current" && asset.Availability != "archived" {
		return false
	}
	if !v.verifyOriginalReadable(asset) {
		return false
	}
	t, ok := d.EffectiveDeliveryTime()
	if !ok || t < now-v.resendWindowMs {
		return false
	}
	resends := 0
	for i := range deliveries {
		r := &deliveries[i]
		if r.SourceDeliveryID.Valid && r.SourceDeliveryID.String == d.DeliveryID && r.Status != "released" {
			resends++
		}
	}
	return resends < v.maxResends
}

func (v *V2Service) recallDeliveryItem(d *v2store.DeliveryRow, assets []v2store.AssetRow,
	deliveries []v2store.DeliveryRow, album *v2store.CharacterRow, id *v2Identity,
	admin bool, now int64) (map[string]any, string) {
	item := map[string]any{
		"delivery_id": d.DeliveryID,
		"status":      d.EffectiveStatus(now),
	}
	if d.HandedOffMs.Valid {
		item["handed_off_at"] = msToRFC3339(d.HandedOffMs.Int64)
	}
	if d.ConfirmedMs.Valid {
		item["confirmed_at"] = msToRFC3339(d.ConfirmedMs.Int64)
	}
	if d.EvidenceLevel.Valid && d.EvidenceLevel.String != "" {
		item["evidence_level"] = d.EvidenceLevel.String
	}
	var asset *v2store.AssetRow
	for i := range assets {
		if assets[i].VersionID == d.VersionID {
			asset = &assets[i]
			break
		}
	}
	originality := "unknown"
	if asset != nil {
		if asset.Purpose == "daily" || asset.Purpose == "try_on" {
			switch asset.Availability {
			case "removed", "missing":
				originality = "removed"
			case "current", "archived":
				if v.verifyOriginalReadable(asset) {
					originality = "original"
				} else {
					originality = "unknown"
				}
			}
		}
	}
	item["originality"] = originality
	item["can_resend"] = v.canResendDelivery(d, asset, deliveries, album, id, now)
	if asset != nil {
		if originality != "original" {
			photo := map[string]any{
				"photo_id": asset.PhotoID, "version_id": asset.VersionID,
				"visual_summary": "", "matched": []string{},
				"history":     v2store.HistoryForVersion(deliveries, asset.VersionID),
				"originality": originality,
			}
			if admin {
				photo["revision"] = asset.Revision
				photo["availability"] = asset.Availability
			}
			item["photo"] = photo
		} else {
			photo := candidateItem(asset, v2store.HistoryForVersion(deliveries, asset.VersionID), nil, admin)
			photo["originality"] = originality
			item["photo"] = photo
		}
	}
	return item, originality
}

func (v *V2Service) searchRecall(query *v2SearchQuery, album *v2store.CharacterRow, assets []v2store.AssetRow,
	deliveries []v2store.DeliveryRow, visibleCount int, admin bool, shareability map[string]any, id *v2Identity) map[string]any {
	now := v.nowMs()

	base := func(match string, items []map[string]any, missing []string) map[string]any {
		if items == nil {
			items = []map[string]any{}
		}
		if missing == nil {
			missing = []string{}
		}
		return map[string]any{
			"match": match, "items": items, "visible_count": visibleCount,
			"alternatives": []map[string]any{}, "missing": missing,
			"shareability": shareability, "next_cursor": "",
		}
	}

	// Exact version lookup (supports finding archived originals after replace).
	if query.VersionID != "" {
		for i := range assets {
			a := &assets[i]
			if a.VersionID != query.VersionID {
				continue
			}
			if (a.Purpose != "daily" && a.Purpose != "try_on") || (!admin && isReferenceLikeAsset(a)) {
				return base("none", nil, []string{"version_id"})
			}
			hist := v2store.HistoryForVersion(deliveries, a.VersionID)
			if a.Availability == "removed" || a.Availability == "missing" {
				item := map[string]any{
					"photo_id": a.PhotoID, "version_id": a.VersionID,
					"visual_summary": "", "matched": []string{}, "history": hist,
					"originality": "removed",
				}
				if admin {
					item["revision"] = a.Revision
					item["availability"] = a.Availability
				}
				return base("none", []map[string]any{item}, []string{"removed"})
			}
			if !v.verifyOriginalReadable(a) {
				item := map[string]any{
					"photo_id": a.PhotoID, "version_id": a.VersionID,
					"visual_summary": "", "matched": []string{}, "history": hist,
					"originality": "unknown",
				}
				if admin {
					item["revision"] = a.Revision
					item["availability"] = a.Availability
				}
				return base("insufficient_evidence", []map[string]any{item}, []string{"media"})
			}
			item := candidateItem(a, hist, nil, admin)
			item["originality"] = "original"
			return base("exact", []map[string]any{item}, nil)
		}
		return base("none", nil, []string{"version_id"})
	}

	// Delivery-scoped recall (host only sees its own binding).
	allowedDelivery := func(d *v2store.DeliveryRow) bool {
		if id.kind == "host" && id.binding != nil && d.BindingID != id.binding.BindingID {
			return false
		}
		return true
	}
	byDelivery := func(deliveryID string) (map[string]any, bool) {
		for i := range deliveries {
			d := &deliveries[i]
			if d.DeliveryID != deliveryID || !allowedDelivery(d) {
				continue
			}
			item, originality := v.recallDeliveryItem(d, assets, deliveries, album, id, admin, now)
			match := "insufficient_evidence"
			missing := []string{}
			switch originality {
			case "original":
				match = "exact"
			case "removed":
				match = "none"
				missing = []string{"removed"}
			case "unknown":
				match = "insufficient_evidence"
				missing = []string{"media"}
			}
			return base(match, []map[string]any{item}, missing), true
		}
		return nil, false
	}
	if query.Recall != nil && query.Recall.DeliveryID != nil {
		if data, ok := byDelivery(*query.Recall.DeliveryID); ok {
			return data
		}
		return base("none", nil, []string{"delivery_id"})
	}
	if query.Recall != nil && query.Recall.Latest != nil && *query.Recall.Latest {
		valid := make([]*v2store.DeliveryRow, 0, len(deliveries))
		for i := range deliveries {
			d := &deliveries[i]
			if allowedDelivery(d) && d.HasShareEvidence() {
				valid = append(valid, d)
			}
		}
		sort.SliceStable(valid, func(i, j int) bool {
			ti, tj := effectiveDeliveryTime(valid[i]), effectiveDeliveryTime(valid[j])
			if ti != tj {
				return ti > tj
			}
			return valid[i].DeliveryID < valid[j].DeliveryID
		})
		if len(valid) > 0 {
			if data, ok := byDelivery(valid[0].DeliveryID); ok {
				return data
			}
		}
		return base("none", nil, []string{"delivery"})
	}

	// Clues recall: only objective fields; never character_note.
	if query.Recall != nil && query.RecallClues != nil {
		clueCriteria := query.RecallClues
		var similar []searchCandidate
		var removed []map[string]any
		missingAgg := []string{}
		for i := range assets {
			a := &assets[i]
			if a.Purpose != query.Purpose && query.Purpose != "" {
				continue
			}
			if (a.Purpose != "daily" && a.Purpose != "try_on") || (!admin && isReferenceLikeAsset(a)) {
				continue
			}
			matched, missing, satisfied, _ := evaluateCriteria(a, clueCriteria)
			if !satisfied {
				continue
			}
			hist := v2store.HistoryForVersion(deliveries, a.VersionID)
			if a.Availability == "removed" || a.Availability == "missing" {
				item := map[string]any{
					"photo_id": a.PhotoID, "version_id": a.VersionID,
					"visual_summary": "", "matched": matched, "history": hist,
					"originality": "removed",
				}
				if admin {
					item["revision"] = a.Revision
					item["availability"] = a.Availability
				}
				removed = append(removed, item)
				continue
			}
			similar = append(similar, searchCandidate{row: a, history: hist, matched: matched, missing: missing, exact: true})
		}
		sort.SliceStable(similar, func(i, j int) bool {
			if historyRank(similar[i].history) != historyRank(similar[j].history) {
				return historyRank(similar[i].history) < historyRank(similar[j].history)
			}
			return similar[i].row.VersionID < similar[j].row.VersionID
		})
		if len(similar) > 0 {
			if len(similar) > query.Limit {
				similar = similar[:query.Limit]
			}
			items := make([]map[string]any, 0, len(similar))
			for i := range similar {
				item := candidateItem(similar[i].row, similar[i].history, similar[i].matched, admin)
				item["originality"] = "similar"
				items = append(items, item)
			}
			return base("insufficient_evidence", items, nil)
		}
		if len(removed) > 0 {
			if len(removed) > query.Limit {
				removed = removed[:query.Limit]
			}
			return base("none", removed, []string{"removed"})
		}
		missingAgg = criteriaDescriptors(clueCriteria)
		return base("none", nil, missingAgg)
	}

	// No clues: list recent delivery records within caller scope.
	var items []map[string]any
	for i := range deliveries {
		d := &deliveries[i]
		if !allowedDelivery(d) {
			continue
		}
		item, _ := v.recallDeliveryItem(d, assets, deliveries, album, id, admin, now)
		items = append(items, item)
		if len(items) >= query.Limit {
			break
		}
	}
	return base("none", items, nil)
}
